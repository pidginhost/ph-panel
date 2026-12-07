package repo_test

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coredb "github.com/pidginhost/ph-panel/core/internal/db"
)

// TestClusterDeletionMigrationUpDownUp applies every migration to an
// empty database, rolls 000190 back and applies it again, and checks
// that a recorded deletion is immutable and has no foreign keys.
func TestClusterDeletionMigrationUpDownUp(t *testing.T) {
	admin := tsigDB(t)
	name := "phpanel_b6mig_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	_, err := admin.Exec(`CREATE DATABASE ` + name)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`) })
	base := os.Getenv("DATABASE_URL")
	if base == "" {
		base = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	u, err := url.Parse(base)
	require.NoError(t, err)
	u.Path = "/" + name
	dir := filepath.Join("..", "..", "migrations")
	require.NoError(t, coredb.RunMigrations(u.String(), os.DirFS(dir)))
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	exists := func() bool {
		var ok bool
		require.NoError(t, db.QueryRow(`SELECT to_regclass('dns_cluster_tombstones') IS NOT NULL`).Scan(&ok))
		return ok
	}
	run := func(file string) {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(dir, file))
		require.NoError(t, err)
		_, err = db.Exec(string(body))
		require.NoError(t, err, file)
	}
	require.True(t, exists())
	run("000190_dns_cluster_tombstones.down.sql")
	require.False(t, exists())
	run("000190_dns_cluster_tombstones.up.sql")
	require.True(t, exists())

	var fks int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_constraint
		WHERE conrelid = 'dns_cluster_tombstones'::regclass AND contype = 'f'`).Scan(&fks))
	assert.Zero(t, fks, "no cascade can remove a pending deletion")

	deletion, node := uuid.New(), uuid.New()
	_, err = db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, 'gone.example.com', $2, $3, true, false, 'pending')`, deletion, node, uuid.New())
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE dns_cluster_tombstones SET zone = 'other.example.com' WHERE deletion_id = $1`, deletion)
	require.Error(t, err, "what was deleted never changes")
	_, err = db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NOW() WHERE deletion_id = $1`, deletion)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE dns_cluster_tombstones SET acked_at = NULL WHERE deletion_id = $1`, deletion)
	require.Error(t, err, "an acknowledgement is final")
	_, err = db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, 'gone.example.com', $2, $3, false, false, 'none')`, deletion, node, uuid.New())
	require.Error(t, err, "one row per deletion and node")
}
