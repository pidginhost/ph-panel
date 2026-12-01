package core

import "testing"

// Domain removal used to leave the domain's mailboxes, subdomains and, in
// older releases, forwarders live. The migration retires those rows and
// leaves the children of live domains alone.
func TestRemovedDomainChildrenMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE accounts (id uuid PRIMARY KEY);
		CREATE TEMP TABLE domains (id uuid PRIMARY KEY, status text NOT NULL);
		CREATE TEMP TABLE email_accounts (
			id uuid PRIMARY KEY, domain_id uuid NOT NULL, status text NOT NULL,
			updated_at timestamptz NOT NULL DEFAULT '2026-01-01T00:00:00Z');
		CREATE TEMP TABLE subdomains (
			id uuid PRIMARY KEY, domain_id uuid NOT NULL, status text NOT NULL,
			updated_at timestamptz NOT NULL DEFAULT '2026-01-01T00:00:00Z');
		CREATE TEMP TABLE email_forwarders (id uuid PRIMARY KEY, domain_id uuid NOT NULL);
		INSERT INTO domains (id, status) VALUES
			('a0000000-0000-0000-0000-000000000001', 'deleted'),
			('a0000000-0000-0000-0000-000000000002', 'active');
		INSERT INTO email_accounts (id, domain_id, status) VALUES
			('b0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-000000000001', 'active'),
			('b0000000-0000-0000-0000-000000000002', 'a0000000-0000-0000-0000-000000000001', 'suspended'),
			('b0000000-0000-0000-0000-000000000003', 'a0000000-0000-0000-0000-000000000002', 'active');
		INSERT INTO subdomains (id, domain_id, status) VALUES
			('c0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-000000000001', 'active'),
			('c0000000-0000-0000-0000-000000000002', 'a0000000-0000-0000-0000-000000000002', 'active');
		INSERT INTO email_forwarders (id, domain_id) VALUES
			('d0000000-0000-0000-0000-000000000001', 'a0000000-0000-0000-0000-000000000001'),
			('d0000000-0000-0000-0000-000000000002', 'a0000000-0000-0000-0000-000000000002');`)

	assertRetired := func() {
		t.Helper()
		assertMigrationCount(t, tx, `SELECT count(*) FROM email_accounts
			WHERE domain_id = 'a0000000-0000-0000-0000-000000000001' AND status <> 'deleted'`, 0)
		assertMigrationCount(t, tx, `SELECT count(*) FROM subdomains
			WHERE domain_id = 'a0000000-0000-0000-0000-000000000001' AND status <> 'deleted'`, 0)
		assertMigrationCount(t, tx, `SELECT count(*) FROM email_forwarders
			WHERE domain_id = 'a0000000-0000-0000-0000-000000000001'`, 0)
		assertMigrationCount(t, tx, `SELECT count(*) FROM email_accounts
			WHERE domain_id = 'a0000000-0000-0000-0000-000000000002' AND status = 'active'`, 1)
		assertMigrationCount(t, tx, `SELECT count(*) FROM subdomains
			WHERE domain_id = 'a0000000-0000-0000-0000-000000000002' AND status = 'active'`, 1)
		assertMigrationCount(t, tx, `SELECT count(*) FROM email_forwarders
			WHERE domain_id = 'a0000000-0000-0000-0000-000000000002'`, 1)
	}

	runEmbeddedMigration(t, tx, "migrations/000173_suspension_reason_and_domain_children.up.sql")
	assertRetired()
	// Retired rows carry the time they were retired; live ones are untouched.
	assertMigrationCount(t, tx, `SELECT count(*) FROM email_accounts WHERE updated_at > '2026-01-01T00:00:00Z'`, 2)
	assertMigrationCount(t, tx, `SELECT count(*) FROM subdomains WHERE updated_at > '2026-01-01T00:00:00Z'`, 1)

	// A second run changes nothing.
	runEmbeddedMigration(t, tx, "migrations/000173_suspension_reason_and_domain_children.up.sql")
	assertRetired()
}
