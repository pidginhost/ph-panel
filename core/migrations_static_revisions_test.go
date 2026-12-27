package core

import (
	"testing"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	staticRevisionsUp   = "migrations/000214_static_revisions.up.sql"
	staticRevisionsDown = "migrations/000214_static_revisions.down.sql"
)

// Accounts that exist before the migration have no choice after it. Going back
// removes nothing but the table.
func TestStaticRevisionsMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)
	mustMigrationExec(t, tx, `
		CREATE SCHEMA static_revisions_test;
		SET LOCAL search_path = static_revisions_test;
		CREATE TABLE accounts (id uuid PRIMARY KEY, status text NOT NULL DEFAULT 'active');
		INSERT INTO accounts (id) VALUES
			('a0000000-0000-0000-0000-00000000000a'),
			('a0000000-0000-0000-0000-00000000000b');`)
	runEmbeddedMigration(t, tx, staticRevisionsUp)
	assertMigrationCount(t, tx, `SELECT count(*) FROM static_revisions`, 0)

	mustMigrationExec(t, tx, `INSERT INTO static_revisions (account_id, enabled) SELECT id, true FROM accounts`)
	assertMigrationCount(t, tx, `SELECT count(*) FROM static_revisions
		WHERE version = 1 AND confirmed_version = 0 AND attempts = 0 AND next_attempt_at <= NOW()
		  AND changed_at IS NOT NULL AND claimed_by IS NULL AND claimed_until IS NULL`, 2)

	for _, query := range []string{
		`UPDATE static_revisions SET confirmed_version = version + 1`,
		`UPDATE static_revisions SET claimed_by = gen_random_uuid()`,
	} {
		mustMigrationExec(t, tx, `SAVEPOINT refused`)
		_, err := tx.ExecContext(t.Context(), query)
		var pgErr *pq.Error
		require.ErrorAs(t, err, &pgErr, query)
		assert.Equal(t, "23514", string(pgErr.Code), query)
		mustMigrationExec(t, tx, `ROLLBACK TO SAVEPOINT refused`)
	}

	mustMigrationExec(t, tx, `DELETE FROM accounts WHERE id = 'a0000000-0000-0000-0000-00000000000b'`)
	assertMigrationCount(t, tx, `SELECT count(*) FROM static_revisions`, 1)

	runEmbeddedMigration(t, tx, staticRevisionsDown)
	assertMigrationCount(t, tx, `SELECT count(*) FROM accounts WHERE status = 'active'`, 1)
	assertMigrationCount(t, tx, `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'static_revisions_test' AND table_name = 'static_revisions'`, 0)
}

// An operator who goes back to an earlier panel and upgrades again finds the
// choices as they were, each one due, as the node may have changed meanwhile.
func TestStaticRevisionsMigrationKeepsTheChoices(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)
	mustMigrationExec(t, tx, `
		CREATE SCHEMA static_revisions_test;
		SET LOCAL search_path = static_revisions_test;
		CREATE TABLE accounts (id uuid PRIMARY KEY);
		INSERT INTO accounts (id) SELECT ('a0000000-0000-0000-0000-00000000000' || n)::uuid FROM generate_series(1, 4) n;`)
	runEmbeddedMigration(t, tx, staticRevisionsUp)
	// The first is confirmed, the second waits after failures, the third is
	// claimed, and the fourth has no choice.
	mustMigrationExec(t, tx, `
		INSERT INTO static_revisions VALUES
			('a0000000-0000-0000-0000-000000000001', true, 3, 3, 0, '2026-01-01', '2026-01-01', NULL, NULL),
			('a0000000-0000-0000-0000-000000000002', false, 2, 1, 5, 'infinity', '2026-01-02', NULL, NULL),
			('a0000000-0000-0000-0000-000000000003', true, 1, 0, 1, 'infinity', '2026-01-03', gen_random_uuid(), 'infinity');`)
	tables := func(want string) {
		t.Helper()
		var got string
		require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT string_agg(table_name, ' ' ORDER BY table_name)
			FROM information_schema.tables WHERE table_schema = 'static_revisions_test'`).Scan(&got))
		require.Equal(t, want, got)
	}
	choices := func(want string) {
		t.Helper()
		var got string
		require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT string_agg(
			concat_ws(' ', right(account_id::text, 1), enabled, version, changed_at::date), ', ' ORDER BY account_id)
			FROM static_revisions`).Scan(&got))
		assert.Equal(t, want, got)
		assertMigrationCount(t, tx, `SELECT count(*) FROM static_revisions WHERE NOT (confirmed_version = 0
			AND attempts = 0 AND next_attempt_at <= NOW() AND claimed_by IS NULL AND claimed_until IS NULL)`, 0)
	}

	runEmbeddedMigration(t, tx, staticRevisionsDown)
	tables("accounts static_revisions_saved")
	runEmbeddedMigration(t, tx, staticRevisionsUp)
	tables("accounts static_revisions")
	choices("1 t 3 2026-01-01, 2 f 2 2026-01-02, 3 t 1 2026-01-03")

	// Again, with a changed choice and an account that goes meanwhile.
	mustMigrationExec(t, tx, `UPDATE static_revisions SET enabled = false, version = 4, confirmed_version = 4, changed_at = '2026-02-01'
		WHERE account_id = 'a0000000-0000-0000-0000-000000000001'`)
	runEmbeddedMigration(t, tx, staticRevisionsDown)
	mustMigrationExec(t, tx, `DELETE FROM accounts WHERE id = 'a0000000-0000-0000-0000-000000000002'`)
	runEmbeddedMigration(t, tx, staticRevisionsUp)
	choices("1 f 4 2026-02-01, 3 t 1 2026-01-03")

	// Restoring a backup over a database that went back can leave both tables.
	// The choice in use wins over the saved one.
	mustMigrationExec(t, tx, `
		CREATE TABLE static_revisions_saved AS
			SELECT account_id, NOT enabled AS enabled, 9::bigint AS version, '2025-01-01'::timestamptz AS changed_at FROM static_revisions;
		ALTER TABLE static_revisions_saved ADD PRIMARY KEY (account_id);`)
	runEmbeddedMigration(t, tx, staticRevisionsDown)
	runEmbeddedMigration(t, tx, staticRevisionsUp)
	choices("1 f 4 2026-02-01, 3 t 1 2026-01-03")
}
