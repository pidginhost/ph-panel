package core

import (
	"testing"
)

// Existing live domains are marked verified as 'legacy' so their mail keeps
// working; deleted rows stay unverified. A new row starts unverified with its
// own token, and a verification needs both its time and its method.
func TestDomainOwnershipMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE domains (
			id uuid PRIMARY KEY,
			name varchar(255) NOT NULL,
			status text NOT NULL DEFAULT 'active',
			created_at timestamptz NOT NULL DEFAULT NOW()
		);
		INSERT INTO domains (id, name, status) VALUES
			('a0000000-0000-0000-0000-000000000001', 'live.example', 'active'),
			('a0000000-0000-0000-0000-000000000002', 'held.example', 'suspended'),
			('a0000000-0000-0000-0000-000000000003', 'gone.example', 'deleted');`)

	runEmbeddedMigration(t, tx, "migrations/000201_domain_ownership.up.sql")

	assertMigrationCount(t, tx, `SELECT count(*) FROM domains
		WHERE ownership_verified_via = 'legacy' AND ownership_verified_at IS NOT NULL`, 2)
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains
		WHERE id = 'a0000000-0000-0000-0000-000000000003' AND ownership_verified_at IS NULL AND ownership_verified_via IS NULL`, 1)
	assertMigrationCount(t, tx, `SELECT count(DISTINCT ownership_token) FROM domains WHERE ownership_token ~ '^[0-9a-f]{32}$'`, 3)

	mustMigrationExec(t, tx, `INSERT INTO domains (id, name) VALUES ('a0000000-0000-0000-0000-000000000004', 'new.example')`)
	assertMigrationCount(t, tx, `SELECT count(*) FROM domains
		WHERE id = 'a0000000-0000-0000-0000-000000000004' AND ownership_verified_at IS NULL AND length(ownership_token) = 32`, 1)

	for _, bad := range []string{
		`UPDATE domains SET ownership_verified_at = NOW() WHERE id = 'a0000000-0000-0000-0000-000000000004'`,
		`UPDATE domains SET ownership_verified_at = NOW(), ownership_verified_via = 'guess' WHERE id = 'a0000000-0000-0000-0000-000000000004'`,
	} {
		mustMigrationExec(t, tx, `SAVEPOINT bad`)
		if _, err := tx.ExecContext(t.Context(), bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
		mustMigrationExec(t, tx, `ROLLBACK TO SAVEPOINT bad`)
	}
}
