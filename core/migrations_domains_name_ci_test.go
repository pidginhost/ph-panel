package core

import (
	"testing"
)

// Domain names compare case-insensitively. Rows that differ only in case
// and are not deleted are resolved deterministically: the earliest
// created row (lowest id on a tie) keeps the name and the rest are
// soft-deleted. Afterwards the index refuses any new case variant.
func TestDomainsNameCaseInsensitiveMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE domains (
			id uuid PRIMARY KEY,
			account_id uuid NOT NULL,
			name varchar(255) NOT NULL,
			status text NOT NULL DEFAULT 'active',
			created_at timestamptz NOT NULL DEFAULT NOW(),
			updated_at timestamptz NOT NULL DEFAULT '2026-01-01T00:00:00Z'
		);
		CREATE UNIQUE INDEX idx_domains_name_active ON domains(name) WHERE status <> 'deleted';
		INSERT INTO domains (id, account_id, name, status, created_at) VALUES
			('a0000000-0000-0000-0000-000000000004', '10000000-0000-0000-0000-000000000004', 'example.com', 'deleted',   '2026-01-01T00:00:00Z'),
			('a0000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000001', 'example.com', 'active',    '2026-02-01T00:00:00Z'),
			('a0000000-0000-0000-0000-000000000002', '10000000-0000-0000-0000-000000000002', 'Example.COM', 'active',    '2026-03-01T00:00:00Z'),
			('a0000000-0000-0000-0000-000000000003', '10000000-0000-0000-0000-000000000003', 'EXAMPLE.com', 'suspended', '2026-04-01T00:00:00Z'),
			('b0000000-0000-0000-0000-000000000002', '10000000-0000-0000-0000-000000000001', 'Shop.example.org', 'active', '2026-02-01T00:00:00Z'),
			('b0000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000002', 'shop.example.org', 'active', '2026-02-01T00:00:00Z'),
			('c0000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000003', 'Other.Example.net', 'active', '2026-02-01T00:00:00Z');`)

	runEmbeddedMigration(t, tx, "migrations/000163_domains_name_case_insensitive.up.sql")

	for id, want := range map[string]string{
		"a0000000-0000-0000-0000-000000000004": "deleted",
		"a0000000-0000-0000-0000-000000000001": "active",
		"a0000000-0000-0000-0000-000000000002": "deleted",
		"a0000000-0000-0000-0000-000000000003": "deleted",
		"b0000000-0000-0000-0000-000000000001": "active",
		"b0000000-0000-0000-0000-000000000002": "deleted",
		"c0000000-0000-0000-0000-000000000001": "active",
	} {
		assertMigrationCount(t, tx, `SELECT count(*) FROM domains WHERE id = '`+id+`' AND status = '`+want+`'`, 1)
	}
	// Soft-deleted rows carry the time they were retired.
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains WHERE updated_at > '2026-01-01T00:00:00Z'`, 3)
	// Names are not rewritten.
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains WHERE name = 'Other.Example.net'`, 1)

	mustMigrationExec(t, tx, `SAVEPOINT variant`)
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO domains (id, account_id, name) VALUES
		('d0000000-0000-0000-0000-000000000001', '10000000-0000-0000-0000-000000000005', 'EXAMPLE.COM')`); err == nil {
		t.Fatal("a case variant of an active name was accepted after the migration")
	}
	mustMigrationExec(t, tx, `ROLLBACK TO SAVEPOINT variant`)
	mustMigrationExec(t, tx, `INSERT INTO domains (id, account_id, name, status) VALUES
		('d0000000-0000-0000-0000-000000000002', '10000000-0000-0000-0000-000000000005', 'EXAMPLE.COM', 'deleted')`)
}
