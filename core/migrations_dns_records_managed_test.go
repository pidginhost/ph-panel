package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
)

// The managed flag is new, so rows written before it existed are
// classified by content: only a row that is exactly what the mail DNS
// automation writes for its domain is taken as panel-managed.
func TestDNSRecordsManagedMigrationClassifiesExistingRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE nodes (id uuid PRIMARY KEY, ip_address varchar(45) DEFAULT '');
		CREATE TEMP TABLE accounts (id uuid PRIMARY KEY, node_id uuid);
		CREATE TEMP TABLE domains (id uuid PRIMARY KEY, account_id uuid NOT NULL, name varchar(255) NOT NULL);
		CREATE TEMP TABLE dns_zones (id uuid PRIMARY KEY, domain_id uuid NOT NULL);
		CREATE TEMP TABLE dns_records (
			id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
			zone_id uuid NOT NULL,
			type varchar(10) NOT NULL,
			name varchar(255) NOT NULL,
			content text NOT NULL,
			ttl int NOT NULL DEFAULT 3600,
			priority int NOT NULL DEFAULT 0,
			comment text NOT NULL DEFAULT ''
		);
		INSERT INTO nodes VALUES ('30000000-0000-0000-0000-000000000001', '203.0.113.10');
		INSERT INTO accounts VALUES ('10000000-0000-0000-0000-000000000001', '30000000-0000-0000-0000-000000000001');
		INSERT INTO domains VALUES
			('20000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000001', 'example.com'),
			('20000000-0000-0000-0000-000000000002', '10000000-0000-0000-0000-000000000001', 'example.org');
		INSERT INTO dns_zones VALUES
			('40000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001'),
			('40000000-0000-0000-0000-000000000002', '20000000-0000-0000-0000-000000000002');`)

	const panelZone = "40000000-0000-0000-0000-000000000001"
	const tenantZone = "40000000-0000-0000-0000-000000000002"
	managed := []struct{ typ, name, content string }{
		{"MX", "@", "mail.example.com."},
		{"TXT", "@", `"v=spf1 a mx ip4:203.0.113.10 ip6:2001:db8::10 ~all"`},
		{"TXT", "_dmarc", `"v=DMARC1; p=none; rua=mailto:dmarc-reports@example.com; aspf=r; adkim=r; fo=1"`},
		{"A", "mail", "203.0.113.10"},
		{"AAAA", "mail", "2001:db8::10"},
		{"A", "mta-sts", "203.0.113.10"},
		{"TXT", "phpanel._domainkey", `"v=DKIM1; k=rsa; p=MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA"`},
		{"TXT", "_mta-sts", fmt.Sprintf(`"v=STSv1; id=%s"`, testMTASTSPolicyID("example.com", "testing"))},
		{"TXT", "_smtp._tls", `"v=TLSRPTv1; rua=mailto:postmaster@example.com"`},
		{"SRV", "_imaps._tcp", "1 993 mail.example.com."},
		{"SRV", "_pop3._tcp", "0 0 ."},
		{"TXT", "_caldavs._tcp", `"path=/.well-known/caldav"`},
	}
	for _, rec := range managed {
		priority := 0
		if rec.typ == "MX" {
			priority = 10
		}
		mustMigrationExec(t, tx, `INSERT INTO dns_records (zone_id, type, name, content, priority) VALUES ($1, $2, $3, $4, $5)`,
			panelZone, rec.typ, rec.name, rec.content, priority)
	}

	tenant := []struct {
		zone, typ, name, content string
		priority, ttl            int
	}{
		{tenantZone, "MX", "@", "tenant-example-org.mail.protection.example.net.", 0, 3600},
		{tenantZone, "TXT", "@", `"v=spf1 include:spf.protection.example.net -all"`, 0, 3600},
		{tenantZone, "TXT", "_dmarc", `"v=DMARC1; p=reject; rua=mailto:dmarc@example.net"`, 0, 3600},
		{tenantZone, "A", "mail", "198.51.100.20", 0, 3600},
		{tenantZone, "TXT", "_mta-sts", `"v=STSv1; id=tenant2026"`, 0, 3600},
		{tenantZone, "SRV", "_imaps._tcp", "0 1 993 outlook.example.net.", 0, 3600},
		// The panel's DMARC text with a tenant-chosen TTL was edited.
		{tenantZone, "TXT", "_dmarc", `"v=DMARC1; p=none; rua=mailto:dmarc-reports@example.org; aspf=r; adkim=r; fo=1"`, 0, 300},
		// Another domain's panel MX target does not describe this zone.
		{tenantZone, "MX", "@", "mail.example.com.", 10, 3600},
		// Apex and www address rows are not mail records.
		{panelZone, "A", "@", "203.0.113.10", 0, 3600},
		{panelZone, "A", "www", "203.0.113.10", 0, 3600},
	}
	for _, rec := range tenant {
		mustMigrationExec(t, tx, `INSERT INTO dns_records (zone_id, type, name, content, priority, ttl) VALUES ($1, $2, $3, $4, $5, $6)`,
			rec.zone, rec.typ, rec.name, rec.content, rec.priority, rec.ttl)
	}

	runEmbeddedMigration(t, tx, "migrations/000162_dns_records_managed.up.sql")

	for _, rec := range managed {
		assertMigrationCount(t, tx, fmt.Sprintf(
			`SELECT count(*) FROM dns_records WHERE zone_id = '%s' AND type = '%s' AND name = '%s' AND managed`,
			panelZone, rec.typ, rec.name), 1)
	}
	assertMigrationCount(t, tx, `SELECT count(*) FROM dns_records WHERE managed`, len(managed))
	assertMigrationCount(t, tx, `SELECT count(*) FROM dns_records WHERE zone_id = '`+tenantZone+`' AND managed`, 0)
}

func testMTASTSPolicyID(domain, mode string) string {
	canonical := fmt.Sprintf("STSv1\nmode:%s\nmx:mail.%s\nmax_age:604800", mode, domain)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])[:20]
}
