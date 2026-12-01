package core

import (
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestRuntimeSocketPathRollbackRestoresUnixSockets(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	tx := openSchemaTestTx(t)
	schema := pq.QuoteIdentifier("runtime_socket_" + uuid.NewString())
	mustMigrationExec(t, tx, `CREATE SCHEMA `+schema)
	mustMigrationExec(t, tx, `SET LOCAL search_path TO `+schema)

	runMigration := func(path string) {
		t.Helper()
		script, err := MigrationsFS.ReadFile(path)
		require.NoError(t, err)
		mustMigrationExec(t, tx, string(script))
	}
	runMigration("migrations/000058_runtimes.up.sql")
	mustMigrationExec(t, tx, `INSERT INTO runtimes (name, version, socket_type, socket_path)
		VALUES ('php', '8.4', 'unix', '{{.SocketDir}}/{{.Username}}.sock'),
		       ('static', '1', 'none', '')`)
	runMigration("migrations/000167_drop_runtime_socket_path.up.sql")
	var columns int
	require.NoError(t, tx.QueryRowContext(t.Context(), `SELECT count(*) FROM information_schema.columns
		WHERE table_schema=current_schema() AND table_name='runtimes' AND column_name='socket_path'`).Scan(&columns))
	require.Zero(t, columns)

	// Rows created after the upgrade also need a usable path when the old
	// panel resumes sending the stored value verbatim to agents.
	mustMigrationExec(t, tx, `INSERT INTO runtimes (name, version, socket_type)
		VALUES ('php', '8.5', 'unix'), ('static', '2', 'none')`)
	runMigration("migrations/000167_drop_runtime_socket_path.down.sql")
	for _, tt := range []struct {
		name, version, socketType, path string
	}{
		{"php", "8.4", "unix", "{{.SocketDir}}/{{.Username}}.sock"},
		{"php", "8.5", "unix", "{{.SocketDir}}/{{.Username}}.sock"},
		{"static", "1", "none", ""},
		{"static", "2", "none", ""},
	} {
		t.Run(tt.name+"/"+tt.version, func(t *testing.T) {
			var socketType, path string
			require.NoError(t, tx.QueryRowContext(t.Context(),
				`SELECT socket_type, socket_path FROM runtimes WHERE name=$1 AND version=$2`,
				tt.name, tt.version).Scan(&socketType, &path))
			require.Equal(t, tt.socketType, socketType)
			require.Equal(t, tt.path, path)
		})
	}
}
