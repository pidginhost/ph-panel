package cpanel

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"google.golang.org/grpc/status"

	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

// UAPIClient talks to a source cPanel account over UAPI, using a per-account
// API token. It carries control calls only: the account's bulk data never
// passes through the panel, because a token cannot stream an archive out of
// cPanel at all (see the design's section 4.2).
//
// Every call is a token-authenticated GET or POST against /execute/. Token
// auth is refused everywhere else on the host, which is why a non-JSON
// response is read here as an authentication failure rather than as a decoding
// problem.
type UAPIClient struct {
	baseURL  string
	username string
	token    string
	http     *http.Client
}

type UAPIConfig struct {
	Host     string
	Port     int
	Username string
	Token    string
	// InsecureSkipTLSVerify is the per-job opt-out for a source whose
	// certificate does not validate. It is surfaced in the UI as an explicit
	// choice and recorded on the job row; it is never a fallback.
	InsecureSkipTLSVerify bool
	// AllowPrivateNetworks lets a fleet migrate from a cPanel host on its own
	// network. Off by default: the operator names the host, so without the
	// guard this is server-side request forgery.
	AllowPrivateNetworks bool
	// Deny refuses the panel host's and the fleet's own addresses unless
	// AllowPrivateNetworks is set. A reseller names the source, and must
	// not reach a node's services through the panel.
	Deny netguard.DenyFunc
}

// FeatureState is what the source said about a cPanel feature. Unknown is a
// real answer, not an error: a cPanel too old to implement Features::has_feature
// must not fail a migration that would otherwise work.
//
// Unknown is narrower than it looks. A cPanel that implements the call answers
// status 1 with a number when the feature is enabled and status 1 with a null
// payload when it is not, so only a refusal carrying a reason -- the function
// being unavailable at all -- is genuinely unknown.
type FeatureState string

const (
	FeatureOn      FeatureState = "on"
	FeatureOff     FeatureState = "off"
	FeatureUnknown FeatureState = "unknown"
)

// ErrBackupArchiveNotReady reports that the account home holds no backup
// archive yet. cPanel builds the tarball asynchronously, so this is the
// ordinary answer while a poll waits, not a failure.
var ErrBackupArchiveNotReady = errors.New("cpanel: backup archive is not in the account home yet")

// ErrTokenRejected reports that the source refused the credential.
var ErrTokenRejected = errors.New("cpanel: the source rejected the API token")

const (
	uapiTimeout      = 30 * time.Second
	backupNamePrefix = "backup-"
	backupNameSuffix = ".tar.gz"
)

func NewUAPIClient(cfg UAPIConfig) (*UAPIClient, error) {
	if strings.TrimSpace(cfg.Host) == "" {
		return nil, errors.New("cpanel: source host is required")
	}
	if strings.ContainsAny(cfg.Host, "/?#@\\") || strings.ContainsFunc(cfg.Host, unicode.IsSpace) ||
		(strings.Contains(cfg.Host, ":") && net.ParseIP(cfg.Host) == nil) {
		return nil, errors.New("cpanel: source host must be a hostname or IP address")
	}
	if strings.TrimSpace(cfg.Username) == "" {
		return nil, errors.New("cpanel: source username is required")
	}
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, errors.New("cpanel: source API token is required")
	}
	port := cfg.Port
	if port == 0 {
		port = 2083
	}

	if port < 1 || port > 65535 {
		return nil, errors.New("cpanel: source port must be between 1 and 65535")
	}

	transport := &http.Transport{
		// The guard resolves the operator-supplied host once and dials the
		// address it vetted, so a second DNS answer cannot redirect the
		// connection. The URL keeps the hostname, so TLS still verifies
		// against the name the operator typed.
		DialContext:     netguard.New(netguard.Options{Deny: cfg.Deny}).DialContext(cfg.AllowPrivateNetworks),
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		// A CONNECT proxy resolves the source itself, bypassing the guard.
		Proxy:           nil,
		IdleConnTimeout: 90 * time.Second,
	}
	if cfg.InsecureSkipTLSVerify {
		transport.TLSClientConfig.InsecureSkipVerify = true // #nosec G402 -- per-job, operator-visible opt-out for a source whose certificate does not validate
	}

	return &UAPIClient{
		baseURL:  fmt.Sprintf("https://%s", net.JoinHostPort(cfg.Host, strconv.Itoa(port))),
		username: cfg.Username,
		token:    cfg.Token,
		http: &http.Client{
			Timeout: uapiTimeout, Transport: transport,
			// Even a same-host redirect can downgrade TLS or replay the FTP password.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// SourceProbe is what the validating phase learns about the source account.
type SourceProbe struct {
	MainDomain    string
	BackupFeature FeatureState
	QuotaMBUsed   float64
	// QuotaMBLimit is the account's quota, not free disk. Zero means
	// unlimited, and QuotaUnlimited says so without the caller having to know
	// that convention.
	QuotaMBLimit   float64
	QuotaUnlimited bool
}

// Probe validates the token and reads what the job needs before committing to
// a transfer. A missing Backup feature is reported, not fatal here: the caller
// decides, and a cPanel that cannot answer is recorded as unknown.
func (c *UAPIClient) Probe(ctx context.Context) (*SourceProbe, error) {
	var domains struct {
		MainDomain string `json:"main_domain"`
	}
	if err := c.get(ctx, "DomainInfo", "list_domains", nil, &domains); err != nil {
		return nil, err
	}

	if strings.TrimSpace(domains.MainDomain) == "" {
		return nil, errors.New("cpanel: source returned no main domain")
	}

	probe := &SourceProbe{MainDomain: domains.MainDomain, BackupFeature: FeatureUnknown}

	feature, err := c.backupFeature(ctx)
	if err != nil {
		return nil, err
	}
	probe.BackupFeature = feature

	var quota struct {
		MegabytesUsed json.RawMessage `json:"megabytes_used"`
		MegabyteLimit json.RawMessage `json:"megabyte_limit"`
	}
	if err := c.get(ctx, "Quota", "get_quota_info", nil, &quota); err != nil {
		return nil, err
	}
	var ok bool
	probe.QuotaMBUsed, ok = decodeCpanelFloat(quota.MegabytesUsed)
	if !ok || probe.QuotaMBUsed < 0 {
		return nil, errors.New("cpanel: source returned invalid quota usage")
	}
	probe.QuotaMBLimit, ok = decodeCpanelFloat(quota.MegabyteLimit)
	if !ok || probe.QuotaMBLimit < 0 {
		return nil, errors.New("cpanel: source returned an invalid quota limit")
	}
	// An unlimited account reports megabyte_limit "0.00" together with
	// megabytes_remain "0.00". Reading remain as free space would refuse every
	// unlimited account, so the limit is the only field that decides this.
	probe.QuotaUnlimited = probe.QuotaMBLimit == 0

	return probe, nil
}

// backupFeature asks whether the source account has cPanel's Backup feature.
//
// Two response shapes are accepted on purpose. cPanel is documented both ways
// and we have not been able to confirm which a given version sends: the design
// spike recorded the answer in `data` as 1 or 0, while a status-only shape with
// `data: null` also appears. Betting on one would silently invert the answer on
// sources using the other, and reporting an enabled Backup feature as disabled
// (or the reverse) is worse than either.
//
// Only an API-level failure yields Unknown, which is what an older cPanel with
// no such function returns. Authentication, cancellation and transport failures
// stop validation instead, because those say nothing about the feature.
func (c *UAPIClient) backupFeature(ctx context.Context) (FeatureState, error) {
	var data json.RawMessage
	err := c.get(ctx, "Features", "has_feature", url.Values{"name": {"backup"}}, &data)
	if err != nil {
		var failure *uapiFailure
		if !errors.As(err, &failure) {
			return FeatureUnknown, err
		}
		// A refusal carrying no reason is cPanel answering "no" through
		// status; one carrying a reason is the function being unavailable.
		if len(failure.reasons) == 0 {
			return FeatureOff, nil
		}
		return FeatureUnknown, nil
	}
	// Succeeded: the answer is the numeric payload. Verified against a live
	// cPanel on 2026-09-08 -- an enabled feature answers {"status":1,"data":1}
	// and one the account does not have answers {"status":1,"data":null}, with
	// status 1 either way. A success carrying no number is therefore cPanel
	// saying the feature is not there, not cPanel failing to answer; reading it
	// as enabled let an account that cannot build a backup probe ready and fail
	// hours later.
	if enabled, ok := decodeCpanelBool(data); ok {
		if enabled {
			return FeatureOn, nil
		}
		return FeatureOff, nil
	}
	return FeatureOff, nil
}

// AddFTP mints the short-lived credential the destination node fetches the
// archive with.
//
// homedir="/" is required and is not a detail: add_ftp treats homedir as
// relative to the account home, so omitting it drops the credential into a
// fresh empty subdirectory where the backup archive is not visible. It is also
// what makes DeleteFTP's destroy flag dangerous; see that method.
func (c *UAPIClient) AddFTP(ctx context.Context, user, password string) error {
	return c.safeError(c.post(ctx, "Ftp", "add_ftp", url.Values{
		"user":    {user},
		"pass":    {password},
		"homedir": {"/"},
		"quota":   {"0"},
	}, nil), password)
}

// DeleteFTP revokes the credential AddFTP minted.
//
// destroy=0 is mandatory and is sent explicitly rather than left to cPanel's
// default. destroy=1 deletes the FTP account's home directory, and AddFTP
// roots that account at the source account's real home, so a destroy=1 revoke
// deletes the entire home directory of the live site being migrated. Nothing
// reports an error until the source account is gone.
func (c *UAPIClient) DeleteFTP(ctx context.Context, user string) error {
	deleteErr := c.post(ctx, "Ftp", "delete_ftp", url.Values{
		"user":    {user},
		"destroy": {"0"},
	}, nil)
	if deleteErr == nil {
		return nil
	}
	if !errors.Is(deleteErr, errUAPIRejected) {
		return deleteErr
	}
	// A restart can repeat a revoke whose response was lost. Only a
	// successful inventory proving absence makes that refusal harmless.
	var accounts []struct {
		User string `json:"user"`
	}
	if err := c.get(ctx, "Ftp", "list_ftp", nil, &accounts); err != nil {
		return errors.Join(deleteErr, err)
	}
	if accounts == nil {
		return deleteErr
	}
	for _, account := range accounts {
		local, _, _ := strings.Cut(account.User, "@")
		if local == "" || local == user {
			return deleteErr
		}
	}
	return nil
}

// StartFullBackupToHomedir asks cPanel to build a full account backup in the
// account's home directory and returns the pid it reports. The call is
// asynchronous: the pid is not a handle to poll, because the Backup module
// exposes no job-status function. FindBackupArchive is how completion is
// observed. The request includes a snapshot of existing archives so polling
// cannot mistake an earlier backup for this attempt.
func (c *UAPIClient) StartFullBackupToHomedir(ctx context.Context) (*BackupRequest, error) {
	archives, err := c.listBackupArchives(ctx)
	if err != nil {
		return nil, err
	}
	request := &BackupRequest{ExistingArchives: make([]string, 0, len(archives))}
	for _, archive := range archives {
		request.ExistingArchives = append(request.ExistingArchives, archive.Name)
	}
	var out struct {
		PID json.RawMessage `json:"pid"`
	}
	if err := c.post(ctx, "Backup", "fullbackup_to_homedir", url.Values{}, &out); err != nil {
		return nil, err
	}
	pid, ok := decodeCpanelInt(out.PID)
	if !ok || pid <= 0 {
		return nil, errors.New("cpanel: backup started without a valid pid")
	}
	request.PID = strconv.FormatInt(pid, 10)
	return request, nil
}

// BackupRequest identifies one backup attempt. Persist it with the migration
// before polling so a resumed job keeps the same source-side baseline.
type BackupRequest struct {
	PID              string
	ExistingArchives []string
}

// BackupArchive names the tarball cPanel wrote into the account home.
type BackupArchive struct {
	Name string
	Size int64
}

// FindBackupArchive reports the newest nonempty archive absent from the
// request's pre-backup snapshot. Source timestamps are used only to order new
// candidates, never compared to the panel's clock.
func (c *UAPIClient) FindBackupArchive(ctx context.Context, request *BackupRequest) (BackupArchive, error) {
	if request == nil || request.PID == "" {
		return BackupArchive{}, errors.New("cpanel: a backup request is required to find its archive")
	}
	archives, err := c.listBackupArchives(ctx)
	if err != nil {
		return BackupArchive{}, err
	}
	existing := make(map[string]struct{}, len(request.ExistingArchives))
	for _, name := range request.ExistingArchives {
		existing[name] = struct{}{}
	}
	var best listedBackupArchive
	found, ambiguous := false, false
	for _, archive := range archives {
		if _, ok := existing[archive.Name]; ok {
			continue
		}
		if !found || archive.mtime > best.mtime {
			best, found, ambiguous = archive, true, false
		} else if archive.mtime == best.mtime && archive.Name != best.Name {
			ambiguous = true
		}
	}
	if ambiguous {
		return BackupArchive{}, errors.New("cpanel: source returned multiple equally new backup archives")
	}
	if !found || best.Size == 0 {
		return BackupArchive{}, ErrBackupArchiveNotReady
	}
	return best.BackupArchive, nil
}

type listedBackupArchive struct {
	BackupArchive
	mtime int64
}

type uapiFile struct {
	File  string          `json:"file"`
	Type  string          `json:"type"`
	Size  json.RawMessage `json:"size"`
	MTime json.RawMessage `json:"mtime"`
}

type uapiFiles []uapiFile

// cPanel returns either the transformed flat listing or files/dirs groups.
func (files *uapiFiles) UnmarshalJSON(raw []byte) error {
	if strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
		var groups struct {
			Files json.RawMessage `json:"files"`
		}
		if err := json.Unmarshal(raw, &groups); err != nil {
			return err
		}
		if len(groups.Files) == 0 {
			return errors.New("file listing has no files field")
		}
		raw = groups.Files
	}
	return json.Unmarshal(raw, (*[]uapiFile)(files))
}

func (c *UAPIClient) listBackupArchives(ctx context.Context) ([]listedBackupArchive, error) {
	var entries uapiFiles
	if err := c.get(ctx, "Fileman", "list_files", url.Values{
		// Fileman accepts filesystem paths, unlike Ftp::add_ftp's homedir.
		"dir": {"."}, "types": {"file"}, "include_mime": {"0"},
	}, &entries); err != nil {
		return nil, err
	}
	archives := make([]listedBackupArchive, 0, len(entries))
	for _, e := range entries {
		if e.Type != "file" {
			continue
		}
		if !strings.HasPrefix(e.File, backupNamePrefix) || !strings.HasSuffix(e.File, backupNameSuffix) {
			continue
		}
		if strings.ContainsAny(e.File, "/\\") || strings.ContainsFunc(e.File, unicode.IsControl) {
			return nil, errors.New("cpanel: source returned an unsafe backup filename")
		}
		mtime, ok := decodeCpanelInt(e.MTime)
		if !ok || mtime < 0 {
			return nil, errors.New("cpanel: source returned an invalid backup modification time")
		}
		size, ok := decodeCpanelInt(e.Size)
		if !ok || size < 0 {
			return nil, errors.New("cpanel: source returned an invalid backup size")
		}
		archives = append(archives, listedBackupArchive{BackupArchive: BackupArchive{Name: e.File, Size: size}, mtime: mtime})
	}
	return archives, nil
}

func (c *UAPIClient) get(ctx context.Context, module, function string, params url.Values, out any) error {
	endpoint := fmt.Sprintf("%s/execute/%s/%s", c.baseURL, module, function)
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return c.safeError(fmt.Errorf("cpanel: build %s::%s request: %w", module, function, err))
	}
	return c.do(req, module, function, out)
}

func (c *UAPIClient) post(ctx context.Context, module, function string, params url.Values, out any) error {
	endpoint := fmt.Sprintf("%s/execute/%s/%s", c.baseURL, module, function)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(params.Encode()))
	if err != nil {
		return c.safeError(fmt.Errorf("cpanel: build %s::%s request: %w", module, function, err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return c.do(req, module, function, out)
}

// uapiEnvelope is cPanel's standard reply shape. status is 1 on success and 0
// on failure, with the reason in errors.
type uapiEnvelope struct {
	Status json.RawMessage `json:"status"`
	Data   json.RawMessage `json:"data"`
	Errors []string        `json:"errors"`
}

func (c *UAPIClient) do(req *http.Request, module, function string, out any) (retErr error) {
	defer func() { retErr = c.safeError(retErr) }()
	// The token is the account's password in effect. It goes in the header and
	// never into an error string, a log line, or a URL.
	req.Header.Set("Authorization", "cpanel "+c.username+":"+c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("cpanel: %s::%s: %w", module, function, err)
	}
	defer resp.Body.Close() //nolint:errcheck

	// Diagnose authentication from the headers even when an HTML body is
	// truncated or never finishes arriving.
	if !isJSONContentType(resp.Header.Get("Content-Type")) ||
		resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("cpanel: %s::%s: %w (HTTP %d)", module, function, ErrTokenRejected, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("cpanel: %s::%s: unexpected HTTP %d", module, function, resp.StatusCode)
	}

	// Read one byte past the limit so a truncated prefix cannot pass as a
	// complete control document.
	const maxReplyBytes = 8 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	if err != nil {
		return fmt.Errorf("cpanel: %s::%s: read response: %w", module, function, err)
	}
	if len(body) > maxReplyBytes {
		return fmt.Errorf("cpanel: %s::%s: response exceeds size limit", module, function)
	}

	var env uapiEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("cpanel: %s::%s: decode reply: %w", module, function, err)
	}
	// has_feature uses null when the feature is not installed. Treat that
	// as an API-level failure so its caller can record availability as unknown.
	if string(env.Status) == "null" {
		return fmt.Errorf("cpanel: %s::%s: %w", module, function, &uapiFailure{reasons: []string{"the source returned no operation status"}})
	}
	success, ok := decodeCpanelBool(env.Status)
	if !ok {
		return fmt.Errorf("cpanel: %s::%s: invalid response status", module, function)
	}
	if !success || len(env.Errors) > 0 {
		return fmt.Errorf("cpanel: %s::%s: %w", module, function, &uapiFailure{reasons: env.Errors})
	}
	if sink, ok := out.(*json.RawMessage); ok {
		// The caller wants the payload exactly as it arrived, including a null
		// or absent one, because for it the shape is part of the answer.
		*sink = env.Data
		return nil
	}
	if out == nil {
		return nil
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return fmt.Errorf("cpanel: %s::%s: response has no data", module, function)
	}

	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("cpanel: %s::%s: decode data: %w", module, function, err)
	}
	return nil
}

func isJSONContentType(value string) bool {
	if value == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(value)
	if err != nil {
		return false
	}
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

var errUAPIRejected = errors.New("cpanel: the source refused the operation")

type uapiFailure struct{ reasons []string }

func (e *uapiFailure) Is(target error) bool { return target == errUAPIRejected }

func (e *uapiFailure) Error() string {
	if len(e.reasons) == 0 {
		return "the source reported failure"
	}
	return strings.Join(e.reasons, "; ")
}

// Preserve errors.Is without exposing a token-bearing cause through Unwrap.
// Decoder errors can include numeric values, and transport/body errors can
// echo arbitrary source text, so redaction covers every returned error.
type redactedUAPIError struct {
	message string
	cause   error
}

func (e *redactedUAPIError) Error() string        { return e.message }
func (e *redactedUAPIError) Is(target error) bool { return errors.Is(e.cause, target) }

// Keep retry classification without exposing a secret-bearing status message
// or details through GRPCStatus.
func (e *redactedUAPIError) GRPCStatus() *status.Status {
	return status.New(status.Code(e.cause), e.message)
}

func (c *UAPIClient) safeError(err error, secrets ...string) error {
	return redactSourceError(err, append(secrets, c.token)...)
}

func redactSourceError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, "[redacted]")
		}
	}
	if message == err.Error() {
		return err
	}
	return &redactedUAPIError{message: message, cause: err}
}

// decodeCpanelBool reads a flag cPanel may send as 1, 0, "1" or "0".
func decodeCpanelBool(raw json.RawMessage) (bool, bool) {
	value, ok := decodeCpanelFloat(raw)
	if !ok || (value != 0 && value != 1) {
		return false, false
	}
	return value == 1, true
}

// decodeCpanelFloat reads a number cPanel may send either as a JSON number or
// as a quoted string; both spellings appear in the same reply, so a typed
// struct field cannot cover it.
func decodeCpanelFloat(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return 0, false
	}
	var number float64
	if err := json.Unmarshal(raw, &number); err == nil {
		return number, !math.IsNaN(number) && !math.IsInf(number, 0)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return 0, false
	}
	value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

// Byte counts and PIDs must not round through float64 before integer conversion.
func decodeCpanelInt(raw json.RawMessage) (int64, bool) {
	text := strings.TrimSpace(string(raw))
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0, false
		}
	}
	value, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	return value, err == nil
}
