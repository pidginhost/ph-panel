package core

import (
	"errors"
	"testing"

	"github.com/lib/pq"
)

func TestNodeTypeMigrationDefaultsAndCheck(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginMigrationTestTx(t)

	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE nodes (id uuid PRIMARY KEY);
		CREATE TEMP TABLE accounts (id uuid PRIMARY KEY, node_id uuid REFERENCES nodes(id));
		CREATE TEMP TABLE users (id uuid PRIMARY KEY, allowed_node_ids uuid[]);
		CREATE TEMP TABLE account_migrations (id uuid PRIMARY KEY, source_node_id uuid, dest_node_id uuid, status text);
		CREATE TEMP TABLE cpanel_migrations (id uuid PRIMARY KEY, node_id uuid, status text);
		INSERT INTO nodes VALUES ('30000000-0000-0000-0000-000000000001');`)

	runEmbeddedMigration(t, tx, "migrations/000180_node_type_ipv6.up.sql")

	assertMigrationCount(t, tx, `SELECT count(*) FROM nodes
		WHERE node_type = 'hosting' AND ipv6_address = ''`, 1)

	mustMigrationExec(t, tx, `SAVEPOINT bad_type`)
	_, err := tx.ExecContext(t.Context(), `UPDATE nodes SET node_type = 'other'`)
	assertSQLState(t, err, "23514")
	mustMigrationExec(t, tx, `ROLLBACK TO SAVEPOINT bad_type`)
}

func assertSQLState(t *testing.T, err error, code string) {
	t.Helper()
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) {
		t.Fatalf("error = %v, want SQLSTATE %s", err, code)
	}
	if string(pqErr.Code) != code {
		t.Fatalf("SQLSTATE = %s (%s), want %s", pqErr.Code, pqErr.Message, code)
	}
}
