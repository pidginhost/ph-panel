package core

import (
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/lib/pq"
)

const whitelabelHostnameMigration = "migrations/000155_whitelabel_client_hostname_unique.up.sql"

// openWhitelabelMigrationTx shadows users and whitelabel_settings with
// temporary tables in the shape they had before the migration, inside a
// transaction that is rolled back, so the test never touches real rows.
func openWhitelabelMigrationTx(t *testing.T) *sql.Tx {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Skipf("postgres not available: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.PingContext(t.Context()); err != nil {
		t.Skipf("postgres not available: %v", err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("begin migration test transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	mustMigrationExec(t, tx, `
		CREATE TEMP TABLE users (
			id uuid PRIMARY KEY,
			role text NOT NULL
		);
		CREATE TEMP TABLE whitelabel_settings (
			id uuid PRIMARY KEY,
			user_id uuid NOT NULL UNIQUE REFERENCES users(id) ON DELETE CASCADE,
			client_hostname text NOT NULL DEFAULT '',
			created_at timestamptz NOT NULL DEFAULT now()
		);
		CREATE UNIQUE INDEX idx_whitelabel_hostname ON whitelabel_settings (client_hostname) WHERE client_hostname != ''`)
	return tx
}

func clientHostnameOf(t *testing.T, tx *sql.Tx, id string) string {
	t.Helper()
	var host string
	if err := tx.QueryRowContext(t.Context(), `SELECT client_hostname FROM whitelabel_settings WHERE id = $1`, id).Scan(&host); err != nil {
		t.Fatalf("load whitelabel row %s: %v", id, err)
	}
	return host
}

func TestWhitelabelHostnameMigrationNormalizesAndDeduplicates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openWhitelabelMigrationTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, role) VALUES
			('00000000-0000-0000-0000-000000000001', 'owner'),
			('00000000-0000-0000-0000-000000000002', 'reseller'),
			('00000000-0000-0000-0000-000000000003', 'reseller'),
			('00000000-0000-0000-0000-000000000004', 'reseller'),
			('00000000-0000-0000-0000-000000000005', 'reseller'),
			('00000000-0000-0000-0000-000000000006', 'account');
		INSERT INTO whitelabel_settings (id, user_id, client_hostname, created_at) VALUES
			-- A reseller claimed the name first, the owner later in another case.
			('10000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', 'Shared.Example.Test', now()),
			('10000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000002', 'shared.example.test.', now() - interval '1 day'),
			-- Two resellers differ only by case: the older claim wins.
			('10000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000003', 'BRAND.example.test', now() - interval '2 days'),
			('10000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000004', 'brand.example.test', now() - interval '1 day'),
			-- A lone claim is only normalized.
			('10000000-0000-0000-0000-000000000005', '00000000-0000-0000-0000-000000000005', '  Solo.Example.Test.  ', now()),
			-- Tenants never owned whitelabel settings; the claim is dropped.
			('10000000-0000-0000-0000-000000000006', '00000000-0000-0000-0000-000000000006', 'tenant.example.test', now())`)

	runEmbeddedMigration(t, tx, whitelabelHostnameMigration)

	for id, want := range map[string]string{
		"10000000-0000-0000-0000-000000000001": "shared.example.test",
		"10000000-0000-0000-0000-000000000002": "",
		"10000000-0000-0000-0000-000000000003": "brand.example.test",
		"10000000-0000-0000-0000-000000000004": "",
		"10000000-0000-0000-0000-000000000005": "solo.example.test",
		"10000000-0000-0000-0000-000000000006": "",
	} {
		if got := clientHostnameOf(t, tx, id); got != want {
			t.Errorf("row %s client_hostname = %q, want %q", id, got, want)
		}
	}

	// The new index refuses the same name in another case, and still lets
	// any number of rows have no name at all.
	mustMigrationExec(t, tx, `SAVEPOINT dup`)
	_, err := tx.ExecContext(t.Context(),
		`UPDATE whitelabel_settings SET client_hostname = 'SOLO.example.test' WHERE id = '10000000-0000-0000-0000-000000000004'`)
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) || pqErr.Code != "23505" || pqErr.Constraint != "idx_whitelabel_client_hostname_lower" {
		t.Fatalf("case-insensitive duplicate: err = %v, want unique violation on idx_whitelabel_client_hostname_lower", err)
	}
	mustMigrationExec(t, tx, `ROLLBACK TO SAVEPOINT dup`)
	assertMigrationCount(t, tx, `SELECT count(*) FROM whitelabel_settings WHERE client_hostname = ''`, 3)
}

func TestWhitelabelHostnameMigrationDownRestoresExactIndex(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openWhitelabelMigrationTx(t)
	runEmbeddedMigration(t, tx, whitelabelHostnameMigration)
	runEmbeddedMigration(t, tx, "migrations/000155_whitelabel_client_hostname_unique.down.sql")

	assertMigrationCount(t, tx, `SELECT count(*) FROM pg_indexes
		WHERE schemaname LIKE 'pg_temp%' AND indexname = 'idx_whitelabel_hostname'`, 1)
	assertMigrationCount(t, tx, `SELECT count(*) FROM pg_indexes
		WHERE schemaname LIKE 'pg_temp%' AND indexname = 'idx_whitelabel_client_hostname_lower'`, 0)
}
