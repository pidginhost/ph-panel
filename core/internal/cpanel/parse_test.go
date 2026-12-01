package cpanel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
)

// buildArchive writes a gzip+tar stream containing the given
// path->content entries, mirroring a cpmove-USER.tar.gz layout.
func buildArchive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg,
		}); err != nil {
			t.Fatalf("write header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatalf("write body %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func sampleArchive(t *testing.T) []byte {
	return buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe": "USER=jdoe\nDNS=example.com\nPLAN=business\nCONTACTEMAIL=admin@example.com\nIP=203.0.113.5\n",
		"cpmove-jdoe/userdata/main": "main_domain: example.com\n" +
			"addon_domains:\n  blog.example.net: blog.example.net\n" +
			"parked_domains:\n- parked.example.org\n" +
			"sub_domains:\n- shop.example.com\n",
		"cpmove-jdoe/userdata/example.com":      "documentroot: /home/jdoe/public_html\n",
		"cpmove-jdoe/userdata/blog.example.net": "documentroot: /home/jdoe/blog\n",
		"cpmove-jdoe/userdata/shop.example.com": "documentroot: /home/jdoe/public_html/shop\n",
		"cpmove-jdoe/mysql/jdoe_wp.sql":         "-- dump\nCREATE TABLE x(id int);\n",
		"cpmove-jdoe/mysql/jdoe_store.sql":      "-- dump\n",
		"cpmove-jdoe/mysql.sql": "GRANT ALL PRIVILEGES ON `jdoe_wp`.* TO 'jdoe_wpuser'@'localhost';\n" +
			"GRANT ALL PRIVILEGES ON `jdoe_store`.* TO 'jdoe_shop'@'localhost';\n",
		"cpmove-jdoe/homedir/etc/example.com/passwd": "sales:$6$abc:99:99::/home/jdoe/mail/example.com/sales:\n" +
			"info:$6$def:99:99::/home/jdoe/mail/example.com/info:\n",
		"cpmove-jdoe/homedir/etc/example.com/quota":   "sales:1073741824\ninfo:1\n",
		"cpmove-jdoe/homedir/etc/example.com/aliases": "contact: admin@example.com\n*: :blackhole:\n",
		"cpmove-jdoe/dnszones/example.com.db":         "$TTL 14400\n@ IN SOA ns1 root 1 2 3 4 5\n",
	})
}

func TestParse_AccountAndDomains(t *testing.T) {
	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if plan.Username != "jdoe" || plan.MainDomain != "example.com" {
		t.Fatalf("account = %q / %q, want jdoe / example.com", plan.Username, plan.MainDomain)
	}
	if plan.Plan != "business" || plan.ContactEmail != "admin@example.com" {
		t.Fatalf("plan/contact = %q / %q", plan.Plan, plan.ContactEmail)
	}

	byName := map[string]DomainEntry{}
	for _, d := range plan.Domains {
		byName[d.Name] = d
	}
	for name, want := range map[string]struct{ typ, root string }{
		"example.com":        {DomainMain, "public_html"},
		"blog.example.net":   {DomainAddon, "blog"},
		"shop.example.com":   {DomainSubdomain, "public_html/shop"},
		"parked.example.org": {DomainParked, ""},
	} {
		d, ok := byName[name]
		if !ok {
			t.Fatalf("missing domain %s (got %+v)", name, plan.Domains)
		}
		if d.Type != want.typ {
			t.Errorf("%s type = %q, want %q", name, d.Type, want.typ)
		}
		if want.root != "" && d.DocumentRoot != want.root {
			t.Errorf("%s docroot = %q, want %q", name, d.DocumentRoot, want.root)
		}
	}
}

func TestParse_DatabasesAndUsers(t *testing.T) {
	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	dbs := map[string]string{}
	for _, d := range plan.Databases {
		dbs[d.Name] = d.Engine
	}
	if dbs["jdoe_wp"] != "mysql" || dbs["jdoe_store"] != "mysql" {
		t.Fatalf("databases = %+v, want jdoe_wp+jdoe_store mysql", plan.Databases)
	}
	users := map[string]bool{}
	for _, u := range plan.DatabaseUsers {
		users[u.Username] = true
	}
	if !users["jdoe_wpuser"] || !users["jdoe_shop"] {
		t.Fatalf("db users = %+v, want jdoe_wpuser + jdoe_shop", plan.DatabaseUsers)
	}
}

func TestParse_DatabaseUserGrants(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe":             "USER=jdoe\nDNS=example.com\n",
		"cpmove-jdoe/userdata/main":       "main_domain: example.com\n",
		"cpmove-jdoe/mysql/jdoe_wp.sql":   "-- dump\n",
		"cpmove-jdoe/mysql/jdoe_blog.sql": "-- dump\n",
		"cpmove-jdoe/mysql.sql": "GRANT ALL PRIVILEGES ON `jdoe\\_wp`.* TO 'jdoe_wpuser'@'localhost';\n" +
			"GRANT SELECT ON `jdoe_blog`.* TO 'jdoe_wpuser'@'localhost';\n" +
			"GRANT ALL PRIVILEGES ON `jdoe_wp`.`posts` TO 'jdoe_table'@'localhost';\n" +
			"GRANT USAGE ON *.* TO 'jdoe_idle'@'localhost';\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	grants := map[string][]string{}
	for _, u := range plan.DatabaseUsers {
		grants[u.Username] = u.Databases
	}
	wp := grants["jdoe_wpuser"]
	if len(wp) != 1 || wp[0] != "jdoe_wp" {
		t.Fatalf("jdoe_wpuser grants = %v, want [jdoe_wp]", wp)
	}
	if idle, ok := grants["jdoe_idle"]; !ok || len(idle) != 0 {
		t.Fatalf("jdoe_idle grants = %v, want present with no databases (USAGE on *.*)", idle)
	}
	if table, ok := grants["jdoe_table"]; !ok || len(table) != 0 {
		t.Fatalf("jdoe_table grants = %v, want present with no databases (table grant)", table)
	}
	if !warningsContain(plan.Warnings, "jdoe_wpuser", "jdoe_blog", "unsupported privilege set") {
		t.Fatalf("warnings = %+v, want unsupported privilege warning for jdoe_blog", plan.Warnings)
	}
	if !warningsContain(plan.Warnings, "jdoe_table", "jdoe_wp", "unsupported grant target") {
		t.Fatalf("warnings = %+v, want unsupported grant target warning for jdoe_table", plan.Warnings)
	}
}

func TestParse_DatabasesIgnoreHomedirMysqlFiles(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/mysql/jdoe_wp.sql":                          "-- dump\n",
		"cpmove-jdoe/homedir/public_html/mysql/jdoe_fixture.sql": "-- app fixture, not a cPanel dump\n",
		"cpmove-jdoe/mysql/../mysql/jdoe_traversal.sql":          "-- unsafe path\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	dbs := map[string]bool{}
	for _, d := range plan.Databases {
		dbs[d.Name] = true
	}
	if !dbs["jdoe_wp"] || dbs["jdoe_fixture"] || dbs["jdoe_traversal"] {
		t.Fatalf("databases = %+v, want only jdoe_wp", plan.Databases)
	}
}

func TestParse_EmailForwardersDNS(t *testing.T) {
	plan, err := Parse(bytes.NewReader(sampleArchive(t)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	emails := map[string]int{}
	for _, e := range plan.EmailAccounts {
		emails[e.Address] = e.QuotaMB
	}
	if _, ok := emails["sales@example.com"]; !ok {
		t.Fatalf("missing sales@example.com in %+v", plan.EmailAccounts)
	}
	if emails["sales@example.com"] != 1024 {
		t.Errorf("sales quota = %d MB, want 1024", emails["sales@example.com"])
	}
	if _, ok := emails["info@example.com"]; !ok {
		t.Errorf("missing info@example.com")
	}
	if emails["info@example.com"] != 1 {
		t.Errorf("info quota = %d MB, want 1", emails["info@example.com"])
	}

	var foundFwd bool
	for _, f := range plan.Forwarders {
		if f.Source == "contact@example.com" && f.Destination == "admin@example.com" {
			foundFwd = true
		}
	}
	if !foundFwd {
		t.Errorf("forwarder contact@->admin@ not found in %+v", plan.Forwarders)
	}

	if len(plan.DNSZones) != 1 || plan.DNSZones[0] != "example.com" {
		t.Errorf("dns zones = %+v, want [example.com]", plan.DNSZones)
	}
}

func TestParse_DNSRecordsFromBindZone(t *testing.T) {
	zone := "$TTL 14400\n" +
		"$ORIGIN example.com.\n" +
		"@\t\tIN SOA ns1.host.net. admin.example.com. (\n" +
		"\t\t\t2024010101 ; serial\n" +
		"\t\t\t3600 1800 1209600 86400 )\n" +
		"@\t14400\tIN NS\tns1.host.net.\n" +
		"@\t\tIN A\t203.0.113.5\n" +
		"www\t\tIN CNAME\texample.com.\n" +
		"shop\t\tIN A\t203.0.113.9\n" +
		"@\t\tIN MX\t0 mail.example.com.\n" +
		"mail\t\tIN A\t203.0.113.5\n" +
		"@\t\tIN TXT\t\"v=spf1 +mx ~all\"\n" +
		"default._domainkey IN TXT \"v=DKIM1; k=rsa; p=abc\"\n" +
		"_dmarc\t\tIN TXT\t\"v=DMARC1; p=none\"\n" +
		"_acme-challenge\tIN TXT\t\"token\"\n" +
		"_sip._tcp\tIN SRV\t10 20 5060 sip.example.com.\n" +
		"ptr\t\tIN PTR\thost.example.com.\n" +
		"ftp\t\tIN A\t203.0.113.7\n"
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe":                 "USER=jdoe\nDNS=example.com\n",
		"cpmove-jdoe/userdata/main":           "main_domain: example.com\n",
		"cpmove-jdoe/dnszones/example.com.db": zone,
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	type key struct{ name, typ string }
	got := map[key]DNSRecordEntry{}
	for _, r := range plan.DNSRecords {
		if r.Zone != "example.com" {
			t.Fatalf("record zone = %q, want example.com", r.Zone)
		}
		got[key{r.Name, r.Type}] = r
	}
	if _, ok := got[key{"@", "SOA"}]; ok {
		t.Fatalf("SOA should not be emitted as a record")
	}
	if _, ok := got[key{"ptr", "PTR"}]; ok {
		t.Fatalf("PTR should not be emitted as a tenant-zone record")
	}
	if r := got[key{"@", "A"}]; r.Content != "203.0.113.5" || r.TTL != 14400 {
		t.Fatalf("apex A = %+v, want 203.0.113.5 ttl 14400", r)
	}
	if r := got[key{"www", "CNAME"}]; r.Content != "example.com." {
		t.Fatalf("www CNAME = %+v", r)
	}
	if r := got[key{"@", "MX"}]; r.Priority != 0 || r.Content != "mail.example.com." {
		t.Fatalf("apex MX = %+v, want priority 0 content mail.example.com.", r)
	}
	if r := got[key{"_sip._tcp", "SRV"}]; r.Priority != 10 || r.Content != "20 5060 sip.example.com." {
		t.Fatalf("SRV = %+v, want priority 10 content '20 5060 sip.example.com.'", r)
	}
	if r := got[key{"@", "TXT"}]; r.Content != `"v=spf1 +mx ~all"` {
		t.Fatalf("apex TXT = %+v, want quoted spf", r)
	}
	if r := got[key{"shop", "A"}]; r.Content != "203.0.113.9" {
		t.Fatalf("shop A = %+v", r)
	}
}

func TestParse_DNSRecordsKeepQuotedTXTContent(t *testing.T) {
	records := parseZoneFile("example.com", []string{
		`$TTL 1h`,
		`@ IN SOA ns1.host.net. admin.example.com. ( 1 3600 1800 1209600 86400 )`,
		`txt IN TXT "keep  two spaces; and (paren) plus \"quote\"" ; comment`,
		`long IN TXT ( "first  part; " "second (part)" ) ; comment`,
		`next IN A 203.0.113.8`,
	})

	type key struct{ name, typ string }
	got := map[key]DNSRecordEntry{}
	for _, r := range records {
		got[key{r.Name, r.Type}] = r
	}
	if r := got[key{"txt", "TXT"}]; r.Content != `"keep  two spaces; and (paren) plus \"quote\""` || r.TTL != 3600 {
		t.Fatalf("txt TXT = %+v, want quoted content preserved with ttl 3600", r)
	}
	if r := got[key{"long", "TXT"}]; r.Content != `"first  part; " "second (part)"` {
		t.Fatalf("long TXT = %+v, want parenthesised quoted chunks preserved", r)
	}
	if r := got[key{"next", "A"}]; r.Content != "203.0.113.8" {
		t.Fatalf("next A = %+v, want parser to resume after TXT comments", r)
	}
}

func TestParse_DNSRecordsSkipOutOfZoneFQDNOwners(t *testing.T) {
	records := parseZoneFile("example.com", []string{
		`www.example.com. IN A 203.0.113.10`,
		` 600 IN AAAA 2001:db8::10`,
		`external.example.net. IN A 198.51.100.1`,
	})

	type key struct{ name, typ string }
	got := map[key]DNSRecordEntry{}
	for _, r := range records {
		got[key{r.Name, r.Type}] = r
	}
	if r := got[key{"www", "A"}]; r.Content != "203.0.113.10" {
		t.Fatalf("www FQDN A = %+v, want zone-relative www", r)
	}
	if r := got[key{"www", "AAAA"}]; r.Content != "2001:db8::10" || r.TTL != 600 {
		t.Fatalf("inherited owner AAAA = %+v, want www with ttl 600", r)
	}
	if _, ok := got[key{"external.example.net", "A"}]; ok {
		t.Fatalf("out-of-zone FQDN owner was imported: %+v", got[key{"external.example.net", "A"}])
	}
}

func TestParse_DNSRecordsRespectOriginDirectives(t *testing.T) {
	records := parseZoneFile("example.com", []string{
		`$ORIGIN example.com.`,
		`www IN A 203.0.113.10`,
		`$ORIGIN sub.example.com.`,
		`@ IN A 203.0.113.11`,
		`www 600 IN A 203.0.113.12`,
		` 1h IN AAAA 2001:db8::12`,
		`$ORIGIN external.example.net.`,
		`www IN A 198.51.100.1`,
	})

	type key struct{ name, typ string }
	got := map[key]DNSRecordEntry{}
	for _, r := range records {
		got[key{r.Name, r.Type}] = r
	}
	if r := got[key{"www", "A"}]; r.Content != "203.0.113.10" {
		t.Fatalf("www A = %+v, want origin-relative www", r)
	}
	if r := got[key{"sub", "A"}]; r.Content != "203.0.113.11" {
		t.Fatalf("sub A = %+v, want @ under sub.example.com origin", r)
	}
	if r := got[key{"www.sub", "A"}]; r.Content != "203.0.113.12" || r.TTL != 600 {
		t.Fatalf("www.sub A = %+v, want sub-origin relative record with ttl 600", r)
	}
	if r := got[key{"www.sub", "AAAA"}]; r.Content != "2001:db8::12" || r.TTL != 3600 {
		t.Fatalf("inherited www.sub AAAA = %+v, want inherited owner with 1h ttl", r)
	}
	if _, ok := got[key{"www.external.example.net", "A"}]; ok {
		t.Fatalf("external-origin owner was imported: %+v", got[key{"www.external.example.net", "A"}])
	}
}

func TestParse_RejectsNonArchive(t *testing.T) {
	if _, err := Parse(bytes.NewReader([]byte("not a gzip"))); err == nil {
		t.Fatal("expected error for non-gzip input")
	}
}

func TestParse_UnwrappedArchiveLayout(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"cp/jdoe":                        "USER=jdoe\nDNS=example.com\n",
		"userdata/main":                  "main_domain: example.com\n",
		"userdata/example.com":           "documentroot: /home/jdoe/public_html\n",
		"mysql/jdoe_wp.sql":              "-- dump\n",
		"homedir/etc/example.com/passwd": "sales:$6$abc:99:99::/home/jdoe/mail/example.com/sales:\n",
		"dnszones/example.com.db":        "$TTL 14400\n@ IN SOA ns1 root 1 2 3 4 5\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if plan.Username != "jdoe" || plan.MainDomain != "example.com" {
		t.Fatalf("account = %q / %q, want jdoe / example.com", plan.Username, plan.MainDomain)
	}
	if len(plan.Databases) != 1 || plan.Databases[0].Name != "jdoe_wp" {
		t.Fatalf("databases = %+v, want jdoe_wp", plan.Databases)
	}
	if len(plan.EmailAccounts) != 1 || plan.EmailAccounts[0].Address != "sales@example.com" {
		t.Fatalf("email accounts = %+v, want sales@example.com", plan.EmailAccounts)
	}
	if len(plan.DNSZones) != 1 || plan.DNSZones[0] != "example.com" {
		t.Fatalf("dns zones = %+v, want example.com", plan.DNSZones)
	}
}

func TestParse_UserdataAccountSubdirectory(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"var/cpanel/userdata/jdoe/main":        "main_domain: example.com\n",
		"var/cpanel/userdata/jdoe/example.com": "documentroot: /home/jdoe/public_html\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if plan.Username != "jdoe" || plan.MainDomain != "example.com" {
		t.Fatalf("account = %q / %q, want jdoe / example.com", plan.Username, plan.MainDomain)
	}
	if len(plan.Domains) != 1 {
		t.Fatalf("domains = %+v, want main domain only", plan.Domains)
	}
	if plan.Domains[0].DocumentRoot != "public_html" {
		t.Fatalf("docroot = %q, want public_html", plan.Domains[0].DocumentRoot)
	}
}

func TestParse_DNSZonesRequireZoneDBFiles(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe":                  "USER=jdoe\nDNS=example.com\n",
		"cpmove-jdoe/dnszones/example.com.db":  "$TTL 14400\n@ IN SOA ns1 root 1 2 3 4 5\n",
		"cpmove-jdoe/dnszones/example.com.bak": "$TTL 14400\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(plan.DNSZones) != 1 || plan.DNSZones[0] != "example.com" {
		t.Fatalf("dns zones = %+v, want [example.com]", plan.DNSZones)
	}
}

func TestParse_StripsCPanelHomeMountDocumentRoots(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe":              "USER=jdoe\nDNS=example.com\n",
		"cpmove-jdoe/userdata/main":        "main_domain: example.com\n",
		"cpmove-jdoe/userdata/example.com": "documentroot: /home2/jdoe/public_html\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(plan.Domains) != 1 {
		t.Fatalf("domains = %+v, want main domain only", plan.Domains)
	}
	if plan.Domains[0].DocumentRoot != "public_html" {
		t.Fatalf("docroot = %q, want public_html", plan.Domains[0].DocumentRoot)
	}
}

func TestParse_StripsExplicitHomeDirDocumentRoot(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe":              "USER=jdoe\nDNS=example.com\nHOMEDIR=/srv/cpanel/users/jdoe\n",
		"cpmove-jdoe/userdata/main":        "main_domain: example.com\n",
		"cpmove-jdoe/userdata/example.com": "documentroot: /srv/cpanel/users/jdoe/public_html/site\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(plan.Domains) != 1 {
		t.Fatalf("domains = %+v, want main domain only", plan.Domains)
	}
	if plan.Domains[0].DocumentRoot != "public_html/site" {
		t.Fatalf("docroot = %q, want public_html/site", plan.Domains[0].DocumentRoot)
	}
}

func TestParse_WarnsOnScannerFailure(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe": "USER=jdoe\nDNS=example.com\n",
		"cpmove-jdoe/mysql.sql": "GRANT ALL PRIVILEGES ON `jdoe_wp`.* TO '" +
			strings.Repeat("x", 1<<20) + "'@'localhost';\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, warning := range plan.Warnings {
		if strings.Contains(warning, "mysql.sql") && strings.Contains(warning, "token too long") {
			return
		}
	}
	t.Fatalf("warnings = %+v, want mysql.sql token-too-long warning", plan.Warnings)
}

func TestParse_WarnsWhenRecognizedControlFileIsCapped(t *testing.T) {
	line := "#" + strings.Repeat("x", 1022) + "\n"
	archive := buildArchive(t, map[string]string{
		"cpmove-jdoe/cp/jdoe": "USER=jdoe\nDNS=example.com\n" +
			strings.Repeat(line, maxConfigBytes/len(line)+1),
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for _, warning := range plan.Warnings {
		if strings.Contains(warning, "cp/jdoe") && strings.Contains(warning, "truncated") {
			return
		}
	}
	t.Fatalf("warnings = %+v, want cp/jdoe truncation warning", plan.Warnings)
}

func warningsContain(warnings []string, parts ...string) bool {
	for _, warning := range warnings {
		matches := true
		for _, part := range parts {
			if !strings.Contains(warning, part) {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	return false
}

// The main domain is stored with the account, so it gets the same
// lower-case form as every other domain in the plan.
func TestParse_MainDomainIsLowerCase(t *testing.T) {
	archive := buildArchive(t, map[string]string{
		"cp/jdoe":       "USER=jdoe\nDNS=Example.COM\n",
		"userdata/main": "main_domain: Example.COM\n",
	})

	plan, err := Parse(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if plan.MainDomain != "example.com" {
		t.Fatalf("main domain = %q, want example.com", plan.MainDomain)
	}
	if len(plan.Domains) == 0 || plan.Domains[0].Name != plan.MainDomain {
		t.Fatalf("domains = %+v, want the main domain entry to match %q", plan.Domains, plan.MainDomain)
	}
}
