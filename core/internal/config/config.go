package config

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"github.com/pidginhost/ph-panel/pkg/appsdk"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
)

// devJWTSecret is the built-in JWT signing secret used for local
// development. It is a known, public value, so Validate refuses to boot
// with it unless DevMode is explicitly enabled.
const devJWTSecret = appsdk.DevJWTSecret

type Config struct {
	Host             string
	Port             string
	AdminPort        string
	AdminStaticDir   string
	AccountStaticDir string
	DatabaseURL      string
	RedisURL         string

	// DevMode opts into local-development conveniences that are unsafe in
	// production, such as booting with the built-in dev JWT secret. It is
	// off by default so a misconfigured production deploy fails closed.
	DevMode bool

	// Auth
	JWTSecret     string
	JWTAccessTTL  time.Duration
	JWTRefreshTTL time.Duration

	// JWTSecretPrevious is the prior signing secret kept valid for
	// verification only during a JWT_SECRET rotation. New tokens are
	// always signed with JWTSecret; tokens minted under the previous
	// secret stay accepted until they expire, so rotation needs no
	// downtime and logs no active user out. Empty when not rotating.
	JWTSecretPrevious string

	// Encryption key for app_connections credentials (hex-encoded, 32 bytes)
	EncryptionKey string

	// EncryptionKeyPrevious is the prior ENCRYPTION_KEY kept valid for
	// decryption only during an online rotation. New data is always
	// encrypted with EncryptionKey; data written under the previous key
	// stays decryptable until it is rewritten, so rotation needs no
	// downtime and no upfront re-encrypt. Empty when not rotating.
	EncryptionKeyPrevious string

	// ServiceToken is the shared bearer secret co-located internal
	// services (the webmail app) present to /api/internal endpoints.
	// Empty disables those endpoints (they answer 503), so the surface
	// is never open by default.
	ServiceToken string

	// App URLs maps app names to their base URLs (e.g., "file-manager" → "http://localhost:5174")
	AppURLs map[string]string

	// Control-plane gRPC listener. This is the address agents dial to
	// hit the panel's ControlService (Heartbeat, ReportEvents). Empty
	// disables the listener so deployments that haven't migrated to
	// the new agent keep working unchanged.
	GRPCListen string

	// GRPCServerAddrs is the comma-separated list of names or IPs the
	// panel's gRPC server cert must be valid for. Required when
	// GRPCListen is set — the agent's TLS handshake fails with a
	// ServerName mismatch unless one of these covers the agent's dial
	// address. Names go in as DNS SANs, parsable IPs as IP SANs.
	GRPCServerAddrs []string

	// How old the most recent heartbeat can be before the write-gate
	// middleware starts refusing mutations targeted at a node.
	HeartbeatStaleAfter time.Duration

	// OrphanScanInterval controls the cadence of the background
	// orphan reconciliation scan. Defaults to 1h; "0s" disables the
	// scanner.
	OrphanScanInterval time.Duration

	// AlertEvalInterval controls the cadence of the background alert
	// evaluator. Defaults to 5m; "0s" disables the evaluator entirely
	// (and therefore the notifier — no alerts fire if no rules ever
	// evaluate).
	AlertEvalInterval time.Duration

	// RetentionPruneInterval controls the cadence of the background
	// node_events / node_metrics retention prune. It defaults to on
	// (24h): the tables grow with every heartbeat of every node, so a
	// deployment that forgets to configure it is exactly the one that
	// needs it. Set "0s" to disable.
	RetentionPruneInterval time.Duration

	// CSMRetention is how long the retention prune keeps CSM findings
	// (by last report) and verdict callbacks (by arrival). Set in whole
	// days by PHPANEL_CSM_RETENTION_DAYS, default 90; 0 keeps them forever.
	CSMRetention time.Duration

	// CSMAutoResponse is the auto_response value the install script writes
	// into a new node's agent.yaml csm_config (PHPANEL_CSM_AUTO_RESPONSE,
	// default false). On, the agent enables CSM's firewall and auto-blocking
	// and declares the node's own service ports to it. Nodes already
	// installed keep the value in their agent.yaml.
	CSMAutoResponse bool

	// CSMInfraIPs is the infra_ips list the install script writes into a new
	// node's agent.yaml csm_config (PHPANEL_CSM_INFRA_IPS, comma-separated IP
	// addresses or CIDRs). CSM never blocks these addresses. With
	// CSMAutoResponse on, the agent enables blocking only once this lists an
	// admin address, because CSM blocks SSH logins from everywhere else.
	CSMInfraIPs []string

	// DbClusterHealthInterval controls the cadence of the background
	// Patroni cluster health reconciler. Defaults to 30s; "0s" disables
	// it (the panel runs fine without cached cluster health — it is
	// observability only, routing relies on the agent leader-guard).
	DbClusterHealthInterval time.Duration

	// DbClusterHealthPollTimeout bounds each Patroni REST /cluster GET.
	// Defaults to 3s.
	DbClusterHealthPollTimeout time.Duration

	// AlertReNotifyAfter is the period after a successful notification
	// before the same still-firing alert is delivered again. Defaults
	// to 24h.
	AlertReNotifyAfter time.Duration

	// PublicURL is the externally-reachable origin of the panel. Agent
	// install commands and the install script take their origin from it
	// and never from a request; the admin install command and the install
	// script refuse to run while it is empty. It also feeds `panel_url`
	// in alert webhook payloads (left out when empty) and the mail DNS
	// automation.
	PublicURL string

	// AccountPublicURL and AdminPublicURL are the externally-reachable
	// origins of the tenant (account) SPA and the management (admin) SPA
	// respectively. The two SPAs are served on different origins, so an
	// impersonation session minted in the admin SPA cannot be handed to
	// the account SPA through shared storage. Impersonation instead
	// redirects the operator's browser between the two origins: the
	// admin SPA sends them to AccountPublicURL to assume a tenant, and
	// the account SPA sends them back to AdminPublicURL when they stop.
	// AccountPublicURL must be set for impersonation and app launches; AdminPublicURL
	// falls back to PublicURL for owner return redirects when unset.
	AccountPublicURL string
	AdminPublicURL   string

	// DocsBaseURL is the published mdBook/Pages origin. Alert rules
	// use it to attach runbook_url metadata when a public docs site is
	// available; empty leaves only runbook_key/runbook_path.
	DocsBaseURL string

	// TrustedProxies is the list of CIDR ranges whose `X-Forwarded-For`
	// / `X-Real-IP` headers may be honoured by the chi RealIP
	// middleware. Empty (the default) means the panel sits directly on
	// the wire and the headers are NOT honoured — `r.RemoteAddr` is
	// used as-is. Set this only when the panel runs behind a known
	// proxy such as nginx or a CDN; an attacker reaching a directly-
	// exposed panel can otherwise spoof their source IP via the header
	// and bypass IP allowlists (e.g. on API tokens).
	TrustedProxies []string

	// IPRateLimitPerMinute caps total HTTP requests per client IP after
	// TrustedRealIP has normalised RemoteAddr. Zero disables the process-local
	// limiter; the default is intentionally generous and is a coarse abuse
	// backstop, not a per-workflow quota.
	IPRateLimitPerMinute int

	// UploadOrigins lists the exact browser origins (PHPANEL_UPLOAD_ORIGINS,
	// comma-separated) whose pages may call the static deploy ticket routes,
	// such as a billing portal uploading from the customer's browser. Empty
	// by default; it opens nothing else of the panel to them.
	UploadOrigins []string

	// OTLP tracing. Empty endpoint disables tracing.
	OTLPEndpoint    string
	OTLPInsecure    bool
	OTLPServiceName string
}

func Load() *Config {
	return &Config{
		Host:                  getEnv("PHPANEL_HOST", "0.0.0.0"),
		Port:                  getEnv("PHPANEL_PORT", "7979"),
		AdminPort:             getEnv("PHPANEL_ADMIN_PORT", "7980"),
		AdminStaticDir:        getEnv("ADMIN_STATIC_DIR", "admin/dist"),
		AccountStaticDir:      getEnv("ACCOUNT_STATIC_DIR", "account/dist"),
		DatabaseURL:           getEnv("DATABASE_URL", "postgres://phpanel:phpanel@localhost:15432/phpanel?sslmode=disable"),
		RedisURL:              getEnv("REDIS_URL", "redis://localhost:16380/0"),
		DevMode:               parseBool(getEnv("PHPANEL_DEV_MODE", "false")),
		JWTSecret:             getEnv("JWT_SECRET", devJWTSecret),
		JWTSecretPrevious:     os.Getenv("JWT_SECRET_PREVIOUS"),
		JWTAccessTTL:          parseDuration(getEnv("JWT_ACCESS_TTL", "15m")),
		JWTRefreshTTL:         parseDuration(getEnv("JWT_REFRESH_TTL", "168h")),
		EncryptionKey:         getEnv("ENCRYPTION_KEY", ""),
		EncryptionKeyPrevious: os.Getenv("ENCRYPTION_KEY_PREVIOUS"),
		ServiceToken:          getEnv("CORE_SERVICE_TOKEN", ""),
		AppURLs:               parseAppURLs(getEnv("APP_URLS", "file-manager=http://localhost:5174,db-manager=http://localhost:5175,dns-manager=http://localhost:5176,webmail=http://localhost:5177")),

		GRPCListen:          getEnv("PHPANEL_GRPC_LISTEN", ""),
		GRPCServerAddrs:     parseCSV(getEnv("PHPANEL_GRPC_SERVER_ADDRS", "")),
		HeartbeatStaleAfter: parseDuration(getEnv("PHPANEL_HEARTBEAT_STALE_AFTER", "30s")),
		OrphanScanInterval: parseNonNegativeDurationOrDefault(
			getEnv("PHPANEL_ORPHAN_SCAN_INTERVAL", "1h"),
			time.Hour,
		),
		AlertEvalInterval: parseNonNegativeDurationOrDefault(
			getEnv("PHPANEL_ALERT_EVAL_INTERVAL", "5m"),
			5*time.Minute,
		),
		AlertReNotifyAfter: parseDuration(getEnv("PHPANEL_ALERT_RENOTIFY_AFTER", "24h")),

		RetentionPruneInterval: parseNonNegativeDurationOrDefault(
			getEnv("PHPANEL_RETENTION_PRUNE_INTERVAL", "24h"),
			24*time.Hour,
		),
		CSMRetention:    time.Duration(parseNonNegativeInt(getEnv("PHPANEL_CSM_RETENTION_DAYS", "90"), 90)) * 24 * time.Hour,
		CSMAutoResponse: parseBool(getEnv("PHPANEL_CSM_AUTO_RESPONSE", "false")),
		CSMInfraIPs:     parseCSV(getEnv("PHPANEL_CSM_INFRA_IPS", "")),

		DbClusterHealthInterval: parseNonNegativeDurationOrDefault(
			getEnv("PHPANEL_DB_CLUSTER_HEALTH_INTERVAL", "30s"),
			30*time.Second,
		),
		DbClusterHealthPollTimeout: parsePositiveDurationOrDefault(
			getEnv("PHPANEL_DB_CLUSTER_HEALTH_POLL_TIMEOUT", "3s"),
			3*time.Second,
		),
		PublicURL:        getEnv("PHPANEL_PUBLIC_URL", ""),
		AccountPublicURL: getEnv("PHPANEL_ACCOUNT_PUBLIC_URL", ""),
		AdminPublicURL:   getEnv("PHPANEL_ADMIN_PUBLIC_URL", ""),
		DocsBaseURL:      getEnv("PHPANEL_PAGES_URL", ""),
		TrustedProxies:   parseCSV(getEnv("PHPANEL_TRUSTED_PROXIES", "")),
		IPRateLimitPerMinute: parseNonNegativeInt(
			getEnv("PHPANEL_IP_RATE_LIMIT_PER_MINUTE", "600"),
			600,
		),
		UploadOrigins:   parseCSV(getEnv("PHPANEL_UPLOAD_ORIGINS", "")),
		OTLPEndpoint:    getEnv("PHPANEL_OTLP_ENDPOINT", ""),
		OTLPInsecure:    parseBool(getEnv("PHPANEL_OTLP_INSECURE", "false")),
		OTLPServiceName: getEnv("PHPANEL_OTLP_SERVICE_NAME", "phpanel-core"),
	}
}

func parseCSV(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := parts[:0]
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parseNonNegativeInt(s string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return fallback
	}
	return n
}

func parseBool(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func parseAppURLs(s string) map[string]string {
	urls := make(map[string]string)
	if s == "" {
		return urls
	}
	for _, pair := range strings.Split(s, ",") {
		parts := strings.SplitN(strings.TrimSpace(pair), "=", 2)
		if len(parts) == 2 {
			urls[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
		}
	}
	return urls
}

func (c *Config) Validate() error {
	if err := appsdk.ValidateJWTSecret(c.JWTSecret, c.DevMode); err != nil {
		return err
	}
	if c.JWTSecret == devJWTSecret && c.DevMode {
		fmt.Fprintln(os.Stderr, "WARNING: using default JWT secret in dev mode -- never do this in production")
	}
	if c.JWTSecretPrevious != "" {
		if err := appsdk.ValidateJWTSecret(c.JWTSecretPrevious, false); err != nil {
			return fmt.Errorf("JWT_SECRET_PREVIOUS: %w", err)
		}
	}
	if c.JWTSecretPrevious != "" && c.JWTSecretPrevious == c.JWTSecret {
		return fmt.Errorf("JWT_SECRET_PREVIOUS must differ from JWT_SECRET")
	}
	if c.EncryptionKey != "" || c.EncryptionKeyPrevious != "" {
		if c.EncryptionKey == "" {
			return fmt.Errorf("ENCRYPTION_KEY must be set when ENCRYPTION_KEY_PREVIOUS is set")
		}
		// Build the keyring to validate both keys (hex, length, distinctness)
		// up front rather than failing lazily on the first decrypt.
		if _, err := c.EncryptionKeyring(); err != nil {
			return fmt.Errorf("ENCRYPTION_KEY/ENCRYPTION_KEY_PREVIOUS: %w", err)
		}
	}
	if _, err := c.AccountOrigin(); err != nil {
		return err
	}
	for _, entry := range c.CSMInfraIPs {
		if _, err := ParseCSMInfraIP(entry); err != nil {
			return fmt.Errorf("PHPANEL_CSM_INFRA_IPS: %w", err)
		}
	}
	if _, err := c.AllowedUploadOrigins(); err != nil {
		return err
	}
	return nil
}

// AllowedUploadOrigins returns UploadOrigins in the form a browser sends
// in its Origin header: lower-case scheme, ASCII host, and a port only
// when it is not the scheme's own. A request's origin is compared with
// them exactly. An entry that is not such an origin, or plain http outside
// dev mode, is an error.
func (c *Config) AllowedUploadOrigins() (map[string]bool, error) {
	out := make(map[string]bool, len(c.UploadOrigins))
	for _, entry := range c.UploadOrigins {
		origin, err := uploadOrigin(entry, c.DevMode)
		if err != nil {
			return nil, fmt.Errorf("PHPANEL_UPLOAD_ORIGINS: %q %w", entry, err)
		}
		out[origin] = true
	}
	return out, nil
}

func uploadOrigin(entry string, devMode bool) (string, error) {
	if strings.Contains(entry, "*") {
		return "", errors.New("is a wildcard; list each origin exactly")
	}
	u, err := url.Parse(entry)
	if err != nil || u.Opaque != "" || u.Hostname() == "" {
		return "", errors.New("is not an origin such as https://billing.example.com")
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme == "http" && !devMode:
		return "", errors.New("uses http; only https is allowed outside dev mode")
	case scheme != "https" && scheme != "http":
		return "", errors.New("is not an origin such as https://billing.example.com")
	case u.User != nil:
		return "", errors.New("carries credentials")
	case u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(entry, "?#"):
		return "", errors.New("has a path, query or fragment; an origin is only scheme, host and port")
	}
	host := strings.ToLower(u.Hostname())
	if strings.ContainsFunc(host, func(r rune) bool { return r > 127 }) {
		if host, err = idna.Lookup.ToASCII(host); err != nil || host == "" {
			return "", errors.New("has an invalid hostname")
		}
	}
	port := u.Port()
	if port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", errors.New("has a port outside 1-65535")
		}
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, nil
}

// ParseCSMInfraIP returns an unzoned, non-catch-all prefix for csm_config.infra_ips.
// Mapped IPv4 must use the same representation as the agent's operator-address
// guard and CSM's firewall. Plain addresses become single-address prefixes.
func ParseCSMInfraIP(entry string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(entry)
	if err != nil {
		addr, err := netip.ParseAddr(entry)
		if err != nil || addr.Zone() != "" {
			return netip.Prefix{}, fmt.Errorf("%q is not an IP address or CIDR", entry)
		}
		addr = addr.Unmap()
		prefix = netip.PrefixFrom(addr, addr.BitLen())
	}
	if prefix.Addr().Is4In6() {
		// The first 96 bits encode the mapping, not an IPv4 network.
		if prefix.Bits() < 96 {
			return netip.Prefix{}, fmt.Errorf("%q extends beyond mapped IPv4; use an IPv4 CIDR instead", entry)
		}
		prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	if prefix.Bits() == 0 {
		return netip.Prefix{}, fmt.Errorf("%q covers every address; list the admin addresses instead", entry)
	}
	return prefix.Masked(), nil
}

// AccountOrigin returns the configured origin without a trailing slash.
// App adapters append API paths to it, so a query, fragment or path would
// change the target of authenticated callbacks. Empty disables app launches.
func (c *Config) AccountOrigin() (string, error) {
	if c.AccountPublicURL == "" {
		return "", nil
	}
	origin := strings.TrimRight(c.AccountPublicURL, "/")
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" || u.User != nil || u.Path != "" ||
		strings.ContainsAny(origin, "?#") {
		// Do not echo a malformed URL: it can contain credentials.
		return "", fmt.Errorf("PHPANEL_ACCOUNT_PUBLIC_URL must be an HTTP(S) origin without credentials, path, query or fragment")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", fmt.Errorf("PHPANEL_ACCOUNT_PUBLIC_URL must use a port between 1 and 65535")
		}
	}
	// Browsers serialize internationalized hosts as ASCII in Origin headers.
	// Use that spelling in signed launch credentials so the app can match it.
	if strings.ContainsFunc(u.Hostname(), func(r rune) bool { return r > 127 }) {
		host, err := idna.Lookup.ToASCII(u.Hostname())
		if err != nil || host == "" {
			return "", fmt.Errorf("PHPANEL_ACCOUNT_PUBLIC_URL must use a valid hostname")
		}
		if port := u.Port(); port != "" {
			u.Host = net.JoinHostPort(host, port)
		} else {
			u.Host = host
		}
	}
	return u.String(), nil
}

// PanelHostnames returns the hostnames the panel itself answers on: the
// hosts of PHPANEL_PUBLIC_URL, PHPANEL_ACCOUNT_PUBLIC_URL,
// PHPANEL_ADMIN_PUBLIC_URL, and every APP_URLS entry, plus the names in
// PHPANEL_GRPC_SERVER_ADDRS. Each is lowercase with no port or trailing dot;
// the result is sorted and has no duplicates. A reseller's whitelabel
// client hostname may not equal or fall under any of them, or it would
// put the reseller's branding on the panel's own pages.
func (c *Config) PanelHostnames() []string {
	seen := make(map[string]struct{})
	add := func(host string) {
		host = strings.ToLower(strings.TrimSpace(host))
		// Browsers send internationalized URL hosts in their ASCII form.
		// Reserve that spelling too, including IDNA's alternate dot forms.
		if strings.ContainsFunc(host, func(r rune) bool { return r > 127 }) {
			ascii, err := idna.Lookup.ToASCII(host)
			if err != nil {
				return
			}
			host = ascii
		}
		host = strings.TrimSuffix(host, ".")
		if host != "" {
			seen[host] = struct{}{}
		}
	}
	urls := []string{c.PublicURL, c.AccountPublicURL, c.AdminPublicURL}
	urls = append(urls, slices.Collect(maps.Values(c.AppURLs))...)
	for _, raw := range urls {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "://") && !strings.HasPrefix(raw, "//") {
			// Parse as an authority before a leading digit or IPv6 colon
			// can make url.Parse reject a scheme-less host:port.
			raw = "//" + raw
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		add(u.Hostname())
	}
	for _, addr := range c.GRPCServerAddrs {
		if host, _, err := net.SplitHostPort(addr); err == nil {
			addr = host
		}
		add(addr)
	}
	return slices.Sorted(maps.Keys(seen))
}

// JWTSecrets returns the secrets a token may be verified against: the
// primary first, then the previous secret when a rotation is in progress.
// Token signing always uses JWTSecret (index 0); the previous secret is
// verification-only. Empty/duplicate entries are dropped.
func (c *Config) JWTSecrets() []string {
	secrets := []string{c.JWTSecret}
	if c.JWTSecretPrevious != "" && c.JWTSecretPrevious != c.JWTSecret {
		secrets = append(secrets, c.JWTSecretPrevious)
	}
	return secrets
}

// EncryptionKeys returns the keys ciphertext may be decrypted against: the
// primary first, then the previous key during a rotation. Encryption always
// uses the primary (index 0); the previous key is decryption-only.
func (c *Config) EncryptionKeys() []string {
	keys := []string{c.EncryptionKey}
	if c.EncryptionKeyPrevious != "" && c.EncryptionKeyPrevious != c.EncryptionKey {
		keys = append(keys, c.EncryptionKeyPrevious)
	}
	return keys
}

// EncryptionKeyring builds a crypto.Keyring that encrypts with the primary
// ENCRYPTION_KEY and decrypts with the primary then the previous key, giving
// online ENCRYPTION_KEY rotation with no downtime and no upfront re-encrypt.
func (c *Config) EncryptionKeyring() (*crypto.Keyring, error) {
	return crypto.NewKeyring(c.EncryptionKey, c.EncryptionKeyPrevious)
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func parseDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 15 * time.Minute
	}
	return d
}

func parsePositiveDurationOrDefault(s string, fallback time.Duration) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

func parseNonNegativeDurationOrDefault(s string, fallback time.Duration) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return fallback
	}
	return d
}
