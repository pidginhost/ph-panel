package models

import (
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// Site rule kinds. A domain has any number of header, deny and
// front_controller rows, and at most one asset_cache and one canonical_name
// row, which hold a setting.
const (
	SiteRuleHeader          = "header"
	SiteRuleDeny            = "deny"
	SiteRuleFrontController = "front_controller"
	SiteRuleAssetCache      = "asset_cache"
	SiteRuleCanonicalName   = "canonical_name"
)

// Canonical name settings: serve the domain under www.<domain> or under the
// bare domain, redirecting the other name.
const (
	CanonicalWWW  = "www"
	CanonicalApex = "apex"
)

// Limits the node also applies; the panel refuses past them first so one
// domain's rules cannot stop its vhost from updating.
const (
	DomainMaxHeaderRules      = 200
	DomainMaxHeaderNames      = 50
	DomainMaxHeadersPerPath   = 20
	DomainMaxHeaderPaths      = 100
	DomainMaxDenyPaths        = 100
	DomainMaxFrontControllers = 50
	DomainMaxRuleRedirects    = 500
	siteRulePathMax           = 512
	siteRuleValueMax          = 2000
	siteRuleHeaderNameMax     = 100
	siteRuleTokenMax          = 4000
)

// DomainSiteRule is one of a domain's own rules. For a header Name and
// Value are the header; for a front controller Value is the script.
type DomainSiteRule struct {
	ID        uuid.UUID `json:"id"`
	AccountID uuid.UUID `json:"account_id"`
	DomainID  uuid.UUID `json:"domain_id"`
	Kind      string    `json:"kind"`
	Path      string    `json:"path"`
	Name      string    `json:"name"`
	Value     string    `json:"value"`
	CreatedAt time.Time `json:"created_at"`
}

// rulePathChars are the ASCII characters a rule path may hold besides
// letters and digits, as in a static site's pidgin.toml.
const rulePathChars = "/-._~!&'()+,;=:@"

// reservedSitePaths are served by the node itself.
var reservedSitePaths = []string{"/.well-known/acme-challenge", "/__phpanel_errors"}

// ReservedSitePath reports paths served by the node itself.
func ReservedSitePath(p string) bool {
	p = strings.TrimRight(strings.TrimSuffix(p, "/*"), "/")
	for _, r := range reservedSitePaths {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	return false
}

// CheckSiteRulePath returns an error code for a path of a header rule,
// denied path or redirect source, or "". A path is exact, or ends in /* for
// a folder and everything below it.
func CheckSiteRulePath(p string) string {
	const bad = "site_rule_invalid_path"
	if !strings.HasPrefix(p, "/") {
		return bad
	}
	if i := strings.IndexByte(p, '*'); i >= 0 && (i != len(p)-1 || p[i-1] != '/') {
		return bad
	}
	encoded := 0
	for _, r := range p {
		switch {
		case r == '*', r < unicode.MaxASCII && (isASCIIAlnum(r) || strings.ContainsRune(rulePathChars, r)):
			encoded++
		case r > unicode.MaxASCII && unicode.IsPrint(r) && !unicode.IsSpace(r):
			encoded += 3 * len(string(r))
		default:
			return bad
		}
	}
	if encoded > siteRulePathMax || strings.Contains(p, "//") {
		return bad
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "." || seg == ".." {
			return bad
		}
	}
	if ReservedSitePath(p) {
		return bad
	}
	return ""
}

// IsRuleRedirect reports whether a redirect needs the node's rule form: a
// folder with everything under it, a target on the same domain, or :splat.
func IsRuleRedirect(source, target string) bool {
	return strings.HasSuffix(source, "/*") || strings.HasPrefix(target, "/") || strings.Contains(target, ":splat")
}

// CheckRuleRedirect returns an error code for a redirect in the rule form,
// or "". It mirrors what the node accepts.
func CheckRuleRedirect(source, target string, preservePath bool) string {
	if code := CheckSiteRulePath(source); code != "" || !redirectPatternFits(source) {
		return "invalid_redirect_source_path"
	}
	if preservePath {
		return "redirect_wildcard_preserve_path"
	}
	const bad = "invalid_redirect_target_url"
	// The agent percent-encodes square brackets in the target.
	if target == "" || len(target)+2*(strings.Count(target, "[")+strings.Count(target, "]")) > siteRuleValueMax {
		return bad
	}
	for i := 0; i < len(target); i++ {
		c := target[i]
		switch {
		case c <= ' ' || c >= unicode.MaxASCII || strings.IndexByte(`$\"<>^`+"`{|}", c) >= 0:
			return bad
		case c == '%' && (i+2 >= len(target) || !isHexByte(target[i+1]) || !isHexByte(target[i+2])):
			return bad
		}
	}
	lower := strings.ToLower(target)
	switch {
	case strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://"):
		rest := target[strings.Index(target, "://")+3:]
		host := rest
		if i := strings.IndexAny(rest, "/?#"); i >= 0 {
			host = rest[:i]
		}
		if !validHostPort(host) {
			return bad
		}
	case strings.HasPrefix(target, "//"):
		return bad
	case !strings.HasPrefix(target, "/"):
		return bad
	}
	if strings.Contains(target, ":splat") && !strings.HasSuffix(source, "/*") {
		return "redirect_splat_without_wildcard"
	}
	if redirectLeadsBack(source, target) {
		return "redirect_loops"
	}
	return ""
}

// The node matches both raw and percent-encoded punctuation in the
// request URI. Count its quoted regular expression after expansion.
func redirectPatternFits(source string) bool {
	prefix, wild := strings.CutSuffix(source, "/*")
	n := len(`"^(?!/\.well-known/acme-challenge/|\z)(?:\?|$)"`)
	if wild {
		n += len(`(?:[/\x5c]+(?<ph_s>[^?]*))?`)
	}
	for i := 0; i < len(prefix); i++ {
		c := prefix[i]
		switch {
		case isASCIIAlnum(rune(c)) || strings.IndexByte("-_~/", c) >= 0:
			n++
		case c == '.':
			n += 2
		default:
			n += len(`(?:\x00|%00)`)
			// A hex letter becomes a character class such as [Aa].
			if c>>4 >= 10 {
				n += 3
			}
			if c&15 >= 10 {
				n += 3
			}
		}
	}
	return n <= siteRuleTokenMax
}

// redirectLeadsBack reports whether a path target is an address the
// redirect's own source matches again.
func redirectLeadsBack(from, to string) bool {
	if !strings.HasPrefix(to, "/") {
		return false
	}
	target := to
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		target = target[:i]
	}
	// Browsers resolve literal and encoded dot segments before following
	// the redirect. Keep a trailing slash distinct from an exact path.
	if decoded, err := url.PathUnescape(target); err == nil {
		target = decoded
	}
	// The agent checks the decoded path before a browser resolves dots.
	if redirectMatchesTarget(from, target) {
		return true
	}
	if strings.Contains(target, "/.") {
		trailing := strings.HasSuffix(target, "/") || strings.HasSuffix(target, "/.") || strings.HasSuffix(target, "/..")
		target = path.Clean(target)
		if trailing && target != "/" {
			target += "/"
		}
		return redirectMatchesTarget(from, target)
	}
	return false
}

func redirectMatchesTarget(from, target string) bool {
	prefix, wild := strings.CutSuffix(from, "/*")
	if !wild {
		return target == from
	}
	under := prefix + "/"
	if head, _, splat := strings.Cut(target, ":splat"); splat {
		return strings.HasPrefix(head, under)
	}
	return target == prefix || strings.HasPrefix(target, under)
}

func validHostPort(s string) bool {
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		port := s[i+1:]
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || port[0] == '+' {
			return false
		}
		s = s[:i]
	}
	if s == "" {
		return false
	}
	for _, r := range s {
		if !isASCIIAlnum(r) && r != '.' && r != '-' {
			return false
		}
	}
	return true
}

// refusedSiteHeaders are set by the web server or could break a response.
var refusedSiteHeaders = []string{
	"Connection", "Content-Encoding", "Content-Length", "Content-Range",
	"Content-Type", "Date", "ETag", "Keep-Alive", "Last-Modified", "Location",
	"Proxy-Connection", "Server", "Set-Cookie", "TE", "Trailer",
	"Transfer-Encoding", "Upgrade", "Vary",
}

// CheckSiteHeader returns an error code for a response header, or "".
func CheckSiteHeader(name, value string) string {
	if name == "" || len(name) > siteRuleHeaderNameMax {
		return "site_rule_invalid_header_name"
	}
	for _, r := range name {
		if !isASCIIAlnum(r) && r != '-' {
			return "site_rule_invalid_header_name"
		}
	}
	for _, refused := range refusedSiteHeaders {
		if strings.EqualFold(refused, name) {
			return "site_rule_header_not_allowed"
		}
	}
	// nginx quotes the value, escapes quotes and backslashes, and uses
	// a variable for each literal dollar sign.
	rendered := 2 + len(value) + strings.Count(value, `"`) + strings.Count(value, `\`) +
		strings.Count(value, "$")*(len("${ph_dollar}")-1)
	if len(value) > siteRuleValueMax || rendered > siteRuleTokenMax {
		return "site_rule_invalid_header_value"
	}
	for i := 0; i < len(value); i++ {
		if value[i] < ' ' || value[i] >= unicode.MaxASCII {
			return "site_rule_invalid_header_value"
		}
	}
	return ""
}

// CheckFrontController returns an error code for a front controller, or "".
// Folder and script hold letters, digits and - . _ ~ / only; the script is
// a .php file.
func CheckFrontController(path, script string) string {
	if !frontControllerPath(path) {
		return "site_rule_invalid_path"
	}
	if !frontControllerPath(script) || !strings.HasSuffix(script, ".php") || strings.HasSuffix(script, "/") {
		return "site_rule_invalid_script"
	}
	return ""
}

func frontControllerPath(p string) bool {
	if p == "" || p[0] != '/' || len(p) > siteRulePathMax {
		return false
	}
	for _, r := range p {
		if !isASCIIAlnum(r) && !strings.ContainsRune("-._~/", r) {
			return false
		}
	}
	return !strings.Contains(p, "//") && !strings.Contains(p, "/.") && !ReservedSitePath(p)
}

// FrontControllerInsideProtected reports whether a front controller's folder
// is a protected folder or inside one. Its location would out-rank the
// protected folder's and serve it without a password. Whole-site protection
// applies to every location, so it does not count.
func FrontControllerInsideProtected(path string, protected []ProtectedDirectory) bool {
	if path == "/" {
		return false
	}
	prefix := strings.TrimSuffix(path, "/") + "/"
	for _, pd := range protected {
		p := "/" + strings.Trim(strings.TrimSpace(pd.Path), "/")
		if p == "/" {
			continue
		}
		if strings.HasPrefix(prefix, p+"/") {
			return true
		}
	}
	return false
}

// NormalizeFrontControllerPath drops a folder's final slash.
func NormalizeFrontControllerPath(p string) string {
	p = strings.TrimSpace(p)
	// Keep empty segments visible to validation, including a final //.
	if p != "/" && !strings.HasSuffix(p, "//") {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

func isASCIIAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func isHexByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// SiteRuleLimit returns "site_rules_limit_reached" when adding rule to a
// domain holding existing would pass the node's limits, or "".
func SiteRuleLimit(existing []DomainSiteRule, rule *DomainSiteRule) string {
	count := 0
	names := map[string]bool{}
	paths := map[string]int{}
	for _, e := range existing {
		if e.Kind != rule.Kind {
			continue
		}
		count++
		if e.Kind == SiteRuleHeader {
			paths[e.Path]++
			if !strings.EqualFold(e.Name, "cache-control") {
				names[strings.ToLower(e.Name)] = true
			}
		}
	}
	switch rule.Kind {
	case SiteRuleHeader:
		lower := strings.ToLower(rule.Name)
		if count >= DomainMaxHeaderRules ||
			paths[rule.Path] >= DomainMaxHeadersPerPath ||
			(paths[rule.Path] == 0 && len(paths) >= DomainMaxHeaderPaths) ||
			(lower != "cache-control" && !names[lower] && len(names) >= DomainMaxHeaderNames) {
			return "site_rules_limit_reached"
		}
	case SiteRuleDeny:
		if count >= DomainMaxDenyPaths {
			return "site_rules_limit_reached"
		}
	case SiteRuleFrontController:
		if count >= DomainMaxFrontControllers {
			return "site_rules_limit_reached"
		}
	}
	return ""
}
