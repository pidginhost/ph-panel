// Package davclient is the panel-side HTTP DAV client used by the
// Phase 6 DAV-over-panel proxy and the agent-locality CalDAV /
// CardDAV adapters. It is intentionally thin: caller picks the
// upstream agent host, scopes the per-request mailbox credential,
// and the client adds the Basic auth header before issuing the
// passthrough request to the agent.
package davclient

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/tlsutil"
)

// Config captures the operator-supplied dial parameters.
type Config struct {
	// AgentBaseURL is the scheme://host:port the panel hits when
	// proxying DAV. Production resolves this per-tenant from the
	// agent identity store; the value must NOT include a trailing
	// slash. Required.
	AgentBaseURL string
	// InsecureTLS disables certificate verification. Explicit dev/bootstrap
	// opt-in only; defaults false so a production dial fails closed rather than
	// trusting an unverified agent cert. Prefer RootCAFile to trust an internal
	// CA instead of disabling verification.
	InsecureTLS bool
	// TLSServerName verifies the agent DAV cert against this name instead
	// of the AgentBaseURL host. Set it to the host FQDN so an IP-dialed
	// bare-VM verifies the managed cert's DNS SAN without
	// InsecureTLS or a custom CA. Empty verifies against the URL host.
	TLSServerName string
	// RootCAFile is an optional PEM bundle used to verify the agent DAV
	// certificate. Empty uses the system roots.
	RootCAFile string
	// HTTPClient overrides the outbound client. Tests use this for
	// in-memory transports; production normally leaves it nil.
	HTTPClient *http.Client
	// RequestTimeout caps every outbound DAV verb. 30s default.
	RequestTimeout time.Duration
}

// Defaults applies safe production defaults.
func (c *Config) Defaults() {
	if c.RequestTimeout == 0 {
		c.RequestTimeout = 30 * time.Second
	}
}

// Client is a per-tenant DAV proxy client. It does NOT hold the
// tenant password in any persistent storage; the credential rides on
// each request via the ContextCredential helper so a panic / log
// dump cannot leak it.
type Client struct {
	cfg  Config
	http *http.Client
}

// NewClient constructs a DAV client. Returns an error when the
// AgentBaseURL is empty or malformed.
func NewClient(cfg Config) (*Client, error) {
	cfg.Defaults()
	baseURL, err := normalizeAgentBaseURL(cfg.AgentBaseURL)
	if err != nil {
		return nil, err
	}
	cfg.AgentBaseURL = baseURL
	client := cfg.HTTPClient
	if client == nil {
		pool, caErr := tlsutil.LoadRootCAs(cfg.RootCAFile)
		if caErr != nil {
			return nil, caErr
		}
		transport := &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				RootCAs:    pool,
				ServerName: cfg.TLSServerName,
				// #nosec G402 -- InsecureTLS is an explicit operator-opt-in
				// dev/bootstrap flag (defaults false). Prefer RootCAFile.
				InsecureSkipVerify: cfg.InsecureTLS,
			},
		}
		client = &http.Client{
			Transport: transport,
			Timeout:   cfg.RequestTimeout,
		}
	}
	return &Client{
		cfg:  cfg,
		http: client,
	}, nil
}

func normalizeAgentBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("davclient: AgentBaseURL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("davclient: bad AgentBaseURL: %w", err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", errors.New("davclient: AgentBaseURL must be an absolute http(s) URL")
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("davclient: AgentBaseURL must use http or https")
	}
	if u.User != nil {
		return "", errors.New("davclient: AgentBaseURL must not include userinfo")
	}
	if strings.Trim(u.EscapedPath(), "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("davclient: AgentBaseURL must not include path, query, or fragment")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

// Credential is the per-request mailbox credential. The struct is
// never marshalled or logged; pass it via ContextWithCredential.
//
// Prefer PasswordBytes for callers that have the plaintext in a
// caller-owned []byte (the DAV proxy decrypts the IMAP password into a
// request-scoped slice it zeroes on return). The Password string field
// stays for callers that already hold a Go string -- it goes through
// the same basic-auth assembly path but cannot be securely cleared
// because Go strings are immutable.
type Credential struct {
	Mailbox       string
	Password      string
	PasswordBytes []byte
}

type credentialKey struct{}

// ContextWithCredential stamps the credential onto ctx for the
// outbound DAV request. The credential is read once by Do and
// discarded; downstream handlers do not see it.
func ContextWithCredential(ctx context.Context, c Credential) context.Context {
	return context.WithValue(ctx, credentialKey{}, c)
}

// Do issues a DAV verb (PROPFIND, REPORT, PUT, GET, DELETE, MKCOL)
// against the agent's tenant-facing DAV listener. The path argument
// is the agent-relative URL (e.g. "/dav/calendar/alice/default/").
// On success it returns the full response; the caller closes the
// body. The Authorization header is injected from the context
// credential and never appears in returned errors.
func (c *Client) Do(ctx context.Context, method, path string, body io.Reader, header http.Header) (*http.Response, error) {
	cred, ok := ctx.Value(credentialKey{}).(Credential)
	if !ok || cred.Mailbox == "" {
		return nil, errors.New("davclient: missing mailbox credential")
	}
	if path == "" || !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("davclient: path %q must be absolute (start with /)", redactPath(path))
	}
	target := strings.TrimRight(c.cfg.AgentBaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("davclient: build %s %s: %w", method, redactPath(path), redactErr(err))
	}
	for k, vs := range header {
		// Strip any Authorization the caller might have set; we own
		// that header.
		if strings.EqualFold(k, "Authorization") || strings.EqualFold(k, "Cookie") {
			continue
		}
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", basicAuthorization(cred))
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("davclient: %s %s: %w", method, redactPath(path), redactErr(err))
	}
	return resp, nil
}

func basicHeader(user, password string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
}

// basicAuthorization assembles the Authorization header value while
// preferring the []byte password path when available so the caller's
// zero-on-return strategy actually clears the plaintext: we build the
// raw "user:password" buffer ourselves, encode it, then zero the
// scratch slice. The fallback to the string field exists only for
// legacy callers that already hold the password as an immutable string.
func basicAuthorization(c Credential) string {
	if len(c.PasswordBytes) == 0 {
		return basicHeader(c.Mailbox, c.Password)
	}
	user := []byte(c.Mailbox)
	scratch := make([]byte, 0, len(user)+1+len(c.PasswordBytes))
	scratch = append(scratch, user...)
	scratch = append(scratch, ':')
	scratch = append(scratch, c.PasswordBytes...)
	encoded := base64.StdEncoding.EncodeToString(scratch)
	for i := range scratch {
		scratch[i] = 0
	}
	return "Basic " + encoded
}

// redactPath strips query strings and fragments so /api?token=...
// never lands in logs.
func redactPath(path string) string {
	query := strings.IndexByte(path, '?')
	fragment := strings.IndexByte(path, '#')
	switch {
	case query >= 0 && (fragment < 0 || query < fragment):
		return path[:query] + "?<redacted>"
	case fragment >= 0:
		return path[:fragment] + "#<redacted>"
	default:
		return path
	}
}

var urlWithSchemeRE = regexp.MustCompile(`(?i)https?://[^\s"']+`)

// redactErr scrubs sensitive URL parts from the error chain. The
// stdlib http client embeds the request URL in network errors; if a
// URL ever carried userinfo or a sensitive query, it would leak.
func redactErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if !strings.Contains(msg, "://") {
		return err
	}
	cleaned := urlWithSchemeRE.ReplaceAllStringFunc(msg, redactURL)
	if cleaned == msg {
		return err
	}
	return errors.New(cleaned)
}

func redactURL(raw string) string {
	base, suffix, changed := splitSensitiveURLSuffix(raw)
	cleanedBase := redactURLUserinfo(base)
	if cleanedBase != base {
		changed = true
	}
	if !changed {
		return raw
	}
	return cleanedBase + suffix
}

func splitSensitiveURLSuffix(raw string) (string, string, bool) {
	query := strings.IndexByte(raw, '?')
	fragment := strings.IndexByte(raw, '#')
	switch {
	case query >= 0 && (fragment < 0 || query < fragment):
		return raw[:query], "?<redacted>", true
	case fragment >= 0:
		return raw[:fragment], "#<redacted>", true
	default:
		return raw, "", false
	}
}

func redactURLUserinfo(raw string) string {
	u, parseErr := url.Parse(raw)
	if parseErr != nil || u.User == nil || u.Scheme == "" || u.Host == "" {
		return raw
	}
	u.User = nil
	withoutUser := u.String()
	return strings.Replace(withoutUser, u.Scheme+"://", u.Scheme+"://<auth>@", 1)
}
