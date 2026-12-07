package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
)

type Config struct {
	Port       string
	CoreAPIURL string
	DataDir    string
	StaticDir  string

	// CoreServiceToken is the shared bearer secret webmail presents to
	// the core panel's /api/internal endpoints (mail-filter read/write).
	// Must match the core's CORE_SERVICE_TOKEN. Empty leaves the filter
	// feature unwired (Filter/* handlers report not-configured).
	CoreServiceToken string

	// IMAPHost / SMTPHost are the default mail servers the login
	// form pre-fills. Tenants can override per-session by supplying
	// alternative values. In a single-node fleet these point at
	// the host running dovecot+postfix; in a multi-node fleet
	// operators set them to their MTA-routing front-end.
	IMAPHost string
	IMAPPort string
	SMTPHost string
	SMTPPort string
	// SMTPImplicitTLS makes the SMTP dialer use SMTPS from byte zero
	// even when SMTPPort is not the conventional 465.
	SMTPImplicitTLS bool

	// InsecureTLS disables certificate verification for the IMAP
	// and SMTP dialers. Required during initial bootstrap when
	// the agent ships a self-signed host cert; once an ACME cert
	// is in place the operator flips this back to false. Setting
	// "true" outside of bootstrap is a privacy/integrity downgrade
	// and the SPA's login screen surfaces a warning when set.
	InsecureTLS bool

	// MailRootCAFile is an optional PEM bundle used to verify the IMAP
	// and SMTP server certificates. Point it at the internal CA that
	// signs the mail host cert so verification succeeds without setting
	// InsecureTLS. Empty uses the system roots.
	MailRootCAFile string

	// MailTLSServerName verifies the IMAP/SMTP certificate against this
	// name instead of the dial host. On an IP-dialed bare-VM (IMAP_HOST
	// set to the node IP) the managed mail host cert carries the host
	// FQDN but no IP SAN, so set this to that FQDN to verify fully without
	// InsecureTLS or a custom CA.
	// Empty verifies against IMAP_HOST/SMTP_HOST as before.
	MailTLSServerName string

	// SessionSecret is the HMAC key for session cookies. Must be
	// stable across restarts so logged-in tenants don't get kicked
	// every deploy. Generated on first start if unset and persisted
	// to <DataDir>/session.key.
	SessionSecret string

	// DatabaseURL is the Postgres DSN used by the webmail repos
	// (sessions, drafts, identities, prefs, uploads). Required;
	// Load() returns an error when empty.
	DatabaseURL string

	// EncryptionKey is the AES-256-GCM hex key used by cryptobox to
	// encrypt IMAP passwords at rest. Must decode to exactly 32 bytes
	// (64 hex characters). Required.
	EncryptionKey string

	// EncryptionKeyPrevious is the prior ENCRYPTION_KEY kept valid for
	// decryption only during an online rotation, mirroring the panel.
	// New data is always encrypted with EncryptionKey; data sealed under
	// the previous key stays readable until rewritten. Empty when not
	// rotating; when set it must be 64 hex chars and differ from the
	// primary.
	EncryptionKeyPrevious string

	// WebmailDataDir is the on-disk directory for webmail attachments
	// and uploads. Defaults to "./data" when unset.
	WebmailDataDir string

	// WebmailThemesDir is the operator directory of theme manifest JSON
	// files (Phase 8-B). Defaults to "/etc/phpanel/webmail-themes". A
	// missing directory is not an error: the SPA keeps the built-in
	// palette when no manifests are present.
	WebmailThemesDir string

	// PanelOrigin is the panel UI origin used by browser security checks
	// such as CSP frame-ancestors. Empty allowed.
	PanelOrigin string

	// TrustedProxyCIDRs is the list of CIDR ranges whose X-Forwarded-For
	// and X-Forwarded-Proto headers the server is willing to honor.
	// Parsed from a comma-separated env var via splitCSV. Empty allowed.
	TrustedProxyCIDRs []string

	// VAPIDPrivateKey is the base64url-encoded P-256 EC private key
	// the webpush sender signs deliveries with. Optional; an empty
	// set disables the WebPush channel without preventing the rest
	// of webmail from booting.
	VAPIDPrivateKey string

	// VAPIDPublicKey is the matching base64url-encoded public key.
	// GET /api/push/public-key returns this verbatim so the SPA can
	// hand it to PushManager.subscribe.
	VAPIDPublicKey string

	// VAPIDSubject is the `sub` claim WebPush providers require. The
	// RFC 8292 contract says it must be either `mailto:<addr>` or an
	// `https://...` URL the push provider can contact if there is an
	// abuse complaint.
	VAPIDSubject string

	// VAPIDKeyID stamps push_subscription rows with the key that was
	// active when the endpoint registered. A future rotation marks
	// every row with a stale key id as stale_at=now so the SPA
	// re-subscribes on next login.
	VAPIDKeyID string

	// AgentDAVBaseURL is the scheme://host:port the DAV-over-panel
	// proxy connects to when forwarding /dav-proxy/{calendar,contacts}
	// requests. Required because the agent DAV daemon is the only
	// CalDAV/CardDAV canonical store. Must be an absolute http(s) URL
	// with no path / query (the proxy appends
	// /dav/{kind}/{escaped-mailbox}/...). Multi-agent routing is a
	// Phase 7 concern; today every tenant resolves to the same agent
	// so a single URL is the right shape.
	AgentDAVBaseURL string

	// AgentDAVInsecureTLS skips agent certificate verification.
	// Operator-opt-in for the bootstrap window before ACME issues a
	// valid cert; defaults false and must be flipped back off once the
	// agent has a CA-signed cert.
	AgentDAVInsecureTLS bool

	// AgentDAVRootCAFile is an optional PEM bundle used to verify the
	// agent DAV (CalDAV/CardDAV) certificate. Point it at the internal
	// CA so verification succeeds without AgentDAVInsecureTLS. Empty uses
	// the system roots.
	AgentDAVRootCAFile string

	// AgentDAVTLSServerName verifies the agent DAV cert against this name
	// instead of the WEBMAIL_AGENT_DAV_URL host. Set it to the host FQDN
	// so an IP-based DAV URL verifies the managed cert's DNS SAN
	// without AgentDAVInsecureTLS or a custom CA. Empty verifies against
	// the URL host.
	AgentDAVTLSServerName string

	// AgentGRPCTestInsecure enables plaintext gRPC dials for local
	// tests only. Production agent locality uses the panel's mTLS
	// material from pki_material and the target from nodes.agent_url.
	AgentGRPCTestInsecure bool

	// MetricsListenAddr is the webmail-local Prometheus listener
	// address. Empty is rejected; agent-only webmail requires metrics
	// so operators can see index lag.
	MetricsListenAddr string

	// Index pipeline tuning. Zero means use the index package default,
	// except IndexTailerSettleWindowSet preserves an explicit 0 settle
	// window instead of treating it as unset.
	IndexTailerPollInterval    time.Duration
	IndexTailerSettleWindow    time.Duration
	IndexTailerSettleWindowSet bool
	IndexTailerBatchSize       int
	IndexSnapshotPollInterval  time.Duration
	IndexSnapshotConcurrency   int
}

// Load reads webmail configuration from the process environment. It
// returns an error when required variables (DATABASE_URL, ENCRYPTION_KEY)
// are missing or malformed so the caller can fail fast at startup.
func Load() (*Config, error) {
	cfg := &Config{
		Port:             getEnv("PORT", "5177"),
		CoreAPIURL:       getEnv("CORE_API_URL", "http://localhost:8080"),
		CoreServiceToken: strings.TrimSpace(os.Getenv("CORE_SERVICE_TOKEN")),
		DataDir:          getEnv("DATA_DIR", ""),
		StaticDir:        getEnv("STATIC_DIR", "frontend/dist"),
		IMAPHost:         getEnv("IMAP_HOST", "localhost"),
		IMAPPort:         getEnv("IMAP_PORT", "993"),
		SMTPHost:         getEnv("SMTP_HOST", "localhost"),
		SMTPPort:         getEnv("SMTP_PORT", "587"),
		SMTPImplicitTLS:  getEnv("SMTP_IMPLICIT_TLS", "") == "true",
		InsecureTLS:      getEnv("INSECURE_TLS", "") == "true",
		MailRootCAFile:   strings.TrimSpace(os.Getenv("MAIL_ROOT_CA_FILE")),
		SessionSecret:    getEnv("SESSION_SECRET", ""),
	}

	var err error
	cfg.MailTLSServerName, err = normalizeTLSServerName(os.Getenv("MAIL_TLS_SERVER_NAME"), "MAIL_TLS_SERVER_NAME")
	if err != nil {
		return nil, err
	}
	cfg.DatabaseURL, err = normalizeDatabaseURL(os.Getenv("DATABASE_URL"))
	if err != nil {
		return nil, err
	}

	cfg.EncryptionKey, err = normalizeEncryptionKey(os.Getenv("ENCRYPTION_KEY"))
	if err != nil {
		return nil, err
	}

	cfg.EncryptionKeyPrevious, err = normalizeOptionalEncryptionKey(os.Getenv("ENCRYPTION_KEY_PREVIOUS"))
	if err != nil {
		return nil, err
	}
	if cfg.EncryptionKeyPrevious != "" && cfg.EncryptionKeyPrevious == cfg.EncryptionKey {
		return nil, errors.New("config: ENCRYPTION_KEY_PREVIOUS must differ from ENCRYPTION_KEY")
	}

	cfg.WebmailDataDir, err = normalizeDataDir(os.Getenv("WEBMAIL_DATA_DIR"))
	if err != nil {
		return nil, err
	}

	cfg.WebmailThemesDir, err = normalizeThemesDir(os.Getenv("WEBMAIL_THEMES_DIR"))
	if err != nil {
		return nil, err
	}

	cfg.PanelOrigin, err = normalizeOrigin(os.Getenv("PANEL_ORIGIN"))
	if err != nil {
		return nil, err
	}

	if raw := os.Getenv("TRUSTED_PROXY_CIDRS"); raw != "" {
		cfg.TrustedProxyCIDRs, err = parseTrustedProxyCIDRs(raw)
		if err != nil {
			return nil, err
		}
	}

	// VAPID settings are optional. When any of the four pieces is
	// unset, WebPush stays disabled. The push handlers respond
	// with a clear "push unavailable" surface so the SPA can show
	// the Notifications toggle as unsupported.
	cfg.VAPIDPrivateKey = strings.TrimSpace(os.Getenv("VAPID_PRIVATE_KEY"))
	cfg.VAPIDPublicKey = strings.TrimSpace(os.Getenv("VAPID_PUBLIC_KEY"))
	cfg.VAPIDSubject = strings.TrimSpace(os.Getenv("VAPID_SUBJECT"))
	cfg.VAPIDKeyID = strings.TrimSpace(os.Getenv("VAPID_KEY_ID"))

	cfg.AgentDAVBaseURL, err = parseAgentDAVBaseURL(os.Getenv("WEBMAIL_AGENT_DAV_URL"))
	if err != nil {
		return nil, err
	}
	cfg.AgentDAVInsecureTLS = getEnv("WEBMAIL_AGENT_DAV_INSECURE_TLS", "") == "true"
	cfg.AgentDAVRootCAFile = strings.TrimSpace(os.Getenv("WEBMAIL_AGENT_DAV_ROOT_CA_FILE"))
	cfg.AgentDAVTLSServerName, err = normalizeTLSServerName(os.Getenv("WEBMAIL_AGENT_DAV_TLS_SERVER_NAME"), "WEBMAIL_AGENT_DAV_TLS_SERVER_NAME")
	if err != nil {
		return nil, err
	}
	if cfg.AgentDAVBaseURL == "" {
		return nil, errors.New("WEBMAIL_AGENT_DAV_URL: required; the agent's DAV daemon is the only CalDAV/CardDAV store after Phase 7-A2/A3")
	}

	if strings.TrimSpace(os.Getenv("WEBMAIL_AGENT_GRPC_URL")) != "" {
		return nil, errors.New("WEBMAIL_AGENT_GRPC_URL: unsupported; agent snapshot dials use nodes.agent_url")
	}
	if strings.TrimSpace(os.Getenv("WEBMAIL_AGENT_GRPC_INSECURE_TLS")) != "" {
		return nil, errors.New("WEBMAIL_AGENT_GRPC_INSECURE_TLS: unsupported; use mTLS or WEBMAIL_AGENT_GRPC_TEST_INSECURE=true for local tests")
	}
	cfg.AgentGRPCTestInsecure = getEnv("WEBMAIL_AGENT_GRPC_TEST_INSECURE", "") == "true"

	metricsRaw, metricsSet := os.LookupEnv("WEBMAIL_METRICS_LISTEN")
	cfg.MetricsListenAddr, err = parseMetricsListenAddr(metricsRaw, metricsSet)
	if err != nil {
		return nil, err
	}
	cfg.IndexTailerPollInterval, _, err = parseOptionalDurationEnv("WEBMAIL_INDEX_TAILER_POLL_INTERVAL", 100*time.Millisecond, time.Minute)
	if err != nil {
		return nil, err
	}
	cfg.IndexTailerSettleWindow, cfg.IndexTailerSettleWindowSet, err = parseOptionalDurationEnv("WEBMAIL_INDEX_TAILER_SETTLE_WINDOW", 0, 30*time.Second)
	if err != nil {
		return nil, err
	}
	cfg.IndexTailerBatchSize, err = parseOptionalIntEnv("WEBMAIL_INDEX_TAILER_BATCH_SIZE", 1, 5000)
	if err != nil {
		return nil, err
	}
	cfg.IndexSnapshotPollInterval, _, err = parseOptionalDurationEnv("WEBMAIL_INDEX_SNAPSHOT_POLL_INTERVAL", time.Second, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	cfg.IndexSnapshotConcurrency, err = parseOptionalIntEnv("WEBMAIL_INDEX_SNAPSHOT_CONCURRENCY", 1, 16)
	if err != nil {
		return nil, err
	}

	return cfg, nil
}

func normalizeTLSServerName(raw, env string) (string, error) {
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if name == "" {
		return "", nil
	}
	if len(name) > 253 {
		return "", fmt.Errorf("%s: must be an IP address or DNS hostname", env)
	}
	if net.ParseIP(name) != nil {
		return name, nil
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", fmt.Errorf("%s: must be an IP address or DNS hostname", env)
		}
		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
				continue
			}
			return "", fmt.Errorf("%s: must be an IP address or DNS hostname", env)
		}
	}
	return name, nil
}

// parseAgentDAVBaseURL validates the operator-supplied agent DAV URL.
// Empty is rejected at the Load() call site because the agent's DAV
// daemon is the only CalDAV/CardDAV store after Phase 7-A2/A3.
func parseAgentDAVBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("WEBMAIL_AGENT_DAV_URL: must be a valid absolute http(s) URL")
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("WEBMAIL_AGENT_DAV_URL: must be an absolute http(s) URL")
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("WEBMAIL_AGENT_DAV_URL: must use http or https")
	}
	if u.User != nil {
		return "", errors.New("WEBMAIL_AGENT_DAV_URL: must not include user info")
	}
	if strings.Trim(u.EscapedPath(), "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("WEBMAIL_AGENT_DAV_URL: must not include path, query, or fragment")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func parseMetricsListenAddr(raw string, set bool) (string, error) {
	if !set {
		return ":9177", nil
	}
	addr := strings.TrimSpace(raw)
	if addr == "" {
		return "", errors.New("WEBMAIL_METRICS_LISTEN: required; the agent-locality webmail process needs a metrics listener for index lag observability")
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", errors.New("WEBMAIL_METRICS_LISTEN: must be a host:port or :port address with numeric port")
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return "", errors.New("WEBMAIL_METRICS_LISTEN: must be a host:port or :port address with numeric port")
	}
	return addr, nil
}

func parseOptionalDurationEnv(key string, min, max time.Duration) (time.Duration, bool, error) {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return 0, false, nil
	}
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, true, fmt.Errorf("%s: must be a duration between %s and %s", key, min, max)
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, true, fmt.Errorf("%s: must be a duration between %s and %s: %w", key, min, max, err)
	}
	if d < min || d > max {
		return 0, true, fmt.Errorf("%s: must be between %s and %s", key, min, max)
	}
	return d, true, nil
}

func parseOptionalIntEnv(key string, min, max int) (int, error) {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return 0, nil
	}
	value := strings.TrimSpace(raw)
	if value == "" {
		return 0, fmt.Errorf("%s: must be an integer between %d and %d", key, min, max)
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s: must be an integer between %d and %d", key, min, max)
	}
	if n < min || n > max {
		return 0, fmt.Errorf("%s: must be between %d and %d", key, min, max)
	}
	return n, nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func normalizeDatabaseURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("config: DATABASE_URL is required")
	}

	parsed, err := url.Parse(value)
	if err != nil {
		return "", errors.New("config: DATABASE_URL must be a valid postgres URL")
	}
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		return "", errors.New("config: DATABASE_URL must use postgres or postgresql scheme")
	}
	if parsed.Host == "" && parsed.Query().Get("host") == "" {
		return "", errors.New("config: DATABASE_URL must include a host")
	}
	if strings.Trim(parsed.Path, "/") == "" {
		return "", errors.New("config: DATABASE_URL must include a database name")
	}
	if parsed.Fragment != "" {
		return "", errors.New("config: DATABASE_URL must not include a fragment")
	}
	return value, nil
}

func normalizeEncryptionKey(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("config: ENCRYPTION_KEY is required")
	}
	if len(value) != 64 {
		return "", fmt.Errorf("config: ENCRYPTION_KEY must be 64 hex chars, got %d", len(value))
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", errors.New("config: ENCRYPTION_KEY must be hex")
	}
	return strings.ToLower(value), nil
}

// EncryptionKeyring builds a cryptobox.Keyring that encrypts with the primary
// ENCRYPTION_KEY and decrypts with the primary then ENCRYPTION_KEY_PREVIOUS,
// giving webmail the same no-downtime ENCRYPTION_KEY rotation as the panel.
func (c *Config) EncryptionKeyring() (*cryptobox.Keyring, error) {
	return cryptobox.NewKeyring(c.EncryptionKey, c.EncryptionKeyPrevious)
}

// normalizeOptionalEncryptionKey validates ENCRYPTION_KEY_PREVIOUS. Empty is
// allowed (no rotation in progress); a non-empty value must be 64 hex chars,
// same as the primary. The raw value is never echoed in errors.
func normalizeOptionalEncryptionKey(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", nil
	}
	if len(value) != 64 {
		return "", fmt.Errorf("config: ENCRYPTION_KEY_PREVIOUS must be 64 hex chars, got %d", len(value))
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", errors.New("config: ENCRYPTION_KEY_PREVIOUS must be hex")
	}
	return strings.ToLower(value), nil
}

func normalizeDataDir(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "./data", nil
	}

	cleaned := filepath.Clean(value)
	if cleaned == string(filepath.Separator) {
		return "", errors.New("config: WEBMAIL_DATA_DIR must not be filesystem root")
	}
	return cleaned, nil
}

// normalizeThemesDir resolves the operator theme manifest directory. An
// unset value falls back to the canonical /etc/phpanel/webmail-themes.
// Theme-only misconfiguration must not make Load fail: the loader reports
// bad directories as catalogue problems so the server can warn and keep
// the built-in palette.
func normalizeThemesDir(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "/etc/phpanel/webmail-themes", nil
	}
	return filepath.Clean(value), nil
}

func normalizeOrigin(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", nil
	}

	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", errors.New("config: PANEL_ORIGIN must be an http or https origin")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errors.New("config: PANEL_ORIGIN must be an http or https origin")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("config: PANEL_ORIGIN must not include user info, query, or fragment")
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return "", errors.New("config: PANEL_ORIGIN must not include a path")
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

func parseTrustedProxyCIDRs(raw string) ([]string, error) {
	parts := splitCSV(raw)
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		prefix, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, errors.New("config: TRUSTED_PROXY_CIDRS contains invalid CIDR")
		}
		out = append(out, prefix.Masked().String())
	}
	return out, nil
}

// splitCSV splits a comma-separated string, trimming whitespace from each
// element and dropping empty values. It always returns a non-nil slice so
// callers can range without a nil check.
func splitCSV(s string) []string {
	out := []string{}
	for _, part := range strings.Split(s, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}
