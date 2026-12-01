package core

import (
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Ubuntu 26.04 ships only PHP 8.5, so new accounts default to it. Accounts
// that exist before the upgrade keep the version they run today, and a
// rollback restores the old default without rewriting newer rows.
func TestAccountRuntimeDefaultPHP85Migration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openSchemaTestTx(t)
	schema := pq.QuoteIdentifier("runtime_default_" + uuid.NewString())
	mustMigrationExec(t, tx, `CREATE SCHEMA `+schema)
	mustMigrationExec(t, tx, `SET LOCAL search_path TO `+schema)
	mustMigrationExec(t, tx, `CREATE TABLE accounts (id int PRIMARY KEY)`)
	runEmbeddedMigration(t, tx, "migrations/000044_add_account_runtime.up.sql")
	mustMigrationExec(t, tx, `INSERT INTO accounts (id) VALUES (1)`)

	runEmbeddedMigration(t, tx, "migrations/000169_account_runtime_default_php85.up.sql")
	mustMigrationExec(t, tx, `INSERT INTO accounts (id) VALUES (2)`)

	runEmbeddedMigration(t, tx, "migrations/000169_account_runtime_default_php85.down.sql")
	mustMigrationExec(t, tx, `INSERT INTO accounts (id) VALUES (3)`)

	for _, tt := range []struct {
		id      int
		version string
	}{
		{1, "8.4"}, // existed before the upgrade
		{2, "8.5"}, // created under the new default
		{3, "8.4"}, // created after the rollback
	} {
		var name, version string
		require.NoError(t, tx.QueryRowContext(t.Context(),
			`SELECT runtime_name, runtime_version FROM accounts WHERE id=$1`, tt.id).Scan(&name, &version))
		require.Equal(t, "php", name, "account %d", tt.id)
		require.Equal(t, tt.version, version, "account %d", tt.id)
	}
}
