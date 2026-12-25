package cpanel

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v4"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

// maxConfigBytes caps how much of any single text-config entry we read
// into memory. cPanel control files are tiny; this just bounds a
// malformed or hostile archive.
const maxConfigBytes = 8 << 20 // 8 MiB

// Parse reads a cPanel transfer archive (gzip+tar, e.g.
// cpmove-USER.tar.gz) and returns a MigrationPlan. It tolerates a
// missing wrapper directory and unknown extra files; recognised
// control files are matched by their path tail so both cpmove and
// full-backup layouts work.
func Parse(r io.Reader) (*MigrationPlan, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("open gzip: %w", err)
	}
	defer gz.Close() //nolint:errcheck

	return parseTar(gz)
}

func parseTar(r io.Reader) (*MigrationPlan, error) {
	tr := tar.NewReader(r)
	nodeDumps := map[DatabaseEntry]int{}
	c := &collector{
		userMeta:   map[string]string{},
		docroots:   map[string]string{},
		databases:  map[DatabaseEntry]struct{}{},
		dbUsers:    map[string]struct{}{},
		dbGrants:   map[string]map[string]struct{}{},
		dnsZones:   map[string]struct{}{},
		quotaRaw:   map[string]map[string]int64{},
		forwarders: map[string]struct{}{},
		plan:       newPlan(),
	}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar: %w", err)
		}
		if db, ok := nodeArchiveDatabase(hdr.Name); ok {
			nodeDumps[db]++
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name, ok := cleanArchivePath(hdr.Name)
		if !ok {
			continue
		}
		if db, ok := archiveDatabase(name); ok {
			if rawDB, matched := nodeArchiveDatabase(hdr.Name); !matched || rawDB != db {
				return nil, fmt.Errorf("database %q has an archive path the node cannot match", db.Name)
			}
		}
		// Match the agent's slash-separated path before the generic suffix
		// matcher can mistake a site's .htaccess for account metadata.
		if path.Base(name) == ".htaccess" || path.Base(hdr.Name) == ".htaccess" {
			if rel, ok := htaccessArchivePath(path.Clean(hdr.Name)); ok {
				c.readHtaccess(rel, hdr, tr)
			}
			continue
		}
		c.handle(name, hdr.Size, tr)
	}

	for db := range c.databases {
		if nodeDumps[db] != 1 {
			return nil, fmt.Errorf("database %q must match exactly one archive member on the node", db.Name)
		}
	}
	return c.assemble(), nil
}

type collector struct {
	username   string
	userMeta   map[string]string
	main       mainUserData
	docroots   map[string]string // domain -> absolute documentroot
	databases  map[DatabaseEntry]struct{}
	dbUsers    map[string]struct{}
	dbGrants   map[string]map[string]struct{} // user -> set of granted db names
	dnsZones   map[string]struct{}
	dnsRecords []DNSRecordEntry
	mailLocals map[string][]string         // domain -> localparts (ordered as seen)
	quotaRaw   map[string]map[string]int64 // domain -> localpart -> bytes
	forwarders map[string]struct{}         // "src|dst" dedupe
	fwdOrder   []ForwarderEntry
	htaccess   []htaccessFile
	// htaccessSkipped counts .htaccess files past the report's limit.
	htaccessSkipped int
	plan            *MigrationPlan
}

// mainUserData mirrors the parts of cPanel's userdata/main we consume.
type mainUserData struct {
	MainDomain    string            `yaml:"main_domain"`
	AddonDomains  map[string]string `yaml:"addon_domains"`
	ParkedDomains []string          `yaml:"parked_domains"`
	SubDomains    []string          `yaml:"sub_domains"`
}

func (c *collector) handle(name string, size int64, r io.Reader) {
	segs := strings.Split(name, "/")
	n := len(segs)
	base := segs[n-1]
	database, isDBDump := archiveDatabase(name)

	if account, entry, ok := userdataEntry(segs); ok {
		if c.username == "" && account != "" {
			c.username = account
		}
		switch {
		case entry == "main":
			c.readMain(size, r)
		case strings.Contains(entry, "."):
			c.readDomainUserData(entry, size, r)
		}
		return
	}

	switch {
	case n >= 2 && segs[n-2] == "cp":
		c.readUserFile(segs[n-1], size, r)
	case base == "mysql.sql":
		c.readGrants(size, r)
	case isDBDump:
		c.databases[database] = struct{}{}
	case n >= 4 && segs[n-4] == "homedir" && segs[n-3] == "etc":
		c.readMailFile(segs[n-2], base, size, r)
	case n >= 2 && segs[n-2] == "dnszones" && strings.HasSuffix(base, ".db"):
		zone := strings.TrimSuffix(base, ".db")
		if zone != "" {
			c.dnsZones[zone] = struct{}{}
			c.readZone(zone, size, r)
		}
	}
}

func userdataEntry(segs []string) (string, string, bool) {
	for i := 0; i < len(segs)-1; i++ {
		if segs[i] != "userdata" {
			continue
		}
		rest := segs[i+1:]
		switch len(rest) {
		case 1:
			return "", rest[0], true
		case 2:
			return rest[0], rest[1], true
		}
	}
	return "", "", false
}

func limited(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(io.LimitReader(r, maxConfigBytes))
	s.Buffer(make([]byte, 0, 64*1024), 1<<20)
	return s
}

func (c *collector) readUserFile(fileUser string, size int64, r io.Reader) {
	c.scanLines("cp/"+fileUser, size, r, func(line string) {
		k, v, ok := splitKV(line, "=")
		if !ok {
			return
		}
		c.userMeta[strings.ToUpper(k)] = v
	})
	if c.username == "" {
		c.username = fileUser
	}
}

func (c *collector) readMain(size int64, r io.Reader) {
	c.warnIfLimited("userdata/main", size)
	data, err := io.ReadAll(io.LimitReader(r, maxConfigBytes))
	if err != nil {
		c.warn("read userdata/main: " + err.Error())
		return
	}
	if err := yaml.Unmarshal(data, &c.main); err != nil {
		c.warn("parse userdata/main: " + err.Error())
	}
}

func (c *collector) readDomainUserData(domain string, size int64, r io.Reader) {
	c.warnIfLimited("userdata/"+domain, size)
	data, err := io.ReadAll(io.LimitReader(r, maxConfigBytes))
	if err != nil {
		c.warn("read userdata/" + domain + ": " + err.Error())
		return
	}
	var ud struct {
		DocumentRoot string `yaml:"documentroot"`
	}
	if err := yaml.Unmarshal(data, &ud); err != nil {
		c.warn("parse userdata/" + domain + ": " + err.Error())
		return
	}
	if ud.DocumentRoot != "" {
		c.docroots[strings.ToLower(domain)] = ud.DocumentRoot
	}
}

func (c *collector) readGrants(size int64, r io.Reader) {
	c.scanLines("mysql.sql", size, r, func(line string) {
		user, ok := grantUser(line)
		if !ok {
			return
		}
		c.dbUsers[user] = struct{}{}
		db, databaseLevel, ok := grantTarget(line)
		if !ok {
			return
		}
		if !databaseLevel {
			c.warn(fmt.Sprintf("database user %q grant on %q skipped: unsupported grant target", user, db))
			return
		}
		if !grantAllPrivileges(line) {
			c.warn(fmt.Sprintf("database user %q grant on %q skipped: unsupported privilege set", user, db))
			return
		}
		if c.dbGrants[user] == nil {
			c.dbGrants[user] = map[string]struct{}{}
		}
		c.dbGrants[user][db] = struct{}{}
	})
}

func (c *collector) readMailFile(domain, base string, size int64, r io.Reader) {
	label := "homedir/etc/" + domain + "/" + base
	switch base {
	case "passwd":
		c.scanLines(label, size, r, func(line string) {
			local := strings.TrimSpace(strings.SplitN(line, ":", 2)[0])
			if local == "" || strings.HasPrefix(local, "#") {
				return
			}
			if c.mailLocals == nil {
				c.mailLocals = map[string][]string{}
			}
			c.mailLocals[domain] = append(c.mailLocals[domain], local)
		})
	case "quota":
		c.scanLines(label, size, r, func(line string) {
			local, raw, ok := splitKV(line, ":")
			if !ok {
				return
			}
			bytes, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
			if err != nil {
				return
			}
			if c.quotaRaw[domain] == nil {
				c.quotaRaw[domain] = map[string]int64{}
			}
			c.quotaRaw[domain][strings.TrimSpace(local)] = bytes
		})
	case "aliases":
		c.scanLines(label, size, r, func(line string) {
			src, dst, ok := splitKV(line, ":")
			if !ok {
				return
			}
			src, dst = strings.TrimSpace(src), strings.TrimSpace(dst)
			if src == "" || dst == "" {
				return
			}
			source := src + "@" + domain
			if src == "*" {
				source = "@" + domain
			}
			key := source + "|" + dst
			if _, seen := c.forwarders[key]; seen {
				return
			}
			c.forwarders[key] = struct{}{}
			c.fwdOrder = append(c.fwdOrder, ForwarderEntry{Source: source, Destination: dst})
		})
	}
}

func (c *collector) scanLines(label string, size int64, r io.Reader, fn func(string)) {
	c.warnIfLimited(label, size)
	s := limited(r)
	for s.Scan() {
		fn(s.Text())
	}
	if err := s.Err(); err != nil {
		c.warn("read " + label + ": " + err.Error())
	}
}

func (c *collector) warn(msg string) {
	c.plan.Warnings = append(c.plan.Warnings, msg)
}

func (c *collector) warnIfLimited(label string, size int64) {
	if size > maxConfigBytes {
		c.warn(fmt.Sprintf("read %s: truncated at %d bytes", label, maxConfigBytes))
	}
}

func (c *collector) assemble() *MigrationPlan {
	p := c.plan
	p.Username = c.username
	if u := c.userMeta["USER"]; u != "" {
		p.Username = u
	}
	p.MainDomain = strings.ToLower(strings.TrimSpace(firstNonEmpty(c.main.MainDomain, c.userMeta["DNS"], c.userMeta["DOMAIN"])))
	p.Plan = c.userMeta["PLAN"]
	p.ContactEmail = c.userMeta["CONTACTEMAIL"]

	homePrefix := ""
	if p.Username != "" {
		homePrefix = "/home/" + p.Username + "/"
	}
	relRoot := func(domain string) string {
		root := c.docroots[domain]
		if root == "" {
			return ""
		}
		if homePrefix != "" && strings.HasPrefix(root, homePrefix) {
			return strings.TrimPrefix(root, homePrefix)
		}
		return c.relativeDocumentRoot(root, p.Username)
	}

	addDomain := func(name, typ string) {
		name = strings.TrimSpace(strings.ToLower(name))
		if name == "" {
			return
		}
		p.Domains = append(p.Domains, DomainEntry{Name: name, Type: typ, DocumentRoot: relRoot(name)})
	}
	if p.MainDomain != "" {
		addDomain(p.MainDomain, DomainMain)
	}
	addonNames := make([]string, 0, len(c.main.AddonDomains))
	for d := range c.main.AddonDomains {
		addonNames = append(addonNames, d)
	}
	sort.Strings(addonNames)
	for _, d := range addonNames {
		addDomain(d, DomainAddon)
	}
	for _, d := range c.main.SubDomains {
		addDomain(d, DomainSubdomain)
	}
	for _, d := range c.main.ParkedDomains {
		addDomain(d, DomainParked)
	}

	for database := range c.databases {
		p.Databases = append(p.Databases, database)
	}
	sort.Slice(p.Databases, func(i, j int) bool {
		if p.Databases[i].Name != p.Databases[j].Name {
			return p.Databases[i].Name < p.Databases[j].Name
		}
		return p.Databases[i].Engine < p.Databases[j].Engine
	})
	for _, name := range sortedKeys(c.dbUsers) {
		p.DatabaseUsers = append(p.DatabaseUsers, DatabaseUserEntry{
			Username:  name,
			Databases: sortedKeys(c.dbGrants[name]),
		})
	}

	mailDomains := make([]string, 0, len(c.mailLocals))
	for d := range c.mailLocals {
		mailDomains = append(mailDomains, d)
	}
	sort.Strings(mailDomains)
	for _, domain := range mailDomains {
		for _, local := range c.mailLocals[domain] {
			quotaMB := 0
			if c.quotaRaw[domain] != nil {
				if b := c.quotaRaw[domain][local]; b > 0 {
					quotaMB = quotaBytesToMB(b)
				}
			}
			p.EmailAccounts = append(p.EmailAccounts, EmailEntry{Address: local + "@" + domain, QuotaMB: quotaMB})
		}
	}

	p.Forwarders = append(p.Forwarders, c.fwdOrder...)
	p.DNSZones = sortedKeys(c.dnsZones)
	p.DNSRecords = append(p.DNSRecords, c.dnsRecords...)

	c.reportHtaccess(p)

	if p.MainDomain == "" {
		p.Warnings = append(p.Warnings, "no main domain found (missing cp/USER and userdata/main)")
	}
	return p
}

func (c *collector) relativeDocumentRoot(root, username string) string {
	root = strings.TrimSpace(root)
	if root == "" {
		return ""
	}
	cleanRoot := path.Clean(root)
	for _, home := range []string{c.userMeta["HOMEDIR"], c.userMeta["HOME"]} {
		if rel, ok := stripHomePrefix(cleanRoot, home); ok {
			return rel
		}
	}
	if rel, ok := stripCPanelHomeMount(cleanRoot, username); ok {
		return rel
	}
	return root
}

func stripHomePrefix(root, home string) (string, bool) {
	home = strings.TrimSpace(home)
	if home == "" {
		return "", false
	}
	cleanHome := path.Clean(home)
	if root == cleanHome {
		return "", true
	}
	prefix := strings.TrimSuffix(cleanHome, "/") + "/"
	if strings.HasPrefix(root, prefix) {
		return strings.TrimPrefix(root, prefix), true
	}
	return "", false
}

func stripCPanelHomeMount(root, username string) (string, bool) {
	if username == "" || !strings.HasPrefix(root, "/") {
		return "", false
	}
	parts := strings.Split(strings.TrimPrefix(root, "/"), "/")
	if len(parts) >= 2 && isCPanelHomeMount(parts[0]) && parts[1] == username {
		return strings.Join(parts[2:], "/"), true
	}
	if len(parts) >= 3 && parts[0] == "usr" && isCPanelHomeMount(parts[1]) && parts[2] == username {
		return strings.Join(parts[3:], "/"), true
	}
	return "", false
}

func isCPanelHomeMount(segment string) bool {
	if segment == "home" {
		return true
	}
	if !strings.HasPrefix(segment, "home") {
		return false
	}
	for _, r := range segment[len("home"):] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func quotaBytesToMB(bytes int64) int {
	const bytesPerMB = 1024 * 1024
	mb := bytes / bytesPerMB
	if bytes%bytesPerMB != 0 {
		mb++
	}
	return int(mb)
}

func splitKV(line, sep string) (string, string, bool) {
	line = strings.TrimRight(line, "\r")
	if strings.HasPrefix(strings.TrimSpace(line), "#") {
		return "", "", false
	}
	i := strings.Index(line, sep)
	if i < 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+len(sep):]), true
}

// grantUser extracts the user from a `GRANT ... TO 'user'@'host'` line.
func grantUser(line string) (string, bool) {
	up := strings.ToUpper(line)
	if !strings.Contains(up, "GRANT ") || !strings.Contains(up, " TO ") {
		return "", false
	}
	to := strings.Index(up, " TO ")
	rest := line[to+4:]
	q := strings.IndexAny(rest, "'\"`")
	if q < 0 {
		return "", false
	}
	quote := rest[q]
	rest = rest[q+1:]
	end := strings.IndexByte(rest, quote)
	if end <= 0 {
		return "", false
	}
	return rest[:end], true
}

func grantAllPrivileges(line string) bool {
	up := strings.ToUpper(line)
	grant := strings.Index(up, "GRANT ")
	on := strings.Index(up, " ON ")
	if grant < 0 || on < 0 || grant+len("GRANT ") >= on {
		return false
	}
	privileges := strings.Join(strings.Fields(up[grant+len("GRANT "):on]), " ")
	return privileges == "ALL" || privileges == "ALL PRIVILEGES"
}

func grantTarget(line string) (db string, databaseLevel bool, ok bool) {
	up := strings.ToUpper(line)
	on := strings.Index(up, " ON ")
	if on < 0 {
		return "", false, false
	}
	rest := strings.TrimSpace(line[on+4:])
	if rest == "" {
		return "", false, false
	}

	objectScoped := false
	restUp := strings.ToUpper(rest)
	for _, prefix := range []string{"TABLE ", "FUNCTION ", "PROCEDURE "} {
		if strings.HasPrefix(restUp, prefix) {
			objectScoped = true
			rest = strings.TrimSpace(rest[len(prefix):])
			break
		}
	}

	var suffix string
	if q := rest[0]; q == '`' || q == '\'' || q == '"' {
		var quotedOK bool
		db, suffix, quotedOK = splitQuotedGrantIdentifier(rest, q)
		if !quotedOK {
			return "", false, false
		}
	} else {
		dot := strings.IndexByte(rest, '.')
		if dot < 0 {
			return "", false, false
		}
		db = strings.TrimSpace(rest[:dot])
		suffix = rest[dot:]
	}
	// cPanel escapes wildcard characters inside the identifier; the
	// panel stores the literal database name.
	db = strings.ReplaceAll(db, "\\_", "_")
	db = strings.ReplaceAll(db, "\\%", "%")
	if db == "" || db == "*" {
		return "", false, false
	}
	return db, isDatabaseWildcardSuffix(suffix) && !objectScoped, true
}

func splitQuotedGrantIdentifier(rest string, quote byte) (ident, suffix string, ok bool) {
	var b strings.Builder
	for i := 1; i < len(rest); i++ {
		if rest[i] == quote {
			if i+1 < len(rest) && rest[i+1] == quote {
				b.WriteByte(quote)
				i++
				continue
			}
			return b.String(), rest[i+1:], true
		}
		b.WriteByte(rest[i])
	}
	return "", "", false
}

func isDatabaseWildcardSuffix(suffix string) bool {
	suffix = strings.TrimSpace(suffix)
	if !strings.HasPrefix(suffix, ".") {
		return false
	}
	afterDot := strings.TrimSpace(suffix[1:])
	if afterDot == "" || afterDot[0] != '*' {
		return false
	}
	if len(afterDot) == 1 {
		return true
	}
	return strings.ContainsRune(" \t\r\n;", rune(afterDot[1]))
}

// knownDNSTypes are the record types the panel can store and the
// importer can recreate; other types (SOA, HINFO, ...) are ignored.
var knownDNSTypes = map[string]bool{
	"A": true, "AAAA": true, "CNAME": true, "MX": true,
	"TXT": true, "NS": true, "SRV": true, "CAA": true,
}

var dnsClasses = map[string]bool{"IN": true, "CH": true, "HS": true, "CS": true, "ANY": true, "NONE": true}

func (c *collector) readZone(zone string, size int64, r io.Reader) {
	c.warnIfLimited("dnszones/"+zone+".db", size)
	s := limited(r)
	var lines []string
	for s.Scan() {
		lines = append(lines, s.Text())
	}
	if err := s.Err(); err != nil {
		c.warn("read dnszones/" + zone + ": " + err.Error())
	}
	c.dnsRecords = append(c.dnsRecords, parseZoneFile(zone, lines)...)
}

// ParsedZoneRecord is one record of a zone file. Problem says why it cannot
// be used as it stands, and is empty for the others. Its type can still be one
// the panel does not store.
type ParsedZoneRecord struct {
	DNSRecordEntry
	Problem string
}

// parseZoneFile returns the records of a cPanel zone file the importer can
// recreate.
func parseZoneFile(zone string, lines []string) []DNSRecordEntry {
	var out []DNSRecordEntry
	for _, rec := range ParseZoneFile(zone, lines) {
		if rec.Problem != "" || !knownDNSTypes[rec.Type] {
			continue
		}
		if rec.TTL <= 0 {
			rec.TTL = 14400
		}
		out = append(out, rec.DNSRecordEntry)
	}
	return out
}

// ParseZoneFile reads a zone file in the form BIND takes. It returns every
// record, those it cannot use with a Problem, so that a caller can list them.
// Owners are relative to zone, "@" for the zone itself; one outside the zone
// stays absolute. The TTL is 0 where the file sets none.
func ParseZoneFile(zone string, lines []string) []ParsedZoneRecord {
	zoneName := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(zone), "."))
	origin := zoneName
	defaultTTL := 0
	lastOwnerFQDN := ""
	var out []ParsedZoneRecord
	for i := 0; i < len(lines); i++ {
		raw := lines[i]
		leadingSpace := len(raw) > 0 && (raw[0] == ' ' || raw[0] == '\t')
		line := stripZoneComment(raw)
		gluedComment := line != "" && len(line) < len(raw) && !strings.ContainsRune(" \t\"", rune(line[len(line)-1]))
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "$") {
			fields := zoneFields(line)
			switch {
			case strings.EqualFold(fields[0], "$TTL") && len(fields) > 1:
				if v, ok := parseTTL(fields[1]); ok {
					defaultTTL = v
				}
			case strings.EqualFold(fields[0], "$ORIGIN") && len(fields) > 1:
				origin = resolveZoneOrigin(fields[1], origin, zoneName)
			default:
				out = append(out, ParsedZoneRecord{
					DNSRecordEntry: DNSRecordEntry{Zone: zoneName, Type: strings.ToUpper(fields[0]), Content: strings.Join(fields[1:], " ")},
					Problem:        "unsupported directive",
				})
			}
			continue
		}
		// Accumulate parenthesised multi-line rdata (SOA, long TXT, etc.).
		open, hasParens := zoneParenState(false, line)
		if hasParens {
			for open && i+1 < len(lines) {
				i++
				next := stripZoneComment(lines[i])
				open, _ = zoneParenState(open, next)
				line += " " + next
			}
			line = stripZoneParens(line)
		}
		fields := zoneFields(line)
		if len(fields) == 0 {
			continue
		}
		idx := 0
		ownerFQDN := lastOwnerFQDN
		if !leadingSpace {
			ownerFQDN = ownerToFQDN(fields[0], zoneName, origin)
			idx = 1
		}
		lastOwnerFQDN = ownerFQDN

		recTTL := defaultTTL
		for idx < len(fields) {
			tok := fields[idx]
			if dnsClasses[strings.ToUpper(tok)] {
				idx++
				continue
			}
			if v, ok := parseTTL(tok); ok {
				recTTL = v
				idx++
				continue
			}
			break
		}
		rec := ParsedZoneRecord{DNSRecordEntry: DNSRecordEntry{Zone: zoneName, TTL: recTTL}}
		name, inZone := zoneRelativeName(ownerFQDN, zoneName)
		if rec.Name = name; !inZone && ownerFQDN != "" {
			rec.Name = ownerFQDN + "."
		}
		if idx < len(fields) {
			rec.Type = strings.ToUpper(fields[idx])
			fields = fields[idx+1:]
		} else {
			fields = nil
		}
		switch rec.Type {
		case "TXT":
			quoteBareStrings(fields)
		case "CNAME", "NS", "MX", "SRV":
			if origin != zoneName && len(fields) > 0 {
				fields[len(fields)-1] = absoluteTarget(fields[len(fields)-1], origin)
			}
		case "CAA":
			if gluedComment && !hasParens {
				// "ca.example;key=value" is most likely one value without its
				// quotes. Keep the semicolon, so that the validation asks for them.
				fields = append(fields, ";")
			}
		}
		rec.Content = strings.Join(fields, " ")
		switch {
		case ownerFQDN == "":
			rec.Problem = "no name on the first record"
		case !inZone:
			rec.Problem = "the name is outside the zone " + zoneName
		case rec.Content == "":
			rec.Problem = "no type or no value"
		case open:
			rec.Problem = "a parenthesis is not closed"
		case rec.Type == "MX" || rec.Type == "SRV":
			pr, rest, ok := splitPriority(fields)
			if !ok {
				rec.Problem = "no priority"
				break
			}
			rec.Priority, rec.Content = pr, rest
		}
		out = append(out, rec)
	}
	return out
}

// quoteBareStrings puts quotes around unquoted TXT strings when there is more
// than one string or an escape: without a quote in front, the panel takes the
// whole value as one plain text.
func quoteBareStrings(fields []string) {
	if len(fields) == 1 && !strings.Contains(fields[0], `\`) {
		return
	}
	for i, f := range fields {
		if !strings.HasPrefix(f, `"`) {
			fields[i] = `"` + f + `"`
		}
	}
}

// absoluteTarget resolves a host name in record data against $ORIGIN.
func absoluteTarget(target, origin string) string {
	if service.DNSNameIsAbsolute(target) {
		return target
	}
	if origin == "." {
		origin = ""
	}
	if target == "@" {
		return origin + "."
	}
	if origin == "" {
		return target + "."
	}
	return target + "." + origin + "."
}

func resolveZoneOrigin(value, currentOrigin, zone string) string {
	v := strings.TrimSpace(value)
	if v == "" {
		return currentOrigin
	}
	if v == "@" {
		return zone
	}
	if v == "." {
		return "."
	}
	if service.DNSNameIsAbsolute(v) {
		return strings.ToLower(strings.TrimSuffix(v, "."))
	}
	if currentOrigin == "" || currentOrigin == "." {
		return strings.ToLower(v)
	}
	return strings.ToLower(v + "." + currentOrigin)
}

func ownerToFQDN(o, zone, origin string) string {
	if o == "@" || o == "" {
		return firstNonEmpty(origin, zone)
	}
	if service.DNSNameIsAbsolute(o) {
		return strings.TrimSuffix(o, ".")
	}
	if strings.EqualFold(o, zone) {
		return zone
	}
	if origin == "" || origin == "." {
		return o
	}
	return o + "." + origin
}

// zoneRelativeName converts an absolute owner name to a zone-relative
// panel record name: "@" for the apex or the leading label(s) for
// in-zone FQDNs. Owners outside the zone are ignored.
func zoneRelativeName(fqdn, zone string) (string, bool) {
	// ownerToFQDN already removed the root dot. Removing another one
	// would silently accept an empty label.
	fq := fqdn
	zone = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(zone), "."))
	if fq == "" || zone == "" {
		return "", false
	}
	fqLower := strings.ToLower(fq)
	if fqLower == zone {
		return "@", true
	}
	if prefix, ok := strings.CutSuffix(fqLower, zone); ok && service.DNSNameIsAbsolute(prefix) {
		relative := fq[:len(fq)-len(zone)-1]
		// Only the entire zone name can map to the panel's apex marker.
		if relative != "" && relative != "@" {
			return relative, true
		}
	}
	return "", false
}

// splitPriority splits a leading integer priority from rdata, returning
// the priority and the remaining data (MX target, SRV weight/port/target).
func splitPriority(f []string) (int, string, bool) {
	if len(f) < 2 {
		return 0, "", false
	}
	n, err := strconv.Atoi(f[0])
	if err != nil || n < 0 {
		return 0, "", false
	}
	return n, strings.Join(f[1:], " "), true
}

// stripZoneComment removes a `;` comment, ignoring semicolons inside a
// double-quoted string (TXT rdata).
func stripZoneComment(line string) string {
	inQuote, escaped := false, false
	for i := 0; i < len(line); i++ {
		if escaped {
			escaped = false
			continue
		}
		switch line[i] {
		case '\\':
			escaped = true
		case '"':
			inQuote = !inQuote
		case ';':
			if !inQuote {
				return line[:i]
			}
		}
	}
	return line
}

func zoneFields(line string) []string {
	var fields []string
	var b strings.Builder
	inQuote, escaped, inField := false, false, false
	flush := func() {
		if !inField {
			return
		}
		fields = append(fields, b.String())
		b.Reset()
		inField = false
	}
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if !escaped && !inQuote && (ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n') {
			flush()
			continue
		}
		inField = true
		b.WriteByte(ch)
		if escaped {
			escaped = false
		} else if ch == '\\' {
			escaped = true
		} else if ch == '"' {
			inQuote = !inQuote
		}
	}
	flush()
	return fields
}

// zoneParenState reports whether a parenthesis is open after line and whether
// line has any. Parentheses do not nest in a zone file.
func zoneParenState(open bool, line string) (stillOpen, hasParens bool) {
	inQuote, escaped := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		switch ch {
		case '\\':
			escaped = true
		case '"':
			inQuote = !inQuote
		case '(', ')':
			if !inQuote {
				open = ch == '('
				hasParens = true
			}
		}
	}
	return open, hasParens
}

func stripZoneParens(line string) string {
	var b strings.Builder
	b.Grow(len(line))
	inQuote, escaped := false, false
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			b.WriteByte(ch)
			escaped = false
			continue
		}
		switch ch {
		case '\\':
			b.WriteByte(ch)
			escaped = true
		case '"':
			b.WriteByte(ch)
			inQuote = !inQuote
		case '(', ')':
			if inQuote {
				b.WriteByte(ch)
			} else {
				b.WriteByte(' ')
			}
		default:
			b.WriteByte(ch)
		}
	}
	return b.String()
}

// parseTTL parses a BIND TTL: a plain integer or a unit form like
// "1h", "2d30m". Returns false for anything else (record types,
// classes), so the caller can tell a TTL token from a type token.
func parseTTL(tok string) (int, bool) {
	t := strings.TrimSpace(tok)
	if t == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(t); err == nil {
		if n < 0 {
			return 0, false
		}
		return n, true
	}
	mult := map[byte]int{'s': 1, 'm': 60, 'h': 3600, 'd': 86400, 'w': 604800}
	total, num := 0, 0
	hasNum, hasUnit := false, false
	for i := 0; i < len(t); i++ {
		ch := t[i]
		if ch >= '0' && ch <= '9' {
			num = num*10 + int(ch-'0')
			hasNum = true
			continue
		}
		m, ok := mult[ch|0x20]
		if !ok || !hasNum {
			return 0, false
		}
		total += num * m
		num, hasNum = 0, false
		hasUnit = true
	}
	if hasNum || !hasUnit {
		return 0, false
	}
	return total, true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// archiveDatabase recognises only backup-level dumps, including the empty
// PostgreSQL entries that the node's metadata filter preserves.
func archiveDatabase(name string) (DatabaseEntry, bool) {
	segs, ok := cleanArchivePathSegments(name)
	if !ok || len(segs) < 2 || len(segs) > 3 {
		return DatabaseEntry{}, false
	}
	if len(segs) == 3 && segs[0] == "homedir" {
		return DatabaseEntry{}, false
	}
	engine := ""
	switch segs[len(segs)-2] {
	case "mysql":
		engine = "mysql"
	case "psql":
		engine = "postgresql"
	default:
		return DatabaseEntry{}, false
	}
	base := segs[len(segs)-1]
	if !strings.HasSuffix(base, ".sql") || base == ".sql" {
		return DatabaseEntry{}, false
	}
	return DatabaseEntry{Name: strings.TrimSuffix(base, ".sql"), Engine: engine}, true
}
