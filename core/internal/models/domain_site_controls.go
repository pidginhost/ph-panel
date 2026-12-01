package models

import (
	"net"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

const (
	DirectoryIndexModeDefault  = "default"
	DirectoryIndexModeEnabled  = "enabled"
	DirectoryIndexModeDisabled = "disabled"

	DomainIPRuleActionAllow = "allow"
	DomainIPRuleActionDeny  = "deny"

	DirectoryIndexRuleModeEnabled  = "enabled"
	DirectoryIndexRuleModeDisabled = "disabled"

	// Per-domain caps. These bound payload size and keep rendered nginx
	// config sane; the agent re-validates each entry regardless.
	HotlinkMaxAllowedHosts        = 50
	HotlinkMaxProtectedExtensions = 50
	HotlinkMaxRedirectURLBytes    = 2048
	DomainMaxIPRules              = 200
	DomainMaxDirectoryIndexRules  = 100
)

// DomainHotlinkProtection is a domain's referer gate (1:1 with the
// domain). The agent renders a regex location over ProtectedExtensions
// with a valid_referers list when Enabled and there is something to
// protect.
type DomainHotlinkProtection struct {
	ID                  uuid.UUID `json:"id"`
	AccountID           uuid.UUID `json:"account_id"`
	DomainID            uuid.UUID `json:"domain_id"`
	Enabled             bool      `json:"enabled"`
	AllowedHosts        []string  `json:"allowed_hosts"`
	ProtectedExtensions []string  `json:"protected_extensions"`
	AllowEmptyReferer   bool      `json:"allow_empty_referer"`
	RedirectURL         string    `json:"redirect_url"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// DomainIPRule is one nginx allow/deny rule for a domain. Rules render
// in insertion order; nginx applies the first match.
type DomainIPRule struct {
	ID        uuid.UUID `json:"id"`
	AccountID uuid.UUID `json:"account_id"`
	DomainID  uuid.UUID `json:"domain_id"`
	CIDR      string    `json:"cidr"`
	Action    string    `json:"action"`
	CreatedAt time.Time `json:"created_at"`
}

// DomainDirectoryIndexRule overrides the whole-site directory_index_mode
// for a single path prefix. Mode is "enabled" (autoindex on) or "disabled"
// (autoindex off). The agent renders it as a plain-prefix nginx location.
type DomainDirectoryIndexRule struct {
	ID        uuid.UUID `json:"id"`
	AccountID uuid.UUID `json:"account_id"`
	DomainID  uuid.UUID `json:"domain_id"`
	Path      string    `json:"path"`
	Mode      string    `json:"mode"`
	CreatedAt time.Time `json:"created_at"`
}

// executableHotlinkExtensions can never be hotlink-protected: a regex
// location for an executable extension would shadow the FastCGI handler
// and serve source as text.
var executableHotlinkExtensions = map[string]struct{}{
	"php": {}, "phtml": {}, "php3": {}, "php4": {}, "php5": {}, "php7": {}, "php8": {},
	"phar": {}, "cgi": {}, "pl": {}, "py": {}, "rb": {}, "sh": {}, "lua": {},
	"asp": {}, "aspx": {}, "jsp": {}, "exe": {},
}

func ValidDirectoryIndexMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case DirectoryIndexModeDefault, DirectoryIndexModeEnabled, DirectoryIndexModeDisabled:
		return true
	default:
		return false
	}
}

// NormalizeDirectoryIndexMode lower-cases and trims a mode, mapping the
// empty string and unrecognised values to "default".
func NormalizeDirectoryIndexMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case DirectoryIndexModeEnabled:
		return DirectoryIndexModeEnabled
	case DirectoryIndexModeDisabled:
		return DirectoryIndexModeDisabled
	default:
		return DirectoryIndexModeDefault
	}
}

// ValidDirectoryIndexRuleMode reports whether mode is a per-directory
// override mode. Unlike the whole-site mode, "default" is not allowed: a
// rule must explicitly turn the listing on or off.
func ValidDirectoryIndexRuleMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case DirectoryIndexRuleModeEnabled, DirectoryIndexRuleModeDisabled:
		return true
	default:
		return false
	}
}

// NormalizeDirectoryIndexRulePath canonicalises a per-directory rule path
// and reports whether it is acceptable. The canonical form is a
// leading-slash, cleaned path with no trailing slash. It mirrors the
// agent's normalizeProtectedLocation plus the reserved-path and
// unsafe-character guards so the panel never stores a rule the agent would
// refuse to render: path traversal, the document root itself, unsafe nginx
// characters, whitespace/control bytes, the ACME challenge path, and the
// internal error-pages path are all rejected.
func NormalizeDirectoryIndexRulePath(raw string) (string, bool) {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if p == "" {
		return "", false
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", false
		}
	}
	clean := path.Clean(p)
	if clean == "." {
		clean = "/"
	}
	if clean != "/" && strings.HasSuffix(raw, "/") {
		clean += "/"
	}
	if strings.Contains(clean, "..") || strings.ContainsAny(clean, "\x00\r\n\t") {
		return "", false
	}
	if strings.ContainsAny(clean, "?#;${}'\"") {
		return "", false
	}
	for _, r := range clean {
		if unicode.IsSpace(r) {
			return "", false
		}
	}
	if clean == "/" {
		return "", false
	}
	prefix := clean
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if strings.HasPrefix(prefix, "/.well-known/acme-challenge/") {
		return "", false
	}
	if strings.HasPrefix(prefix, "/__phpanel_errors/") {
		return "", false
	}
	return strings.TrimRight(clean, "/"), true
}

// NormalizeHotlinkExtension lower-cases, trims and strips a leading dot.
func NormalizeHotlinkExtension(ext string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ext), ".")))
}

// ValidHotlinkExtension reports whether ext is a safe, non-executable
// file extension (already normalized via NormalizeHotlinkExtension).
func ValidHotlinkExtension(ext string) bool {
	if ext == "" || len(ext) > 10 {
		return false
	}
	for _, r := range ext {
		isLower := r >= 'a' && r <= 'z'
		isDigit := r >= '0' && r <= '9'
		if !isLower && !isDigit {
			return false
		}
	}
	_, executable := executableHotlinkExtensions[ext]
	return !executable
}

// ValidHotlinkHost reports whether host is a referer hostname the agent
// will accept. It mirrors the agent's validateRefererHost exactly so the
// panel rejects what the agent would reject (no silent provisioning
// failures): a single optional wildcard only as a "*." prefix or ".*"
// suffix, otherwise a strict DNS hostname.
func ValidHotlinkHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	if strings.ContainsAny(host, " \t\r\n;{}$\\/'\"") {
		return false
	}
	if strings.Contains(host, "*") {
		if strings.Count(host, "*") != 1 {
			return false
		}
		switch {
		case strings.HasPrefix(host, "*."):
			return validDNSHostname(host[2:])
		case strings.HasSuffix(host, ".*"):
			return validDNSHostname(strings.TrimSuffix(host, ".*"))
		default:
			return false
		}
	}
	return validDNSHostname(host)
}

// validDNSHostname enforces RFC-1123-style hostname labels (1-63 chars,
// alphanumeric or hyphen, no leading/trailing hyphen, no empty labels).
func validDNSHostname(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		if strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			isLetter := r >= 'a' && r <= 'z'
			isDigit := r >= '0' && r <= '9'
			if !isLetter && !isDigit && r != '-' {
				return false
			}
		}
	}
	return true
}

// ValidHotlinkRedirectURL reports whether url is empty (return 403) or an
// absolute http(s) URL safe to land in an nginx return directive.
func ValidHotlinkRedirectURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	if len(raw) > HotlinkMaxRedirectURLBytes {
		return false
	}
	if strings.ContainsAny(raw, " \t\r\n$;{}\\#'\"") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return u.Host != ""
}

func ValidDomainIPRuleAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case DomainIPRuleActionAllow, DomainIPRuleActionDeny:
		return true
	default:
		return false
	}
}

// NormalizeIPOrCIDR trims the value; it does not alter a valid address.
func NormalizeIPOrCIDR(value string) string {
	return strings.TrimSpace(value)
}

// ValidIPOrCIDR reports whether value is a bare IPv4/IPv6 address or a
// CIDR block.
func ValidIPOrCIDR(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if strings.Contains(value, "/") {
		_, _, err := net.ParseCIDR(value)
		return err == nil
	}
	return net.ParseIP(value) != nil
}
