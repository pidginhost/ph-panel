package cpanel

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Status of one .htaccess finding.
const (
	// HtaccessCovered: PH Panel already does this for every site.
	HtaccessCovered = "covered"
	// HtaccessEquivalent: a panel feature does exactly this.
	HtaccessEquivalent = "equivalent"
	// HtaccessManual: a panel feature can do this, with the operator's input.
	HtaccessManual = "manual"
	// HtaccessUnsupported: PH Panel has no equivalent.
	HtaccessUnsupported = "unsupported"
)

// HtaccessFinding is one rule of an .htaccess file the site relied on, as
// it applies to one domain. Feature names what covers it, what to use
// instead, or why it is unsupported; the panel translates it.
type HtaccessFinding struct {
	Domain    string `json:"domain"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Directive string `json:"directive"`
	Text      string `json:"text"`
	Status    string `json:"status"`
	Feature   string `json:"feature"`
	// Rule is what an applied import creates for an equivalent finding.
	Rule *HtaccessRule `json:"rule,omitempty"`
}

// Kinds of HtaccessRule.
const (
	HtaccessRuleRedirect        = "redirect"
	HtaccessRuleIPDeny          = "ip_deny"
	HtaccessRuleHeader          = "header"
	HtaccessRuleFrontController = "front_controller"
	HtaccessRuleCanonicalName   = "canonical_name"
)

// HtaccessRule is the panel row an equivalent finding stands for. Redirect:
// Path to Value with Status. IP deny: Hosts. Header: Name and Value under
// Path. Front controller: Path to the script in Value. Canonical name:
// Value is models.CanonicalWWW or models.CanonicalApex.
type HtaccessRule struct {
	Kind   string   `json:"kind"`
	Path   string   `json:"path,omitempty"`
	Name   string   `json:"name,omitempty"`
	Value  string   `json:"value,omitempty"`
	Status int      `json:"status,omitempty"`
	Hosts  []string `json:"hosts,omitempty"`
}

// htaccessFeatureText describes each Feature for the command line; the web
// UI has its own translations under cpanelMigrations.htaccess.feature.
var htaccessFeatureText = map[string]string{
	"front_controller":    "requests for missing files go to the application's index.php",
	"request_headers":     "PHP receives every request header",
	"https":               "HTTP is redirected to HTTPS once the certificate is ready",
	"canonical_name":      "www and bare domain redirect",
	"redirect":            "redirect on the domain page",
	"ip_rules":            "IP access rules on the domain page",
	"directory_listing":   "directory listing setting on the domain page",
	"directory_index":     "index.php, then index.html, is the folder index",
	"dotfiles":            "files starting with a dot are never served",
	"error_page":          "custom error page on the domain page",
	"protected_directory": "password-protected directory; users need new passwords",
	"user_ini":            "move PHP settings to a .user.ini file or the PHP settings page",
	"php_version":         "choose the PHP version on the domain page",
	"headers":             "response headers",
	"asset_cache":         "browser caching of static files",
	"deny_path":           "blocking access to a path",
	"document_root":       "point the domain's document root at the folder instead",
	"cache_plugin":        "a caching plugin's server rules; the plugin still works without them",
	"handler":             "handlers and file types are fixed by the server",
	"charset":             "character set headers",
	"compression":         "compression is set by the server",
	"environment":         "environment variables",
	"options":             "server options",
	"rewrite":             "rewrite rule",
	"syntax":              "the file's sections do not balance, so Apache refused it",
	"not_checked":         "the file was not checked",
	"unknown":             "unknown directive",
}

// HtaccessFeatureText returns the command-line description of a Feature.
func HtaccessFeatureText(feature string) string {
	if s, ok := htaccessFeatureText[feature]; ok {
		return s
	}
	return feature
}

// Limits on what one archive's .htaccess files can add to a plan, which is
// stored and shown whole.
const (
	htaccessMaxLines           = 10000
	htaccessMaxFindingsPerFile = 200
	htaccessMaxFindings        = 5000
	htaccessMaxText            = 300
)

// The agent marks an .htaccess file it sent without its body with this PAX
// record. Its values are the agent's metadata contract.
const (
	htaccessOmittedPAXKey   = "PHPANEL.omitted"
	htaccessOmittedTooLarge = "too-large"
	htaccessOmittedTooMany  = "too-many"
)

// htaccessMaxBodyBytes and htaccessMaxFiles mirror the agent's limits, so
// the panel holds no more than the agent sends even from an archive it did
// not filter.
const (
	htaccessMaxBodyBytes = 256 << 10
	htaccessMaxFiles     = 2000
)

// htaccessFile is one .htaccess of the account's home. dir is its folder
// relative to the home, "" for the home itself; body is nil when the file
// was not sent or read.
type htaccessFile struct {
	dir  string
	body []byte
}

// htaccessArchivePath returns the path of an .htaccess file relative to the
// account's home, anchored like the agent's filter: a homedir folder at the
// archive root or one level below it.
func htaccessArchivePath(name string) (string, bool) {
	segs := strings.Split(name, "/")
	n := len(segs)
	if segs[n-1] != ".htaccess" {
		return "", false
	}
	switch {
	case n >= 2 && segs[0] == "homedir":
		return strings.Join(segs[1:], "/"), true
	case n >= 3 && segs[1] == "homedir":
		return strings.Join(segs[2:], "/"), true
	}
	return "", false
}

func (c *collector) readHtaccess(rel string, hdr *tar.Header, r io.Reader) {
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	// A nonempty member in a local archive cannot be an agent omission.
	omitted := ""
	if hdr.Size == 0 {
		omitted = hdr.PAXRecords[htaccessOmittedPAXKey]
	}
	if len(c.htaccess)+c.htaccessSkipped >= htaccessMaxFiles || omitted == htaccessOmittedTooMany {
		c.htaccessSkipped++
		return
	}
	f := htaccessFile{dir: dir}
	if omitted == "" && hdr.Size >= 0 && hdr.Size <= htaccessMaxBodyBytes {
		body := make([]byte, hdr.Size)
		if _, err := io.ReadFull(r, body); err != nil {
			c.warn("read " + clipText(rel, htaccessMaxText) + ": " + err.Error())
		} else {
			f.body = body
		}
	}
	c.htaccess = append(c.htaccess, f)
}

// reportHtaccess classifies every .htaccess file for each site it applies
// to: the site whose document root holds it most closely, and the sites
// whose roots lie below it, which inherit it.
func (c *collector) reportHtaccess(p *MigrationPlan) {
	if len(c.htaccess) == 0 && c.htaccessSkipped == 0 {
		return
	}
	// Later matching headers win on the node. Apply parent settings
	// before child overrides, independent of archive member order.
	sort.SliceStable(c.htaccess, func(i, j int) bool {
		return strings.Count(c.htaccess[i].dir, "/") < strings.Count(c.htaccess[j].dir, "/")
	})
	roots := make([]string, len(p.Domains))
	owners := make([]string, len(c.htaccess))
	for i, d := range p.Domains {
		root := planRoot(d)
		roots[i] = root
		for j, f := range c.htaccess {
			if len(root) > len(owners[j]) && under(f.dir, root) {
				owners[j] = root
			}
		}
	}

	// Whether a file produces any findings is independent of the site.
	empty := make([]bool, len(c.htaccess))
	cut := false
	for i, d := range p.Domains {
		root := roots[i]
		if root == "" {
			continue
		}
		domain := clipText(d.Name, htaccessMaxText)
		unsupported := 0
		for j, f := range c.htaccess {
			if empty[j] {
				continue
			}
			site := htaccessSite{Domain: domain}
			switch {
			case owners[j] == root:
				site.Dir = strings.TrimPrefix(strings.TrimPrefix(f.dir, root), "/")
			case under(root, f.dir):
				site.Inherited = true
			default:
				continue
			}
			var findings []HtaccessFinding
			if f.body == nil {
				findings = []HtaccessFinding{{Status: HtaccessUnsupported, Feature: "not_checked"}}
			} else {
				findings = classifyHtaccess(site, f.body)
			}
			if len(findings) == 0 {
				empty[j] = true
				continue
			}
			file := clipText(path.Join(f.dir, ".htaccess"), htaccessMaxText)
			for _, finding := range findings {
				if len(p.Htaccess) >= htaccessMaxFindings {
					cut = true
					break
				}
				finding.Domain, finding.File = domain, file
				p.Htaccess = append(p.Htaccess, finding)
				if finding.Status == HtaccessUnsupported {
					unsupported++
				}
			}
			if cut {
				break
			}
		}
		if unsupported > 0 {
			p.Warnings = append(p.Warnings, htaccessSummary(domain, unsupported))
		}
		if cut {
			p.Warnings = append(p.Warnings, fmt.Sprintf("the .htaccess report stops after %d rules", htaccessMaxFindings))
			break
		}
	}
	if c.htaccessSkipped == 1 {
		p.Warnings = append(p.Warnings, "1 more .htaccess file was not checked")
	} else if c.htaccessSkipped > 1 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%d more .htaccess files were not checked", c.htaccessSkipped))
	}
}

// under reports whether folder a is folder b or lies below it; "" is the
// home.
func under(a, b string) bool {
	rest, ok := strings.CutPrefix(a, b)
	return b == "" || (ok && (rest == "" || strings.HasPrefix(rest, "/")))
}

// htaccessSite places one .htaccess file relative to one site.
type htaccessSite struct {
	Domain string
	// Dir is the file's folder as a URL path below the document root,
	// without slashes at either end: "" at the document root.
	Dir string
	// Inherited: the file sits above the document root. Apache applies it
	// to the site, but its paths are relative to another folder, so nothing
	// in it is an exact equivalent.
	Inherited bool
}

type htaccessLine struct {
	n    int
	text string
}

type htaccessSection struct {
	name    string
	args    []string
	line    int
	deny    bool
	other   bool
	granted bool
}

type htaccessClassifier struct {
	site     htaccessSite
	findings []HtaccessFinding
	stack    []htaccessSection
	// skipUntil is the name of a caching plugin's marker block being skipped.
	skipUntil string
	ends      map[string]int
	// skipped tracks a section whose contents are reported as one finding.
	skipped int
	conds   []rewriteCond
	base    string
	// passThrough: an earlier rule serves existing files as they are, so a
	// later rule without file conditions is a front controller.
	passThrough        bool
	auth               bool
	mixedAccess        bool
	allowAll           bool
	allowFirst         bool
	ipCount            int
	overflow           bool
	syntax             bool
	rewriteOff         bool
	requireAll         bool
	otherRequire       bool
	headerWrites       map[string]int
	rewriteBlocked     bool
	conditionalRewrite bool
	indexException     bool
	fixedRedirect      bool
	canonicalRules     int
	// rule is the payload of the finding the next add records.
	rule *HtaccessRule
}

// classifyHtaccess reports the rules of one .htaccess file as they apply to
// site. It only reads the text; nothing in it is executed.
func classifyHtaccess(site htaccessSite, body []byte) []HtaccessFinding {
	c := &htaccessClassifier{site: site, headerWrites: map[string]int{}}
	if bytes.IndexByte(body, 0) >= 0 || !utf8.Valid(body) {
		c.add(0, "", "", HtaccessUnsupported, "not_checked")
		return c.findings
	}
	lines, truncated := htaccessLines(body)
	c.ends = make(map[string]int)
	for _, l := range lines {
		if strings.HasPrefix(l.text, "#") {
			text := strings.TrimSpace(l.text[1:])
			if name, ok := strings.CutPrefix(text, "END "); ok {
				c.ends[strings.TrimSpace(name)] = l.n
			}
		}
	}
	for _, l := range lines {
		c.line(l)
		if c.overflow {
			break
		}
	}
	if !truncated && !c.overflow {
		for _, s := range c.stack {
			c.add(s.line, "<"+s.name+">", "", HtaccessUnsupported, "syntax")
			if c.overflow {
				break
			}
		}
	}
	if truncated {
		c.add(htaccessMaxLines, "", "", HtaccessUnsupported, "not_checked")
	}
	uncertain := c.site.Inherited || c.overflow || truncated || c.syntax
	// Allow,Deny defaults to denial. Deny,Allow lets Allow from all
	// override every denial. Neither is a simple list of blocked addresses.
	mixed := c.mixedAccess || c.ipCount > models.DomainMaxIPRules || c.allowAll != c.allowFirst || (c.requireAll && c.otherRequire)
	for i := range c.findings {
		f := &c.findings[i]
		if c.rewriteOff && strings.EqualFold(f.Directive, "RewriteRule") {
			f.Status, f.Feature = HtaccessUnsupported, "rewrite"
		}
		if f.Status == HtaccessEquivalent && strings.EqualFold(f.Directive, "RewriteRule") &&
			(c.conditionalRewrite || (f.Feature == "canonical_name" && c.canonicalRules > 1)) {
			f.Status = HtaccessManual
		}
		if f.Status == HtaccessEquivalent && (uncertain || (mixed && f.Feature == "ip_rules")) {
			f.Status = HtaccessManual
		}
		// Multiple Header actions on one field depend on Apache's merge
		// order. A single row cannot reproduce that sequence.
		if f.Rule != nil && f.Rule.Kind == HtaccessRuleHeader && c.headerWrites[strings.ToLower(f.Rule.Name)] > 1 {
			f.Status = HtaccessManual
		}
		if f.Status != HtaccessEquivalent {
			f.Rule = nil
		}
	}
	return c.findings
}

// htaccessLines splits the file into directives: comments stay, a line
// ending in a backslash continues on the next, and each keeps the number of
// its first line.
func htaccessLines(body []byte) ([]htaccessLine, bool) {
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	var out []htaccessLine
	var cur strings.Builder
	start := 1
	for n := 1; len(body) > 0; n++ {
		if n > htaccessMaxLines {
			return out, true
		}
		var raw []byte
		raw, body, _ = bytes.Cut(body, []byte("\n"))
		raw = bytes.TrimSuffix(raw, []byte("\r"))
		if bytes.HasSuffix(raw, []byte("\\")) && len(body) > 0 {
			cur.Write(raw[:len(raw)-1])
			continue
		}
		cur.Write(raw)
		out = append(out, htaccessLine{n: start, text: strings.TrimSpace(cur.String())})
		cur.Reset()
		start = n + 1
	}
	return out, false
}

func (c *htaccessClassifier) add(line int, directive, text, status, feature string) {
	rule := c.rule
	c.rule = nil
	if len(c.findings) >= htaccessMaxFindingsPerFile {
		c.overflow = true
		c.findings[len(c.findings)-1] = HtaccessFinding{Status: HtaccessUnsupported, Feature: "not_checked"}
		return
	}
	if feature == "syntax" {
		c.syntax = true
	}
	inRequireAll := feature == "ip_rules" && len(c.stack) == 1 && strings.EqualFold(c.stack[0].name, "RequireAll")
	if status == HtaccessEquivalent && !inRequireAll && !c.loadedModulesOnly() {
		status = HtaccessManual
	}
	c.findings = append(c.findings, HtaccessFinding{
		Line:      line,
		Directive: clipText(directive, 64),
		Text:      clipText(htaccessPreview(directive, text, feature), htaccessMaxText),
		Status:    status,
		Feature:   feature,
		Rule:      rule,
	})
}

// loadedModules are the modules every cPanel Apache loads, so a rule inside
// <IfModule> for one of them always applies.
var loadedModules = map[string]bool{
	"mod_rewrite.c": true, "rewrite_module": true,
	"mod_headers.c": true, "headers_module": true,
	"mod_alias.c": true, "alias_module": true,
}

// loadedModulesOnly reports that every open section is an <IfModule> for a
// module that is always loaded.
func (c *htaccessClassifier) loadedModulesOnly() bool {
	for _, s := range c.stack {
		if !strings.EqualFold(s.name, "IfModule") || len(s.args) != 1 || !loadedModules[strings.ToLower(s.args[0])] {
			return false
		}
	}
	return true
}

// The plan persists beyond review. Decide which values to omit independently
// of classification, including when a rule contains unsupported flags.
var privateHeader = regexp.MustCompile(`(?i)authorization|cookie|token|key|secret|password`)
var ipRequirement = regexp.MustCompile(`(?i)^require\s+(not\s+)?ip\s+`)
var privateRewriteFlag = regexp.MustCompile(`(?i)[\[,]\s*(e|env|co|cookie)=`)

func htaccessPreview(directive, text, feature string) string {
	if text == "" {
		return ""
	}
	name := strings.ToLower(directive)
	switch {
	case feature == "environment", feature == "user_ini", feature == "unknown",
		name == "requestheader", name == "header" && privateHeader.MatchString(text),
		name == "rewriterule" && privateRewriteFlag.MatchString(text),
		name == "require" && feature == "ip_rules" && !ipRequirement.MatchString(text),
		name == "errordocument", strings.ContainsAny(text, "?@") && (name == "rewriterule" || strings.HasPrefix(name, "redirect")),
		feature == "rewrite" && strings.HasPrefix(name, "<"):
		return directive + " ..."
	}
	return text
}

// clipText keeps at most max bytes of s, never inside a character, with
// control characters replaced: the text is shown to the operator.
func clipText(s string, max int) string {
	if max <= 0 {
		return ""
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
	if len(s) <= max {
		return s
	}
	suffix := "..."
	if max < len(suffix) {
		suffix = ""
	}
	cut := max - len(suffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}

// cachePlugins name the marker blocks caching plugins write. Their rules
// serve the plugin's cached pages from disk; without them the plugin serves
// them through PHP.
var cachePlugins = []string{"W3TC", "WP Rocket", "WP Fastest Cache", "WPSuperCache", "LSCACHE", "LiteSpeed", "WP-Optimize", "Hummingbird", "Comet Cache"}

func (c *htaccessClassifier) line(l htaccessLine) {
	if l.text == "" {
		return
	}
	if strings.HasPrefix(l.text, "#") {
		c.comment(l)
		return
	}
	if c.skipUntil != "" {
		return
	}
	if strings.HasPrefix(l.text, "</") {
		c.closeSection(l)
		return
	}
	if strings.HasPrefix(l.text, "<") {
		c.openSection(l)
		return
	}
	if c.skipped > 0 {
		// A conditional write still changes the result of an outer Header.
		if args := splitArgs(l.text); len(args) > 0 && strings.EqualFold(args[0], "header") {
			c.countHeaderWrite(args[1:])
		}
		if c.skipped == 1 {
			s := &c.stack[len(c.stack)-1]
			switch strings.ToLower(strings.Join(strings.Fields(l.text), " ")) {
			case "deny from all", "require all denied":
				s.deny = true
			case "order allow,deny":
			default:
				s.other = true
			}
		}
		return
	}
	c.directive(l)
}

func (c *htaccessClassifier) comment(l htaccessLine) {
	text := strings.TrimSpace(strings.TrimPrefix(l.text, "#"))
	if c.skipUntil != "" {
		if name, ok := strings.CutPrefix(text, "END "); ok && c.skipUntil == strings.TrimSpace(name) {
			c.skipUntil = ""
		}
		return
	}
	name, ok := strings.CutPrefix(text, "BEGIN ")
	if !ok || c.skipped > 0 {
		return
	}
	name = strings.TrimSpace(name)
	for _, p := range cachePlugins {
		if name == p || strings.HasPrefix(name, p+" ") {
			if c.ends[name] > l.n {
				c.skipUntil = name
			} else if c.ends[p] > l.n {
				c.skipUntil = p
			} else {
				return
			}
			c.add(l.n, "# BEGIN "+name, l.text, HtaccessUnsupported, "cache_plugin")
			return
		}
	}
}

// Sections whose contents apply as if they stood outside them.
var transparentSections = map[string]bool{
	"ifmodule": true, "ifversion": true, "ifdefine": true, "iffile": true, "ifdirective": true, "ifsection": true, "requireall": true,
}

func (c *htaccessClassifier) openSection(l htaccessLine) {
	inner := strings.TrimSuffix(strings.TrimPrefix(l.text, "<"), ">")
	args := splitArgs(inner)
	if len(args) == 0 || !strings.HasSuffix(l.text, ">") {
		c.add(l.n, "", "", HtaccessUnsupported, "syntax")
		return
	}
	s := htaccessSection{name: args[0], args: args[1:], line: l.n}
	if c.skipped > 0 {
		c.stack[len(c.stack)-1].other = true
	}
	c.stack = append(c.stack, s)
	if c.skipped > 0 {
		c.skipped++
		return
	}
	lower := strings.ToLower(s.name)
	switch {
	case transparentSections[lower]:
	case lower == "files" || lower == "filesmatch":
		// Reported as a whole when the section closes.
		c.skipped = 1
	default:
		c.skipped = 1
		c.add(l.n, "<"+s.name+">", l.text, HtaccessUnsupported, "rewrite")
	}
}

func (c *htaccessClassifier) closeSection(l htaccessLine) {
	name := strings.TrimSuffix(strings.TrimPrefix(l.text, "</"), ">")
	if !strings.HasSuffix(l.text, ">") || len(c.stack) == 0 || !strings.EqualFold(c.stack[len(c.stack)-1].name, strings.TrimSpace(name)) {
		c.add(l.n, l.text, l.text, HtaccessUnsupported, "syntax")
		return
	}
	s := c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
	if c.skipped == 0 {
		if strings.EqualFold(s.name, "RequireAll") {
			if !s.granted || c.requireAll {
				c.mixedAccess = true
			}
			c.requireAll = true
		}
		return
	}
	c.skipped--
	if c.skipped == 0 && (strings.EqualFold(s.name, "files") || strings.EqualFold(s.name, "filesmatch")) {
		c.filesSection(s)
	}
}

// filesSection reports a <Files> or <FilesMatch> section. One that only
// keeps dot files private is what every site gets.
func (c *htaccessClassifier) filesSection(s htaccessSection) {
	text := "<" + s.name + " " + strings.Join(s.args, " ") + ">"
	if s.deny && !s.other && dotfilePattern(s) {
		c.add(s.line, "<"+s.name+">", text, HtaccessCovered, "dotfiles")
		return
	}
	c.add(s.line, "<"+s.name+">", text, HtaccessUnsupported, "deny_path")
}

func dotfilePattern(s htaccessSection) bool {
	if strings.EqualFold(s.name, "files") && len(s.args) == 1 {
		return strings.HasPrefix(s.args[0], ".") && !strings.HasPrefix(s.args[0], ".well-known")
	}
	if (strings.EqualFold(s.name, "filesmatch") && len(s.args) == 1) || (len(s.args) == 2 && s.args[0] == "~") {
		switch s.args[len(s.args)-1] {
		case `^\.`, `^\.ht`, `^\.ht.*$`, `^\.htaccess$`, `^\..*$`:
			return true
		}
	}
	return false
}

// Directives that only take part in another directive's meaning.
var quietDirectives = map[string]bool{
	"expiresactive": true,
	"authname":      true, "authuserfile": true, "authgroupfile": true, "authbasicprovider": true,
	"serversignature": true, "fileetag": true,
}

var phpHandler = regexp.MustCompile(`(?i)^application/x-httpd-(?:ea-|alt-)?php\d+`)

func (c *htaccessClassifier) directive(l htaccessLine) {
	args := splitArgs(l.text)
	if len(args) == 0 {
		c.syntax = true
		c.add(l.n, "", "", HtaccessUnsupported, "unknown")
		return
	}
	name := args[0]
	lower := strings.ToLower(name)
	c.rule = nil
	add := func(status, feature string) {
		c.add(l.n, name, l.text, status, feature)
	}
	switch lower {
	case "rewriteengine":
		if !c.loadedModulesOnly() {
			c.conditionalRewrite = true
		}
		c.rewriteOff = len(args) != 2 || !strings.EqualFold(args[1], "on")
	case "order":
		if !c.loadedModulesOnly() {
			c.mixedAccess = true
		}
		c.allowFirst = len(args) == 2 && strings.EqualFold(args[1], "allow,deny")
		if len(args) != 2 || (!c.allowFirst && !strings.EqualFold(args[1], "deny,allow")) {
			c.mixedAccess = true
			add(HtaccessUnsupported, "ip_rules")
		}
	case "rewritebase":
		if !c.loadedModulesOnly() {
			c.conditionalRewrite = true
		}
		if len(args) > 1 {
			c.base = args[1]
		}
	case "rewritecond":
		if cond, ok := parseRewriteCond(args); ok && c.loadedModulesOnly() {
			c.conds = append(c.conds, cond)
		} else {
			c.conds = append(c.conds, rewriteCond{invalid: true})
		}
	case "rewriterule":
		conds := c.conds
		c.conds = nil
		status, feature := c.rewriteRule(args, conds)
		if feature == "canonical_name" {
			c.canonicalRules++
		}
		if status == HtaccessEquivalent && feature == "redirect" {
			c.fixedRedirect = true
		}
		// An earlier rewrite may stop processing or change the address
		// before this one runs. nginx applies the imported rule directly.
		if status == HtaccessEquivalent && c.rewriteBlocked {
			status = HtaccessManual
		}
		if status == HtaccessUnsupported || status == HtaccessManual || feature == "front_controller" {
			c.rewriteBlocked = true
		}
		if status != "" {
			add(status, feature)
		}
	case "redirect", "redirectpermanent", "redirecttemp", "redirectmatch":
		add(aliasRedirect(lower, args[1:]))
	case "options":
		add(htaccessOptions(args[1:]))
	case "directoryindex":
		add(directoryIndex(args[1:]))
	case "errordocument":
		if len(args) > 1 && (args[1] == "403" || args[1] == "404" || args[1] == "500") {
			add(HtaccessManual, "error_page")
		} else {
			add(HtaccessUnsupported, "error_page")
		}
	case "authtype":
		c.auth = true
		add(HtaccessManual, "protected_directory")
	case "require":
		if len(c.stack) != 1 || !strings.EqualFold(c.stack[0].name, "RequireAll") {
			c.otherRequire = true
		}
		c.require(l, args[1:])
	case "allow", "deny":
		if !c.loadedModulesOnly() {
			c.mixedAccess = true
		}
		c.allowDeny(l, lower, args[1:])
	case "php_value", "php_flag", "php_admin_value", "php_admin_flag":
		add(HtaccessManual, "user_ini")
	case "addhandler", "sethandler", "addtype", "forcetype", "action", "removehandler", "addencoding":
		if len(args) > 1 && phpHandler.MatchString(args[1]) {
			add(HtaccessManual, "php_version")
		} else {
			add(HtaccessUnsupported, "handler")
		}
	case "header":
		c.countHeaderWrite(args[1:])
		add(c.header(args[1:]))
	case "requestheader":
		add(HtaccessUnsupported, "headers")
	case "expiresbytype", "expiresdefault":
		add(HtaccessUnsupported, "asset_cache")
	case "adddefaultcharset", "addcharset", "charsetdefault":
		add(HtaccessUnsupported, "charset")
	case "addoutputfilterbytype", "addoutputfilter", "setoutputfilter", "browsermatch", "deflatecompressionlevel":
		add(HtaccessUnsupported, "compression")
	case "setenvif", "setenvifnocase":
		if len(args) == 4 && strings.EqualFold(args[1], "Authorization") && (args[2] == "(.*)" || args[2] == "(.+)") && strings.EqualFold(args[3], "HTTP_AUTHORIZATION=$1") {
			add(HtaccessCovered, "request_headers")
		} else {
			add(HtaccessUnsupported, "environment")
		}
	case "cgipassauth":
		if len(args) == 2 && strings.EqualFold(args[1], "on") {
			add(HtaccessCovered, "request_headers")
		} else {
			add(HtaccessUnsupported, "request_headers")
		}
	case "setenv", "passenv", "unsetenv":
		add(HtaccessUnsupported, "environment")
	case "satisfy":
		c.mixedAccess = true
		if !c.auth {
			add(HtaccessUnsupported, "protected_directory")
		}
	default:
		if !quietDirectives[lower] {
			add(HtaccessUnsupported, "unknown")
		}
	}
}

// require reports a Require line. Those about logged-in users belong to the
// AuthType already reported, and "all granted" is the default.
func (c *htaccessClassifier) require(l htaccessLine, args []string) {
	words := strings.ToLower(strings.Join(args, " "))
	switch {
	case words == "all granted":
		if len(c.stack) > 0 {
			c.stack[len(c.stack)-1].granted = true
		}
	case words == "valid-user" || strings.HasPrefix(words, "user ") || strings.HasPrefix(words, "group "):
		if !c.auth {
			c.add(l.n, "Require", l.text, HtaccessUnsupported, "protected_directory")
		}
	case words == "all denied":
		c.mixedAccess = true
		c.add(l.n, "Require", l.text, HtaccessUnsupported, "deny_path")
	case len(args) > 2 && strings.EqualFold(args[0], "not") && strings.EqualFold(args[1], "ip"):
		inAll := len(c.stack) == 1 && strings.EqualFold(c.stack[0].name, "RequireAll")
		c.ipRule(l, "Require", args[2:], inAll)
	case len(args) > 1 && strings.EqualFold(args[0], "ip"):
		c.ipRule(l, "Require", args[1:], false)
	default:
		c.add(l.n, "Require", l.text, HtaccessUnsupported, "ip_rules")
	}
}

func (c *htaccessClassifier) allowDeny(l htaccessLine, directive string, args []string) {
	name := strings.ToUpper(directive[:1]) + directive[1:]
	if len(args) < 2 || !strings.EqualFold(args[0], "from") {
		c.add(l.n, name, l.text, HtaccessUnsupported, "ip_rules")
		return
	}
	hosts := args[1:]
	if len(hosts) == 1 && strings.EqualFold(hosts[0], "all") {
		if directive == "deny" {
			c.mixedAccess = true
			c.add(l.n, name, l.text, HtaccessUnsupported, "deny_path")
		} else {
			c.allowAll = true
		}
		return
	}
	c.ipRule(l, name, hosts, directive == "deny")
}

// ipRule reports addresses denied or allowed. Only a site-wide list of
// denied addresses is an exact equivalent: an allow list closes the site to
// everyone else, which the operator should decide.
func (c *htaccessClassifier) ipRule(l htaccessLine, name string, hosts []string, deny bool) {
	status := HtaccessEquivalent
	if !deny || c.site.Dir != "" {
		c.mixedAccess = true
		status = HtaccessManual
	}
	c.ipCount += len(hosts)
	for _, h := range hosts {
		if !models.ValidIPOrCIDR(h) {
			status = HtaccessManual
		}
	}
	if status == HtaccessEquivalent {
		c.rule = &HtaccessRule{Kind: HtaccessRuleIPDeny, Hosts: append([]string(nil), hosts...)}
	}
	c.add(l.n, name, l.text, status, "ip_rules")
}

func (c *htaccessClassifier) countHeaderWrite(action []string) {
	if len(action) > 0 && (strings.EqualFold(action[0], "always") || strings.EqualFold(action[0], "onsuccess")) {
		action = action[1:]
	}
	if len(action) > 1 {
		c.headerWrites[strings.ToLower(strings.TrimSuffix(action[1], ":"))]++
	}
}

// header classifies a Header directive. "always set" is sent on every
// answer, as the domain's header rules are; Cache-Control is sent on
// successful answers only, as plain "set" does.
func (c *htaccessClassifier) header(args []string) (string, string) {
	var name, value string
	switch {
	case len(args) == 4 && strings.EqualFold(args[0], "always") && strings.EqualFold(args[1], "set") && !strings.EqualFold(args[2], "Cache-Control"):
		name, value = args[2], args[3]
	case len(args) == 3 && strings.EqualFold(args[0], "set") && strings.EqualFold(args[1], "Cache-Control"):
		name, value = args[1], args[2]
	case len(args) > 0 && (strings.EqualFold(args[0], "set") || strings.EqualFold(args[0], "always")):
		return HtaccessManual, "headers"
	default:
		return HtaccessUnsupported, "headers"
	}
	if models.CheckSiteHeader(name, value) == "site_rule_header_not_allowed" {
		return HtaccessUnsupported, "headers"
	}
	path := "/*"
	if c.site.Dir != "" {
		path = "/" + c.site.Dir + "/*"
	}
	// A value with a format specifier, a private header or a path the
	// panel refuses needs the operator.
	if value == "" || strings.HasPrefix(strings.ToLower(value), "expr=") || strings.ContainsAny(value, "%\\") || strings.Contains(value, "${") ||
		privateHeader.MatchString(value) || privateHeader.MatchString(name) || models.CheckSiteHeader(name, value) != "" || models.CheckSiteRulePath(path) != "" {
		return HtaccessManual, "headers"
	}
	c.rule = &HtaccessRule{Kind: HtaccessRuleHeader, Path: path, Name: name, Value: value}
	return HtaccessEquivalent, "headers"
}

func htaccessOptions(args []string) (string, string) {
	status, feature := HtaccessCovered, "directory_listing"
	for _, a := range args {
		switch strings.ToLower(strings.TrimLeft(a, "+-")) {
		case "indexes":
			if !strings.HasPrefix(a, "-") {
				// Listing is off unless the domain page turns it on.
				if status == HtaccessCovered {
					status = HtaccessManual
				}
			}
		case "followsymlinks", "symlinksifownermatch", "none":
		case "multiviews":
			if !strings.HasPrefix(a, "-") {
				status, feature = HtaccessUnsupported, "options"
			}
		default:
			status, feature = HtaccessUnsupported, "options"
		}
	}
	return status, feature
}

func directoryIndex(args []string) (string, string) {
	if len(args) != 2 || args[0] != "index.php" || args[1] != "index.html" {
		return HtaccessUnsupported, "directory_index"
	}
	return HtaccessCovered, "directory_index"
}

// splitArgs splits a directive into its words the way Apache does: double
// or single quotes group a word, and a backslash before the quote inside
// them stands for the quote. Other backslashes stay for the directive.
func splitArgs(s string) []string {
	var out []string
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		var b strings.Builder
		if q := s[i]; q == '"' || q == '\'' {
			i++
			for i < len(s) && s[i] != q {
				if s[i] == '\\' && i+1 < len(s) && s[i+1] == q {
					i++
				}
				b.WriteByte(s[i])
				i++
			}
			if i == len(s) {
				return nil
			}
			i++
		} else {
			for i < len(s) && s[i] != ' ' && s[i] != '\t' {
				b.WriteByte(s[i])
				i++
			}
		}
		out = append(out, b.String())
	}
	return out
}

type rewriteCond struct {
	test    string
	pattern string
	nocase  bool
	or      bool
	invalid bool
}

func parseRewriteCond(args []string) (rewriteCond, bool) {
	if len(args) < 3 || len(args) > 4 {
		return rewriteCond{}, false
	}
	cond := rewriteCond{test: args[1], pattern: args[2]}
	if len(args) == 4 {
		for _, f := range rewriteFlags(args[3]) {
			switch strings.ToLower(f) {
			case "nc", "nocase":
				cond.nocase = true
			case "or", "ornext":
				cond.or = true
			default:
				return rewriteCond{}, false
			}
		}
	}
	return cond, true
}

func rewriteFlags(s string) []string {
	if len(s) < 3 || s[0] != '[' || s[len(s)-1] != ']' {
		return []string{""}
	}
	s = s[1 : len(s)-1]
	return strings.Split(s, ",")
}

type ruleFlags struct {
	redirect     int // 0: not a redirect
	env          []string
	last         bool
	nocase       bool
	appendQuery  bool
	discardQuery bool
	noEscape     bool
	other        bool
}

func parseRuleFlags(s string) ruleFlags {
	var f ruleFlags
	for _, flag := range rewriteFlags(s) {
		key, value, hasValue := strings.Cut(flag, "=")
		key = strings.ToLower(key)
		if hasValue && key != "r" && key != "redirect" && key != "e" && key != "env" {
			f.other = true
		}

		switch key {
		case "l", "last", "end":
			f.last = true
		case "nc", "nocase":
			f.nocase = true
		case "qsa", "qsappend":
			f.appendQuery = true
		case "qsd", "qsdiscard":
			f.discardQuery = true
		case "ne", "noescape":
			f.noEscape = true
		case "r", "redirect":
			if f.redirect != 0 || (hasValue && value == "") {
				f.other = true
			}
			f.redirect = 302
			if value != "" {
				n, err := strconv.Atoi(value)
				switch {
				case strings.EqualFold(value, "permanent"):
					f.redirect = 301
				case strings.EqualFold(value, "temp"):
				case err == nil && n > 0:
					f.redirect = n
				default:
					f.other = true
				}
			}
		case "e", "env":
			f.env = append(f.env, value)
		default:
			f.other = true
		}
	}
	return f
}

// rewriteRule classifies one RewriteRule with the conditions before it. It
// returns no status for a rule that only takes part in a front controller.
func (c *htaccessClassifier) rewriteRule(args []string, conds []rewriteCond) (string, string) {
	if len(args) < 3 || len(args) > 4 {
		return HtaccessUnsupported, "rewrite"
	}
	pattern, subst := args[1], args[2]
	flags := ruleFlags{}
	if len(args) == 4 {
		flags = parseRuleFlags(args[3])
	}
	for _, cond := range conds {
		if cond.invalid {
			return HtaccessUnsupported, "rewrite"
		}
	}
	if len(flags.env) > 0 && (flags.redirect != 0 || subst != "-") {
		return HtaccessUnsupported, "environment"
	}
	if flags.other || (flags.redirect == 0 && flags.discardQuery) || (flags.redirect != 0 && subst == "-") {
		return HtaccessUnsupported, "rewrite"
	}

	if subst == "-" {
		return c.passRule(pattern, conds, flags)
	}
	if flags.redirect != 0 {
		return c.redirectRule(pattern, subst, conds, flags)
	}
	if script, ok := c.frontController(pattern, subst, conds); ok {
		if !flags.last && c.site.Dir != "" {
			return HtaccessManual, "front_controller"
		}
		return c.frontControllerStatus(script)
	}
	if strings.HasPrefix(strings.TrimPrefix(subst, "/"), "public/") && catchAll(pattern) {
		return HtaccessUnsupported, "document_root"
	}
	return HtaccessUnsupported, "rewrite"
}

// passRule handles a rule that changes nothing in the address.
func (c *htaccessClassifier) passRule(pattern string, conds []rewriteCond, flags ruleFlags) (string, string) {
	if len(flags.env) > 0 {
		for _, cond := range conds {
			if !strings.HasPrefix(cond.test, "%{HTTP:") {
				return HtaccessUnsupported, "environment"
			}
		}
		for _, e := range flags.env {
			name, value, _ := strings.Cut(e, ":")
			header, ok := strings.CutPrefix(value, "%{HTTP:")
			header, closed := strings.CutSuffix(header, "}")
			if !ok || !closed || header == "" || !strings.EqualFold(name, "HTTP_"+strings.ReplaceAll(header, "-", "_")) {
				return HtaccessUnsupported, "environment"
			}
		}
		// Header forwarding is automatic, but a last rule also stops
		// later rewrites from running for these requests.
		if flags.last {
			c.rewriteBlocked = true
		}
		return HtaccessCovered, "request_headers"
	}
	if flags.last && len(conds) == 0 && pattern == `^index\.php$` {
		c.indexException = true
		return "", ""
	}
	if flags.last && catchAll(pattern) && len(conds) > 0 {
		file, dir := false, false
		for i, cond := range conds {
			if !fileTest(cond.test) || cond.or != (i < len(conds)-1) || (cond.pattern != "-f" && cond.pattern != "-d" && cond.pattern != "-l") {
				return HtaccessUnsupported, "rewrite"
			}
			file = file || cond.pattern == "-f"
			dir = dir || cond.pattern == "-d"
		}
		if file && dir && c.loadedModulesOnly() {
			c.passThrough = true
			return "", ""
		}
	}
	return HtaccessUnsupported, "rewrite"
}

func fileTest(test string) bool {
	return test == "%{REQUEST_FILENAME}" || test == "%{SCRIPT_FILENAME}"
}

// catchAll reports a pattern that matches every request.
func catchAll(p string) bool {
	switch p {
	case ".", "^", ".*", "^.*$", "^(.*)$", "(.*)", "^(.*)", "(.*)$", "^(.+)$", ".+", "^.+$":
		return true
	}
	return false
}

// frontController recognises a rule that hands every request for a missing
// file to one script, and returns the script's address.
func (c *htaccessClassifier) frontController(pattern, subst string, conds []rewriteCond) (string, bool) {
	if !catchAll(pattern) || strings.ContainsAny(subst, "$%?") || !strings.HasSuffix(subst, ".php") {
		return "", false
	}
	missingFile := c.passThrough && len(conds) == 0
	missingDir := missingFile
	for _, cond := range conds {
		if !fileTest(cond.test) || cond.or {
			return "", false
		}
		switch cond.pattern {
		case "!-f":
			missingFile = true
		case "!-d":
			missingDir = true
		case "!-l":
		default:
			return "", false
		}
	}
	if !missingFile || !missingDir {
		return "", false
	}
	return c.resolve(subst), true
}

// resolve turns a relative substitution into an address the way Apache does
// in a directory: after RewriteBase, or else after the directory's own path.
func (c *htaccessClassifier) resolve(subst string) string {
	if strings.HasPrefix(subst, "/") {
		return subst
	}
	base := c.base
	if base == "" {
		base = "/" + c.site.Dir
	}
	return strings.TrimSuffix(base, "/") + "/" + subst
}

func (c *htaccessClassifier) frontControllerStatus(script string) (string, string) {
	if c.site.Inherited {
		return HtaccessUnsupported, "front_controller"
	}
	if c.site.Dir == "" {
		if script == "/index.php" {
			return HtaccessCovered, "front_controller"
		}
		return HtaccessUnsupported, "front_controller"
	}
	// A subfolder's application is a PHP app folder on the domain.
	dir := "/" + c.site.Dir
	if !strings.HasPrefix(script, dir+"/") || models.CheckFrontController(dir, script) != "" {
		return HtaccessManual, "front_controller"
	}
	c.rule = &HtaccessRule{Kind: HtaccessRuleFrontController, Path: dir, Value: script}
	return HtaccessEquivalent, "front_controller"
}

var hostVariables = []string{"%{HTTP_HOST}", "%{SERVER_NAME}"}

// redirectRule classifies a RewriteRule with the R flag.
func (c *htaccessClassifier) redirectRule(pattern, subst string, conds []rewriteCond, flags ruleFlags) (string, string) {
	subst = unescapeRewrite(subst)
	if catchAll(pattern) {
		if status, feature, ok := c.wholeSiteRedirect(pattern, subst, conds); ok {
			// The node sends the whole address on with 301.
			// A preferred name runs before every path rule on the node.
			partial := pattern == "." || strings.Contains(pattern, ".+") || c.site.Inherited || c.site.Dir != ""
			if partial || flags.redirect != 301 || !flags.last || flags.discardQuery ||
				c.passThrough || c.indexException || c.fixedRedirect {
				c.rule = nil
				if status == HtaccessCovered {
					return HtaccessUnsupported, "rewrite"
				}
				return HtaccessManual, feature
			}
			return status, feature
		}
	}
	for _, cond := range conds {
		if cond.test != "%{HTTP_HOST}" || !c.namesThisSite(cond.pattern) {
			return HtaccessUnsupported, "rewrite"
		}
	}
	literal, ok := literalPattern(pattern)
	if !ok {
		if _, wild := wildcardPattern(pattern); wild && strings.HasSuffix(subst, "$1") {
			return HtaccessManual, "redirect"
		}
		if strings.Contains(pattern, ".") && !strings.ContainsAny(pattern, "[](){}*+?|") {
			return HtaccessManual, "redirect"
		}
		return HtaccessUnsupported, "rewrite"
	}
	if strings.HasPrefix(literal, "/") {
		return HtaccessUnsupported, "rewrite"
	}
	if c.passThrough || (c.indexException && literal == "index.php") {
		return HtaccessManual, "redirect"
	}
	// An exact nginx location returns a constant URL. It cannot depend on
	// the incoming host, scheme, query string or further rewrite processing.
	if len(conds) > 0 || !flags.last || flags.nocase || flags.noEscape || flags.appendQuery || (!flags.discardQuery && !strings.Contains(subst, "?")) {
		return HtaccessManual, "redirect"
	}
	from := c.resolveSource(literal)
	status, feature := redirectStatus(c.site.Domain, flags.redirect, from, subst)
	if status == HtaccessEquivalent {
		c.rule = &HtaccessRule{Kind: HtaccessRuleRedirect, Path: from, Value: subst, Status: flags.redirect}
	}
	return status, feature
}

// wildcardPattern reads ^folder/?(.*)$ or ^folder/(.*)$, as cPanel's
// Redirects page writes a wildcard redirect, and returns the folder.
func wildcardPattern(p string) (string, bool) {
	for _, tail := range []string{`/?(.*)$`, `\/?(.*)$`, `/(.*)$`, `\/(.*)$`} {
		if head, ok := strings.CutSuffix(p, tail); ok {
			if folder, ok := literalPattern(head + "$"); ok {
				return folder, true
			}
		}
	}
	return "", false
}

// resolveSource is the address a per-directory pattern matched.
func (c *htaccessClassifier) resolveSource(literal string) string {
	if c.site.Dir == "" {
		return "/" + literal
	}
	return "/" + c.site.Dir + "/" + literal
}

// redirectStatus says whether a fixed-path redirect is an exact equivalent
// of a redirect row: a path and target without captures, and a status the
// panel offers.
func redirectStatus(domain string, code int, from, to string) (string, string) {
	switch code {
	case 301, 302, 307, 308:
	default:
		return HtaccessManual, "redirect"
	}
	if !fixedRedirectPath.MatchString(from) || path.Clean(from) != from ||
		models.IsRuleRedirect(from, to) || models.CheckRuleRedirect(from, to, false) != "" {
		return HtaccessManual, "redirect"
	}
	u, err := url.Parse(to)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery ||
		strings.ContainsAny(to, ";#'%@") || privateHeader.MatchString(to) {
		return HtaccessManual, "redirect"
	}
	// A fixed target discards the original query, so changing only the
	// query cannot get the request out of the same exact location.
	if domainKey(u.Hostname()) == domainKey(domain) && !strings.HasSuffix(u.Path, "/") && path.Clean(u.Path) == from {
		return HtaccessManual, "redirect"
	}
	return HtaccessEquivalent, "redirect"
}

var fixedRedirectPath = regexp.MustCompile(`^/[a-zA-Z0-9._/-]*$`)

// wholeSiteRedirect recognises a rule that sends every address to the same
// path on another scheme or host: HTTP to HTTPS, or www to the bare domain
// and back.
func (c *htaccessClassifier) wholeSiteRedirect(pattern, subst string, conds []rewriteCond) (string, string, bool) {
	scheme, rest, ok := strings.Cut(subst, "://")
	if !ok || (scheme != "http" && scheme != "https") {
		return "", "", false
	}
	host, uri, slash := strings.Cut(rest, "/")
	if slash {
		if uri != "$1" || !strings.Contains(pattern, "(") {
			return "", "", false
		}
	} else {
		var ok bool
		host, ok = strings.CutSuffix(host, "%{REQUEST_URI}")
		if !ok {
			return "", "", false
		}
	}
	https, www, apex, other := false, false, false, false
	for _, cond := range conds {
		switch {
		case httpsOff(cond):
			https = true
		case cond.test == "%{HTTP_HOST}":
			switch {
			case cond.pattern == `^www\.` || cond.pattern == `^www\.(.*)$` || cond.pattern == `^www\.(.+)$` || c.wwwName(cond.pattern):
				www = true
			case cond.pattern == `!^www\.` || c.apexName(cond.pattern):
				apex = true
			default:
				other = true
			}
		default:
			other = true
		}
	}
	if other {
		return "", "", false
	}
	sameHost := false
	for _, v := range hostVariables {
		sameHost = sameHost || host == v
	}
	apexHost := strings.EqualFold(host, c.site.Domain)
	wwwHost := strings.EqualFold(host, "www."+c.site.Domain)
	// The node redirects to HTTPS on the preferred name.
	exact := scheme == "https" && !https && len(conds) == 1 && !conds[0].or
	switch {
	case scheme == "https" && https && len(conds) == 1 && !conds[0].or && sameHost:
		// HTTP to HTTPS on the same name.
		return HtaccessCovered, "https", true
	case www && !apex && (host == "%1" || apexHost):
		captured := conds[0].pattern == `^www\.(.*)$` || conds[0].pattern == `^www\.(.+)$`
		if exact && (apexHost || captured) {
			c.rule = &HtaccessRule{Kind: HtaccessRuleCanonicalName, Value: models.CanonicalApex}
			return HtaccessEquivalent, "canonical_name", true
		}
		return HtaccessManual, "canonical_name", true
	case apex && !www && (host == "www.%{HTTP_HOST}" || wwwHost):
		if exact {
			c.rule = &HtaccessRule{Kind: HtaccessRuleCanonicalName, Value: models.CanonicalWWW}
			return HtaccessEquivalent, "canonical_name", true
		}
		return HtaccessManual, "canonical_name", true
	}
	return "", "", false
}

func httpsOff(cond rewriteCond) bool {
	p := strings.ToLower(cond.pattern)
	switch cond.test {
	case "%{HTTPS}":
		return p == "off" || p == "!on" || p == "!=on" || p == "^off$" || p == "!^on$"
	case "%{SERVER_PORT}":
		return p == "80" || p == "^80$" || p == "!443" || p == "!^443$" || p == "!=443"
	case "%{HTTP:X-Forwarded-Proto}", "%{ENV:HTTPS}":
		return p == "!https" || p == "!=https" || p == "^http$" || p == "!on" || p == "off"
	}
	return false
}

// namesThisSite reports a host condition that matches this domain or its
// www name, as cPanel's Redirects page writes them.
func (c *htaccessClassifier) namesThisSite(pattern string) bool {
	return c.apexName(pattern) || c.wwwName(pattern)
}

func (c *htaccessClassifier) apexName(pattern string) bool {
	literal, ok := literalPattern(pattern)
	return ok && strings.EqualFold(literal, c.site.Domain)
}

func (c *htaccessClassifier) wwwName(pattern string) bool {
	literal, ok := literalPattern(pattern)
	return ok && strings.EqualFold(literal, "www."+c.site.Domain)
}

// literalPattern reads ^text$ where text has no regular expression syntax
// except escaped punctuation.
func literalPattern(p string) (string, bool) {
	inner, ok := strings.CutPrefix(p, "^")
	if !ok {
		return "", false
	}
	inner, ok = strings.CutSuffix(inner, "$")
	if !ok || strings.HasSuffix(inner, `\`) {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		ch := inner[i]
		switch {
		case ch == '\\':
			i++
			if isAlnumASCII(inner[i]) {
				// \d, \w and the like are classes, not characters.
				return "", false
			}
			b.WriteByte(inner[i])
		case strings.IndexByte(".[](){}*+?|^$", ch) >= 0:
			return "", false
		default:
			b.WriteByte(ch)
		}
	}
	return b.String(), b.Len() > 0
}

func isAlnumASCII(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// unescapeRewrite removes the backslashes mod_rewrite reads as escapes in a
// substitution, as in cPanel's "https\:\/\/example\.com".
func unescapeRewrite(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// Redirect appends the unmatched suffix. RedirectMatch can retain the
// incoming query. Neither is the fixed URL returned by an exact location.
func aliasRedirect(directive string, args []string) (string, string) {
	if (directive == "redirect" || directive == "redirectmatch") && len(args) == 3 {
		status := strings.ToLower(args[0])
		code, err := strconv.Atoi(status)
		if status != "permanent" && status != "temp" && status != "seeother" && (err != nil || code < 300 || code >= 400) {
			return HtaccessUnsupported, "redirect"
		}
		args = args[1:]
	}
	if len(args) != 2 || (directive != "redirectmatch" && !strings.HasPrefix(args[0], "/")) {
		return HtaccessUnsupported, "redirect"
	}
	return HtaccessManual, "redirect"
}

// htaccessSummary is the plan warning for a domain with unsupported rules.
func htaccessSummary(domain string, unsupported int) string {
	if unsupported == 1 {
		return fmt.Sprintf("%s: 1 .htaccess rule has no PH Panel equivalent; see the .htaccess report", domain)
	}
	return fmt.Sprintf("%s: %d .htaccess rules have no PH Panel equivalent; see the .htaccess report", domain, unsupported)
}
