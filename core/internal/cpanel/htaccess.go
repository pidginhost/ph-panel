package cpanel

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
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
	if len(c.htaccess) >= htaccessMaxFiles || hdr.PAXRecords[htaccessOmittedPAXKey] == htaccessOmittedTooMany {
		c.htaccessSkipped++
		return
	}
	if hdr.PAXRecords[htaccessOmittedPAXKey] != "" || hdr.Size > htaccessMaxBodyBytes {
		c.htaccess = append(c.htaccess, htaccessFile{dir: dir})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r, htaccessMaxBodyBytes))
	if err != nil {
		c.warn("read " + rel + ": " + err.Error())
		return
	}
	if body == nil {
		body = []byte{}
	}
	c.htaccess = append(c.htaccess, htaccessFile{dir: dir, body: body})
}

// reportHtaccess classifies every .htaccess file for each site it applies
// to: the site whose document root holds it most closely, and the sites
// whose roots lie below it, which inherit it.
func (c *collector) reportHtaccess(p *MigrationPlan) {
	unsupported := map[string]int{}
	cut := false
	for _, d := range p.Domains {
		root, ok := cleanTransferRelPath(d.DocumentRoot)
		if d.DocumentRoot == "" || !ok {
			continue
		}
		for _, f := range c.htaccess {
			site, applies := c.htaccessSiteFor(p, d.Name, root, f.dir)
			if !applies {
				continue
			}
			file := path.Join(f.dir, ".htaccess")
			var findings []HtaccessFinding
			if f.body == nil {
				findings = []HtaccessFinding{{Status: HtaccessUnsupported, Feature: "not_checked"}}
			} else {
				findings = classifyHtaccess(site, f.body)
			}
			for _, finding := range findings {
				if len(p.Htaccess) == htaccessMaxFindings {
					cut = true
					break
				}
				finding.Domain, finding.File = d.Name, file
				p.Htaccess = append(p.Htaccess, finding)
				if finding.Status == HtaccessUnsupported {
					unsupported[d.Name]++
				}
			}
		}
	}
	for _, d := range p.Domains {
		if n := unsupported[d.Name]; n > 0 {
			p.Warnings = append(p.Warnings, htaccessSummary(d.Name, n))
		}
	}
	if cut {
		p.Warnings = append(p.Warnings, fmt.Sprintf("the .htaccess report stops after %d rules", htaccessMaxFindings))
	}
	if c.htaccessSkipped > 0 {
		p.Warnings = append(p.Warnings, fmt.Sprintf("%d more .htaccess files were not checked", c.htaccessSkipped))
	}
}

// htaccessSiteFor places a file in folder dir relative to the site with
// document root root. A file inside the root belongs to the site unless
// another site's root holds it more closely.
func (c *collector) htaccessSiteFor(p *MigrationPlan, domain, root, dir string) (htaccessSite, bool) {
	if under(root, dir) && root != dir {
		return htaccessSite{Domain: domain, Inherited: true}, true
	}
	if !under(dir, root) {
		return htaccessSite{}, false
	}
	for _, other := range p.Domains {
		otherRoot, ok := cleanTransferRelPath(other.DocumentRoot)
		if ok && len(otherRoot) > len(root) && under(dir, otherRoot) {
			return htaccessSite{}, false
		}
	}
	return htaccessSite{Domain: domain, Dir: strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")}, true
}

// under reports whether folder a is folder b or lies below it; "" is the
// home.
func under(a, b string) bool {
	return b == "" || a == b || strings.HasPrefix(a, b+"/")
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
	name string
	args []string
	line int
}

type htaccessClassifier struct {
	site     htaccessSite
	findings []HtaccessFinding
	stack    []htaccessSection
	// skipUntil is the name of a caching plugin's marker block being skipped.
	skipUntil string
	// skipped tracks a section whose contents are reported as one finding.
	skipped int
	conds   []rewriteCond
	base    string
	// passThrough: an earlier rule serves existing files as they are, so a
	// later rule without file conditions is a front controller.
	passThrough bool
	auth        bool
	denyAll     bool
	ipFindings  []int
}

// classifyHtaccess reports the rules of one .htaccess file as they apply to
// site. It only reads the text; nothing in it is executed.
func classifyHtaccess(site htaccessSite, body []byte) []HtaccessFinding {
	c := &htaccessClassifier{site: site}
	if bytes.IndexByte(body, 0) >= 0 || !utf8.Valid(body) {
		c.add(0, "", "", HtaccessUnsupported, "not_checked")
		return c.findings
	}
	lines, truncated := htaccessLines(body)
	for _, l := range lines {
		c.line(l)
	}
	for _, s := range c.stack {
		c.add(s.line, "<"+s.name+">", "", HtaccessUnsupported, "syntax")
	}
	if c.denyAll {
		// A site that is closed to everyone is not opened by IP rules.
		for _, i := range c.ipFindings {
			c.findings[i].Status = HtaccessManual
		}
	}
	if truncated {
		c.add(htaccessMaxLines, "", "", HtaccessUnsupported, "not_checked")
	}
	if c.site.Inherited {
		for i := range c.findings {
			if c.findings[i].Status == HtaccessEquivalent {
				c.findings[i].Status = HtaccessManual
			}
		}
	}
	if len(c.findings) > htaccessMaxFindingsPerFile {
		c.findings = append(c.findings[:htaccessMaxFindingsPerFile:htaccessMaxFindingsPerFile],
			HtaccessFinding{Status: HtaccessUnsupported, Feature: "not_checked"})
	}
	return c.findings
}

// htaccessLines splits the file into directives: comments stay, a line
// ending in a backslash continues on the next, and each keeps the number of
// its first line.
func htaccessLines(body []byte) ([]htaccessLine, bool) {
	body = bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))
	raw := strings.Split(string(body), "\n")
	var out []htaccessLine
	var cur strings.Builder
	start := 0
	for i, l := range raw {
		if i >= htaccessMaxLines {
			return out, true
		}
		l = strings.TrimRight(l, "\r")
		if cur.Len() == 0 {
			start = i + 1
		}
		if strings.HasSuffix(l, "\\") {
			cur.WriteString(strings.TrimSuffix(l, "\\"))
			continue
		}
		cur.WriteString(l)
		out = append(out, htaccessLine{n: start, text: strings.TrimSpace(cur.String())})
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, htaccessLine{n: start, text: strings.TrimSpace(cur.String())})
	}
	return out, false
}

func (c *htaccessClassifier) add(line int, directive, text, status, feature string) int {
	c.findings = append(c.findings, HtaccessFinding{
		Line:      line,
		Directive: clipText(directive, 64),
		Text:      clipText(text, htaccessMaxText),
		Status:    status,
		Feature:   feature,
	})
	return len(c.findings) - 1
}

// clipText keeps at most max bytes of s, never inside a character, with
// control characters replaced: the text is shown to the operator.
func clipText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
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
		return
	}
	c.directive(l)
}

func (c *htaccessClassifier) comment(l htaccessLine) {
	text := strings.TrimSpace(strings.TrimPrefix(l.text, "#"))
	if c.skipUntil != "" {
		if name, ok := strings.CutPrefix(text, "END "); ok && strings.HasPrefix(c.skipUntil, strings.TrimSpace(name)) {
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
		if strings.HasPrefix(name, p) {
			c.skipUntil = name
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
	if len(args) == 0 {
		c.add(l.n, "", l.text, HtaccessUnsupported, "syntax")
		return
	}
	s := htaccessSection{name: args[0], args: args[1:], line: l.n}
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
	if len(c.stack) == 0 || !strings.EqualFold(c.stack[len(c.stack)-1].name, strings.TrimSpace(name)) {
		c.add(l.n, l.text, l.text, HtaccessUnsupported, "syntax")
		return
	}
	s := c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
	if c.skipped == 0 {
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
	pattern := ""
	if len(s.args) > 0 {
		pattern = s.args[len(s.args)-1]
	}
	if strings.HasPrefix(pattern, `^\.`) || strings.HasPrefix(pattern, ".ht") || strings.HasPrefix(pattern, `\.ht`) {
		c.add(s.line, "<"+s.name+">", text, HtaccessCovered, "dotfiles")
		return
	}
	c.add(s.line, "<"+s.name+">", text, HtaccessUnsupported, "deny_path")
}

// Directives that only take part in another directive's meaning.
var quietDirectives = map[string]bool{
	"rewriteengine": true, "rewriteoptions": true, "order": true, "expiresactive": true,
	"authname": true, "authuserfile": true, "authgroupfile": true, "authbasicprovider": true,
	"serversignature": true, "fileetag": true,
}

var phpHandler = regexp.MustCompile(`(?i)^application/x-httpd-(?:ea-|alt-)?php\d+`)

func (c *htaccessClassifier) directive(l htaccessLine) {
	args := splitArgs(l.text)
	if len(args) == 0 {
		return
	}
	name := args[0]
	lower := strings.ToLower(name)
	add := func(status, feature string) int { return c.add(l.n, name, l.text, status, feature) }
	switch lower {
	case "rewritebase":
		if len(args) > 1 {
			c.base = args[1]
		}
	case "rewritecond":
		if cond, ok := parseRewriteCond(args); ok {
			c.conds = append(c.conds, cond)
		} else {
			c.conds = append(c.conds, rewriteCond{invalid: true})
		}
	case "rewriterule":
		conds := c.conds
		c.conds = nil
		status, feature := c.rewriteRule(args, conds)
		if status != "" {
			add(status, feature)
		}
	case "redirect", "redirectpermanent", "redirecttemp":
		add(c.redirect(lower, args[1:]))
	case "redirectmatch":
		add(c.redirectMatch(args[1:]))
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
		c.require(l, args[1:])
	case "allow", "deny":
		c.allowDeny(l, lower, args[1:])
	case "php_value", "php_flag", "php_admin_value", "php_admin_flag":
		add(HtaccessManual, "user_ini")
	case "addhandler", "sethandler", "addtype", "forcetype", "action", "removehandler", "addencoding":
		if len(args) > 1 && phpHandler.MatchString(args[1]) {
			add(HtaccessManual, "php_version")
		} else {
			add(HtaccessUnsupported, "handler")
		}
	case "header", "requestheader":
		add(HtaccessUnsupported, "headers")
	case "expiresbytype", "expiresdefault":
		add(HtaccessUnsupported, "asset_cache")
	case "adddefaultcharset", "addcharset", "charsetdefault":
		add(HtaccessUnsupported, "charset")
	case "addoutputfilterbytype", "addoutputfilter", "setoutputfilter", "browsermatch", "deflatecompressionlevel":
		add(HtaccessUnsupported, "compression")
	case "setenvif", "setenvifnocase":
		if len(args) > 1 && strings.EqualFold(args[1], "Authorization") {
			add(HtaccessCovered, "request_headers")
		} else {
			add(HtaccessUnsupported, "environment")
		}
	case "cgipassauth":
		add(HtaccessCovered, "request_headers")
	case "setenv", "passenv", "unsetenv":
		add(HtaccessUnsupported, "environment")
	case "satisfy":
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
	case words == "valid-user" || strings.HasPrefix(words, "user ") || strings.HasPrefix(words, "group "):
		if !c.auth {
			c.add(l.n, "Require", l.text, HtaccessUnsupported, "protected_directory")
		}
	case words == "all denied":
		c.denyAll = true
		c.add(l.n, "Require", l.text, HtaccessUnsupported, "deny_path")
	case strings.HasPrefix(words, "not ip "):
		c.ipRule(l, "Require", args[2:], true)
	case strings.HasPrefix(words, "ip "):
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
			c.denyAll = true
			c.add(l.n, name, l.text, HtaccessUnsupported, "deny_path")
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
		status = HtaccessManual
	}
	for _, h := range hosts {
		if _, ok := htaccessCIDR(h); !ok {
			status = HtaccessManual
		}
	}
	i := c.add(l.n, name, l.text, status, "ip_rules")
	if deny {
		c.ipFindings = append(c.ipFindings, i)
	}
}

// htaccessCIDR reads an address or network written in full. Apache also
// takes partial addresses and host names, which have no exact equivalent.
func htaccessCIDR(s string) (netip.Prefix, bool) {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked(), true
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	return netip.Prefix{}, false
}

func htaccessOptions(args []string) (string, string) {
	status, feature := HtaccessCovered, "directory_listing"
	for _, a := range args {
		switch strings.ToLower(strings.TrimLeft(a, "+-")) {
		case "indexes":
			if !strings.HasPrefix(a, "-") {
				// Listing is off unless the domain page turns it on.
				return HtaccessManual, "directory_listing"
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
	for _, a := range args {
		if a != "index.php" && a != "index.html" {
			return HtaccessUnsupported, "directory_index"
		}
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
	s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

type ruleFlags struct {
	redirect int // 0: not a redirect
	env      []string
	other    bool
}

func parseRuleFlags(s string) ruleFlags {
	var f ruleFlags
	for _, flag := range rewriteFlags(s) {
		key, value, _ := strings.Cut(flag, "=")
		switch strings.ToLower(key) {
		case "l", "last", "end", "nc", "nocase", "qsa", "qsappend", "ne", "noescape":
		case "r", "redirect":
			f.redirect = 302
			if value != "" {
				n, err := strconv.Atoi(value)
				switch {
				case strings.EqualFold(value, "permanent"):
					f.redirect = 301
				case strings.EqualFold(value, "temp"):
				case err == nil:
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
	if flags.other {
		return HtaccessUnsupported, "rewrite"
	}

	if subst == "-" {
		return c.passRule(pattern, conds, flags)
	}
	if flags.redirect != 0 {
		return c.redirectRule(pattern, subst, conds, flags.redirect)
	}
	if len(flags.env) > 0 {
		return HtaccessUnsupported, "environment"
	}
	if script, ok := c.frontController(pattern, subst, conds); ok {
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
			header = strings.TrimSuffix(header, "}")
			if !ok || !strings.EqualFold(name, "HTTP_"+strings.ReplaceAll(header, "-", "_")) {
				return HtaccessUnsupported, "environment"
			}
		}
		return HtaccessCovered, "request_headers"
	}
	if len(conds) == 0 && pattern == `^index\.php$` {
		return "", ""
	}
	if catchAll(pattern) && len(conds) > 0 {
		existing := true
		for _, cond := range conds {
			if !fileTest(cond.test) || (cond.pattern != "-f" && cond.pattern != "-d" && cond.pattern != "-l") {
				existing = false
			}
		}
		if existing {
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
	for _, cond := range conds {
		if !fileTest(cond.test) || cond.or {
			return "", false
		}
		switch cond.pattern {
		case "!-f":
			missingFile = true
		case "!-d", "!-l":
		default:
			return "", false
		}
	}
	if !missingFile {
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
	if script == "/index.php" {
		return HtaccessCovered, "front_controller"
	}
	return HtaccessUnsupported, "front_controller"
}

var hostVariables = []string{"%{HTTP_HOST}", "%{SERVER_NAME}"}

// redirectRule classifies a RewriteRule with the R flag.
func (c *htaccessClassifier) redirectRule(pattern, subst string, conds []rewriteCond, code int) (string, string) {
	subst = unescapeRewrite(subst)
	if catchAll(pattern) {
		if status, feature, ok := c.wholeSiteRedirect(pattern, subst, conds); ok {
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
			// A folder and what it holds: a /* redirect, close but not exact.
			return HtaccessManual, "redirect"
		}
		return HtaccessUnsupported, "rewrite"
	}
	if strings.HasPrefix(literal, "/") {
		// Apache matches a directory's rules without the leading slash, so
		// this rule never applied.
		return HtaccessUnsupported, "rewrite"
	}
	return c.redirectStatus(code, c.resolveSource(literal), c.resolve(subst))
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
func (c *htaccessClassifier) redirectStatus(code int, from, to string) (string, string) {
	switch code {
	case 301, 302, 307, 308:
	default:
		return HtaccessManual, "redirect"
	}
	if strings.ContainsAny(from, "?#;${}\\ \t") || strings.HasPrefix(from, "/.well-known/acme-challenge/") {
		return HtaccessManual, "redirect"
	}
	if _, ok := c.redirectTarget(to); !ok {
		return HtaccessManual, "redirect"
	}
	return HtaccessEquivalent, "redirect"
}

// redirectTarget makes a redirect target absolute on this site, as the
// panel's redirect rows require.
func (c *htaccessClassifier) redirectTarget(to string) (string, bool) {
	if strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//") {
		to = "https://" + c.site.Domain + to
	}
	if strings.ContainsAny(to, " \t\r\n$;{}\\#'\"%") {
		return "", false
	}
	u, err := url.Parse(to)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	return to, true
}

// wholeSiteRedirect recognises a rule that sends every address to the same
// path on another scheme or host: HTTP to HTTPS, or www to the bare domain
// and back.
func (c *htaccessClassifier) wholeSiteRedirect(pattern, subst string, conds []rewriteCond) (string, string, bool) {
	scheme, rest, ok := strings.Cut(subst, "://")
	if !ok || (scheme != "http" && scheme != "https") {
		return "", "", false
	}
	host, path, _ := strings.Cut(rest, "/")
	path = "/" + path
	if host == "" {
		// "https://%{HTTP_HOST}%{REQUEST_URI}" has no slash after the host.
		for _, v := range hostVariables {
			if h, ok := strings.CutSuffix(rest, "%{REQUEST_URI}"); ok && h == v {
				host, path = v, "%{REQUEST_URI}"
			}
		}
	} else if h, ok := strings.CutSuffix(host, "%{REQUEST_URI}"); ok {
		host, path = h, "%{REQUEST_URI}"
	}
	if path != "%{REQUEST_URI}" && (path != "/$1" || !strings.Contains(pattern, "(")) {
		return "", "", false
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
	switch {
	case scheme == "https" && https && !www && (sameHost || apexHost):
		// HTTP to HTTPS on the same name.
		return HtaccessCovered, "https", true
	case www && !apex && (host == "%1" || apexHost):
		return HtaccessUnsupported, "canonical_name", true
	case apex && !www && (host == "www.%{HTTP_HOST}" || wwwHost):
		return HtaccessUnsupported, "canonical_name", true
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
// but escaped characters. A plain dot counts as a dot: what else it matches
// is not an address anyone links to.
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
		case strings.IndexByte("[](){}*+?|^$", ch) >= 0:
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

// redirect classifies Redirect, RedirectPermanent and RedirectTemp, which
// take an address path from the site's root even in a directory.
func (c *htaccessClassifier) redirect(directive string, args []string) (string, string) {
	code := 302
	switch directive {
	case "redirectpermanent":
		code = 301
	case "redirect":
		if len(args) == 3 {
			switch strings.ToLower(args[0]) {
			case "permanent":
				code = 301
			case "temp":
				code = 302
			default:
				n, err := strconv.Atoi(args[0])
				if err != nil {
					return HtaccessUnsupported, "redirect"
				}
				code = n
			}
			args = args[1:]
		}
	}
	if len(args) != 2 || !strings.HasPrefix(args[0], "/") {
		return HtaccessUnsupported, "redirect"
	}
	return c.redirectStatus(code, args[0], args[1])
}

func (c *htaccessClassifier) redirectMatch(args []string) (string, string) {
	code := 302
	if len(args) == 3 {
		switch strings.ToLower(args[0]) {
		case "permanent":
			code = 301
		case "temp":
		default:
			n, err := strconv.Atoi(args[0])
			if err != nil {
				return HtaccessUnsupported, "redirect"
			}
			code = n
		}
		args = args[1:]
	}
	if len(args) != 2 {
		return HtaccessUnsupported, "redirect"
	}
	from, ok := literalPattern(args[0])
	if !ok || !strings.HasPrefix(from, "/") {
		return HtaccessManual, "redirect"
	}
	return c.redirectStatus(code, from, args[1])
}

// htaccessSummary is the plan warning for a domain with unsupported rules.
func htaccessSummary(domain string, unsupported int) string {
	if unsupported == 1 {
		return fmt.Sprintf("%s: 1 .htaccess rule has no PH Panel equivalent; see the .htaccess report", domain)
	}
	return fmt.Sprintf("%s: %d .htaccess rules have no PH Panel equivalent; see the .htaccess report", domain, unsupported)
}
