package db

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNonFiniteUsageMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	up, err := os.ReadFile("../../migrations/000213_clear_non_finite_usage.up.sql")
	require.NoError(t, err)
	down, err := os.ReadFile("../../migrations/000213_clear_non_finite_usage.down.sql")
	require.NoError(t, err)

	conn, err := db.Conn(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	// Temporary tables keep the migration away from other tests' rows.
	_, err = conn.ExecContext(t.Context(), `
		CREATE TEMP TABLE node_health (cpu_pct float8, mem_pct float8, disk_pct float8);
		CREATE TEMP TABLE accounts (cpu_pct_5min float8 NOT NULL);
		INSERT INTO node_health VALUES ('NaN', 'Infinity', 7.5), (1, 2, '-Infinity');
		INSERT INTO accounts VALUES ('NaN'), (250.5);`)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := conn.ExecContext(context.Background(), `DROP TABLE pg_temp.node_health, pg_temp.accounts`)
		require.NoError(t, err)
	})
	_, err = conn.ExecContext(t.Context(), string(up))
	require.NoError(t, err)
	_, err = conn.ExecContext(t.Context(), string(down))
	require.NoError(t, err)

	var health, usage string
	require.NoError(t, conn.QueryRowContext(t.Context(),
		`SELECT json_agg(h ORDER BY disk_pct)::text FROM node_health h`).Scan(&health))
	require.JSONEq(t, `[{"cpu_pct":null,"mem_pct":null,"disk_pct":7.5},{"cpu_pct":1,"mem_pct":2,"disk_pct":null}]`, health)
	require.NoError(t, conn.QueryRowContext(t.Context(),
		`SELECT json_agg(cpu_pct_5min ORDER BY cpu_pct_5min)::text FROM accounts`).Scan(&usage))
	require.JSONEq(t, `[0, 250.5]`, usage)
}
