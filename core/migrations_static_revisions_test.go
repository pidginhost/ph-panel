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

// Accounts that exist before the migration have no choice after it, and
// going back forgets the choices and nothing else.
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
	runEmbeddedMigration(t, tx, staticRevisionsUp)
	assertMigrationCount(t, tx, `SELECT count(*) FROM static_revisions`, 0)
}
