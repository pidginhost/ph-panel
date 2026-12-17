package core

import (
	"database/sql"
	"testing"

	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const staticNodesUp = "migrations/000197_static_nodes.up.sql"

func beginStaticNodesMigrationTx(t *testing.T) *sql.Tx {
	t.Helper()
	tx := beginMigrationTestTx(t)
	// Use a transactional schema so the functions as well as the tables
	// are private to the test. PostgreSQL does not search pg_temp for functions.
	mustMigrationExec(t, tx, `
		CREATE SCHEMA static_nodes_test;
		SET LOCAL search_path = static_nodes_test;
		CREATE TABLE nodes (id uuid PRIMARY KEY DEFAULT gen_random_uuid());
		CREATE TABLE plans (id uuid PRIMARY KEY DEFAULT gen_random_uuid());
		CREATE TABLE accounts (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), node_id uuid REFERENCES nodes, plan_id uuid REFERENCES plans);
		CREATE TABLE users (allowed_node_ids uuid[]);
		CREATE TABLE account_migrations (account_id uuid REFERENCES accounts, source_node_id uuid, dest_node_id uuid, status text DEFAULT 'running');
		CREATE TABLE cpanel_migrations (node_id uuid, status text DEFAULT 'pending');
		CREATE TABLE static_sites (domain_id uuid PRIMARY KEY DEFAULT gen_random_uuid());
		INSERT INTO nodes DEFAULT VALUES;
		INSERT INTO plans DEFAULT VALUES;
		INSERT INTO accounts (node_id, plan_id) SELECT nodes.id, plans.id FROM nodes, plans;
		INSERT INTO static_sites DEFAULT VALUES;`)
	runEmbeddedMigration(t, tx, "migrations/000180_node_type_ipv6.up.sql")
	return tx
}

func requireStaticNodesViolation(t *testing.T, tx *sql.Tx, constraint, query string) {
	t.Helper()
	mustMigrationExec(t, tx, "SAVEPOINT refused")
	_, err := tx.ExecContext(t.Context(), query)
	var pgErr *pq.Error
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "23514", string(pgErr.Code), query)
	assert.Equal(t, constraint, pgErr.Constraint, query)
	mustMigrationExec(t, tx, "ROLLBACK TO SAVEPOINT refused")
}

func TestStaticNodesMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginStaticNodesMigrationTx(t)
	runEmbeddedMigration(t, tx, staticNodesUp)
	assertMigrationCount(t, tx, `SELECT count(*) FROM accounts a JOIN plans p ON a.plan_id=p.id
		JOIN nodes n ON n.id=a.node_id WHERE a.kind='hosting' AND p.kind='hosting' AND n.node_type='hosting'`, 1)
	assertMigrationCount(t, tx, "SELECT count(*) FROM static_sites WHERE canonical_name=''", 1)
	mustMigrationExec(t, tx, `
		INSERT INTO plans (kind) VALUES ('static');
		INSERT INTO nodes (node_type) VALUES ('static');
		INSERT INTO users SELECT ARRAY[id] FROM nodes WHERE node_type='static';
		INSERT INTO accounts (kind, node_id, plan_id)
			SELECT 'static', n.id, p.id FROM nodes n, plans p WHERE n.node_type='static' AND p.kind='static';`)
	for _, tc := range []struct{ constraint, query string }{
		{"plans_kind_check", "INSERT INTO plans (kind) VALUES ('other')"},
		{"accounts_kind_check", "INSERT INTO accounts (kind) VALUES ('other')"},
		{"accounts_node_kind", "INSERT INTO accounts (node_id) SELECT id FROM nodes WHERE node_type='static'"},
		{"accounts_node_kind", "INSERT INTO accounts (kind, node_id) SELECT 'static', id FROM nodes WHERE node_type='hosting'"},
		{"accounts_node_kind", "UPDATE accounts SET node_id=(SELECT id FROM nodes WHERE node_type='static') WHERE kind='hosting'"},
		{"accounts_kind_immutable", "UPDATE accounts SET kind='static', plan_id=NULL, node_id=NULL WHERE kind='hosting'"},
		{"plans_kind_in_use", "UPDATE plans SET kind='static' WHERE kind='hosting'"},
		{"accounts_plan_kind", "INSERT INTO accounts (plan_id) SELECT id FROM plans WHERE kind='static'"},
		{"accounts_plan_kind", "UPDATE accounts SET plan_id=(SELECT id FROM plans WHERE kind='hosting') WHERE kind='static'"},
		{"nodes_type_accounts", "UPDATE nodes SET node_type='static' WHERE node_type='hosting'"},
		{"nodes_type_accounts", "UPDATE nodes SET node_type='hosting' WHERE node_type='static'"},
		{"nodes_dns_only_accounts", "UPDATE nodes SET node_type='dns_only' WHERE node_type='static'"},
		{"account_migrations_node_kind", `INSERT INTO account_migrations (account_id, source_node_id, dest_node_id)
			SELECT a.id, a.node_id, n.id FROM accounts a JOIN nodes n ON n.node_type<>a.kind`},
		{"cpanel_migrations_node_kind", "INSERT INTO cpanel_migrations (node_id) SELECT id FROM nodes WHERE node_type='static'"},
	} {
		requireStaticNodesViolation(t, tx, tc.constraint, tc.query)
	}

	mustMigrationExec(t, tx, `
		INSERT INTO nodes (node_type) VALUES ('static');
		INSERT INTO account_migrations (account_id, source_node_id, dest_node_id)
			SELECT a.id, a.node_id, n.id FROM accounts a JOIN nodes n ON n.node_type=a.kind
			WHERE a.kind='static' AND n.id<>a.node_id;`)
	requireStaticNodesViolation(t, tx, "nodes_type_migration", "UPDATE nodes SET node_type='hosting' WHERE id IN (SELECT dest_node_id FROM account_migrations)")
}

func TestStaticNodesMigrationDown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := beginStaticNodesMigrationTx(t)
	functions := func() string {
		t.Helper()
		var result string
		require.NoError(t, tx.QueryRowContext(t.Context(), `
			SELECT string_agg(pg_get_functiondef(oid), '' ORDER BY proname) FROM pg_proc
			WHERE pronamespace = 'static_nodes_test'::regnamespace`).Scan(&result))
		return result
	}
	before := functions()
	runEmbeddedMigration(t, tx, staticNodesUp)
	down, err := MigrationsFS.ReadFile("migrations/000197_static_nodes.down.sql")
	require.NoError(t, err)
	for _, insert := range []string{
		"INSERT INTO nodes (node_type) VALUES ('static')",
		"INSERT INTO plans (kind) VALUES ('static')",
		"INSERT INTO accounts (kind) VALUES ('static')",
	} {
		mustMigrationExec(t, tx, "SAVEPOINT fixture")
		mustMigrationExec(t, tx, insert)
		requireStaticNodesViolation(t, tx, "static_nodes_in_use", string(down))
		mustMigrationExec(t, tx, "ROLLBACK TO SAVEPOINT fixture")
	}
	mustMigrationExec(t, tx, string(down))
	assert.Equal(t, before, functions())
	requireStaticNodesViolation(t, tx, "nodes_node_type_check", "INSERT INTO nodes (node_type) VALUES ('static')")
	mustMigrationExec(t, tx, "INSERT INTO accounts (node_id) SELECT id FROM nodes")
	runEmbeddedMigration(t, tx, staticNodesUp)
}
