package db_test

import (
	"database/sql"
	"io/fs"
	"net/url"
	"os"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/pidginhost/ph-panel/core"
	"github.com/pidginhost/ph-panel/core/internal/db"
)

func TestDetachedJobsUpgradeFromBackupHeartbeatSchema(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL not set")
	}
	conn, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, conn.Close()) })
	require.NoError(t, conn.Ping())
	schema := "jobs_upgrade_" + uuid.NewString()[:8]
	_, err = conn.Exec(`CREATE SCHEMA ` + pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := conn.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`)
		assert.NoError(t, err)
	})
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	query := parsed.Query()
	query.Set("search_path", schema+",public")
	parsed.RawQuery = query.Encode()
	latest, err := fs.Sub(core.MigrationsFS, "migrations")
	require.NoError(t, err)
	entries, err := fs.ReadDir(latest, ".")
	require.NoError(t, err)
	previous := fstest.MapFS{}
	for _, entry := range entries {
		if entry.Name() > "000159_detached_jobs.up.sql" {
			continue
		}
		data, err := fs.ReadFile(latest, entry.Name())
		require.NoError(t, err)
		previous[entry.Name()] = &fstest.MapFile{Data: data}
	}
	// A database that stopped at the backup heartbeat migration must still
	// pick up the account job heartbeats and claims from the next one.
	previous["000159_detached_jobs.up.sql"] = &fstest.MapFile{Data: []byte(`
 ALTER TABLE backups ADD COLUMN heartbeat_at TIMESTAMPTZ NOT NULL DEFAULT NOW();
 CREATE INDEX idx_backups_running_heartbeat ON backups(heartbeat_at) WHERE status IN ('pending', 'running');`)}
	require.NoError(t, db.RunMigrations(parsed.String(), previous))
	require.NoError(t, db.RunMigrations(parsed.String(), latest))
	for _, table := range []string{"backups", "account_migrations", "db_cluster_migrations", "backup_restores"} {
		var exists bool
		require.NoError(t, conn.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 AND column_name = 'heartbeat_at')`, schema, table).Scan(&exists))
		assert.True(t, exists, "%s heartbeat must be present after upgrading", table)
	}
	for _, index := range []string{"idx_account_migrations_one_running", "idx_db_cluster_migrations_one_running", "idx_backup_restores_one_running"} {
		var exists bool
		require.NoError(t, conn.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_indexes WHERE schemaname = $1 AND indexname = $2)`, schema, index).Scan(&exists))
		assert.True(t, exists, "%s must be present after upgrading", index)
	}
}
