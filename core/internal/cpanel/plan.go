// Package cpanel parses a cPanel account-transfer archive
// (cpmove-USER.tar.gz or a full cpbackup) into a structured,
// read-only MigrationPlan describing what an operator would recreate
// in PH Panel: the account, its domains, databases, mailboxes,
// forwarders, and DNS zones. Parsing never mutates anything and never
// touches the panel database or an agent; Importer consumes the plan
// when an operator chooses to apply it. Anything the parser cannot make
// sense of is recorded in Warnings rather than failing the whole run,
// so a partial cPanel backup still yields a usable plan.
package cpanel

// DomainType classifies a hosted domain the way PH Panel models it.
const (
	DomainMain      = "main"
	DomainAddon     = "addon"
	DomainParked    = "parked"
	DomainSubdomain = "subdomain"
)

// MigrationPlan is the parsed, provisioning-agnostic view of a cPanel
// account backup. It stays read-only; Importer is the separate
// provisioning layer that can apply the plan to the panel database.
// Slices are always non-nil (empty, not nil) so JSON output and callers
// never special-case null.
type MigrationPlan struct {
	Username      string              `json:"username"`
	MainDomain    string              `json:"main_domain"`
	Plan          string              `json:"plan,omitempty"`
	ContactEmail  string              `json:"contact_email,omitempty"`
	Domains       []DomainEntry       `json:"domains"`
	Databases     []DatabaseEntry     `json:"databases"`
	DatabaseUsers []DatabaseUserEntry `json:"database_users"`
	EmailAccounts []EmailEntry        `json:"email_accounts"`
	Forwarders    []ForwarderEntry    `json:"forwarders"`
	DNSZones      []string            `json:"dns_zones"`
	DNSRecords    []DNSRecordEntry    `json:"dns_records"`
	// Htaccess reports, per site, the .htaccess rules the account used and
	// what PH Panel does about each.
	Htaccess []HtaccessFinding `json:"htaccess"`
	// Warnings collects non-fatal parse issues (unknown layout, a
	// malformed line, a referenced-but-missing file) so the operator
	// sees what was skipped without the run failing.
	Warnings []string `json:"warnings"`
}

// DomainEntry is one hosted domain and the document root cPanel
// recorded for it (relative to the tenant home, e.g. "public_html").
type DomainEntry struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	DocumentRoot string `json:"document_root,omitempty"`
}

// DatabaseEntry is one database found in the backup. Engine is
// "mysql" for cPanel's MySQL/MariaDB dumps; PostgreSQL backups use
// "postgresql".
type DatabaseEntry struct {
	Name   string `json:"name"`
	Engine string `json:"engine"`
}

// DatabaseUserEntry is one cPanel database user and the databases it was
// granted, parsed from the GRANT statements in mysql.sql. Databases lists
// the database names where cPanel granted ALL at database scope.
type DatabaseUserEntry struct {
	Username  string   `json:"username"`
	Databases []string `json:"databases"`
}

// DNSRecordEntry is one record parsed from a cPanel BIND zone file
// (dnszones/<zone>.db). Name is relative to the zone ("@" for the apex);
// Content is the record data (TXT keeps its surrounding quotes, MX/SRV
// carry their priority in Priority instead of Content).
type DNSRecordEntry struct {
	Zone     string `json:"zone"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	TTL      int    `json:"ttl"`
	Content  string `json:"content"`
	Priority int    `json:"priority,omitempty"`
}

// EmailEntry is one mailbox. QuotaMB is 0 when cPanel recorded an
// unlimited quota or none was found.
type EmailEntry struct {
	Address string `json:"address"`
	QuotaMB int    `json:"quota_mb"`
}

// ForwarderEntry is one email forwarder / alias. Destination is the
// raw cPanel target (an address, a pipe, or ":blackhole:").
type ForwarderEntry struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
}

func newPlan() *MigrationPlan {
	return &MigrationPlan{
		Domains:       []DomainEntry{},
		Databases:     []DatabaseEntry{},
		DatabaseUsers: []DatabaseUserEntry{},
		EmailAccounts: []EmailEntry{},
		Forwarders:    []ForwarderEntry{},
		DNSZones:      []string{},
		DNSRecords:    []DNSRecordEntry{},
		Htaccess:      []HtaccessFinding{},
		Warnings:      []string{},
	}
}
