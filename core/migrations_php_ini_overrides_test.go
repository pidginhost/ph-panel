package core

import (
	"database/sql"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	_ "github.com/lib/pq"
)

const dropInvalidPHPIniOverrides = "migrations/000166_drop_invalid_php_ini_overrides.up.sql"

// openSchemaTestTx opens a transaction on the migrated test database. The
// test's writes, and the migration it replays, roll back with it.
func openSchemaTestTx(t *testing.T) *sql.Tx {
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
		t.Fatalf("begin test transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

// Overrides stored before the panel checked their syntax reach the php-fpm
// pool file verbatim. The migration keeps every override the agent accepts
// and drops the rest, so a value planted earlier cannot inject a pool
// directive after the upgrade.
func TestDropInvalidPHPIniOverridesMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openSchemaTestTx(t)

	mustMigrationExec(t, tx, `
		INSERT INTO users (id, email, username, password_hash, role)
		VALUES ('20000000-0000-0000-0000-000000000001', 'ini-mig@example.test', 'ini-mig-test', 'x', 'account')`)

	accounts := map[string]struct {
		stored map[string]string
		want   map[string]string
	}{
		"20000000-0000-0000-0000-00000000000a": {
			stored: map[string]string{
				"memory_limit": "256M", "post_max_size": "64m", "upload_max_filesize": "1048576",
				"max_execution_time": "30", "error_reporting": "-1", "session.gc_maxlifetime": "+1440",
				"display_errors": "Off", "date.timezone": "America/Argentina/Buenos_Aires",
			},
			want: map[string]string{
				"memory_limit": "256M", "post_max_size": "64m", "upload_max_filesize": "1048576",
				"max_execution_time": "30", "error_reporting": "-1", "session.gc_maxlifetime": "+1440",
				"display_errors": "Off", "date.timezone": "America/Argentina/Buenos_Aires",
			},
		},
		"20000000-0000-0000-0000-00000000000b": {
			stored: map[string]string{
				"date.timezone":  "UTC\nlisten = /run/phpanel/victim.sock",
				"memory_limit":   "256M ; x",
				"max_input_vars": "1000\n",
				"display_errors": "yes",
				"open_basedir":   "/",
				"post_max_size":  "32M",
			},
			want: map[string]string{"post_max_size": "32M"},
		},
		"20000000-0000-0000-0000-00000000000c": {
			stored: map[string]string{"date.timezone": "[www]", "max_file_uploads": "${X}"},
			want:   map[string]string{},
		},
		"20000000-0000-0000-0000-00000000000d": {
			stored: map[string]string{
				"memory_limit":       strings.Repeat("0", 128) + "1",
				"max_input_time":     strings.Repeat("0", 128) + "1",
				"date.timezone":      strings.Repeat("A", 129),
				"post_max_size":      strings.Repeat("0", 127) + "1",
				"max_execution_time": strings.Repeat("0", 127) + "1",
			},
			want: map[string]string{
				"post_max_size":      strings.Repeat("0", 127) + "1",
				"max_execution_time": strings.Repeat("0", 127) + "1",
			},
		},
	}
	for id, acct := range accounts {
		raw, err := json.Marshal(acct.stored)
		if err != nil {
			t.Fatal(err)
		}
		mustMigrationExec(t, tx, `
			INSERT INTO accounts (id, user_id, reseller_id, php_ini_overrides)
			VALUES ($1, '20000000-0000-0000-0000-000000000001', '20000000-0000-0000-0000-000000000001', $2)`,
			id, string(raw))
	}

	assertOverrides := func() {
		t.Helper()
		for id, acct := range accounts {
			var raw []byte
			if err := tx.QueryRowContext(t.Context(), `SELECT php_ini_overrides FROM accounts WHERE id = $1`, id).Scan(&raw); err != nil {
				t.Fatalf("read %s: %v", id, err)
			}
			got := map[string]string{}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("decode %s: %v", id, err)
			}
			if !reflect.DeepEqual(got, acct.want) {
				t.Errorf("account %s: overrides after migration = %v, want %v", id, got, acct.want)
			}
		}
	}

	runEmbeddedMigration(t, tx, dropInvalidPHPIniOverrides)
	assertOverrides()

	// A second run changes nothing.
	runEmbeddedMigration(t, tx, dropInvalidPHPIniOverrides)
	assertOverrides()

	// Rollback must not restore the unsafe values.
	runEmbeddedMigration(t, tx, "migrations/000166_drop_invalid_php_ini_overrides.down.sql")
	assertOverrides()
}
