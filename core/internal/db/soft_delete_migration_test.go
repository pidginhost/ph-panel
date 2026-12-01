package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestSoftDeleteMigrationRollbackPreservesUniqueness(t *testing.T) {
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
	up, err := os.ReadFile("../../migrations/000164_soft_delete_partial_unique.up.sql")
	require.NoError(t, err)
	down, err := os.ReadFile("../../migrations/000164_soft_delete_partial_unique.down.sql")
	require.NoError(t, err)
	for _, tc := range []struct{ table, name string }{{"email_accounts", "local_part"}, {"subdomains", "prefix"}} {
		t.Run(tc.table, func(t *testing.T) {
			conn, err := db.Conn(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, conn.Close()) })
			// Temporary tables isolate both directions of the real migration
			// from other integration tests using the migrated database.
			_, err = conn.ExecContext(t.Context(), `
				CREATE TEMP TABLE email_accounts (domain_id int, local_part text, status text NOT NULL,
					CONSTRAINT email_accounts_domain_id_local_part_key UNIQUE (domain_id, local_part));
				CREATE TEMP TABLE subdomains (domain_id int, prefix text, status text NOT NULL,
					CONSTRAINT subdomains_domain_id_prefix_key UNIQUE (domain_id, prefix));`)
			require.NoError(t, err)
			t.Cleanup(func() {
				_, err := conn.ExecContext(context.Background(), `DROP TABLE pg_temp.email_accounts, pg_temp.subdomains`)
				require.NoError(t, err)
			})
			_, err = conn.ExecContext(t.Context(), string(up))
			require.NoError(t, err)
			insert := fmt.Sprintf(`INSERT INTO %s (domain_id, %s, status) VALUES (1, 'alice', $1)`, tc.table, tc.name)
			_, err = conn.ExecContext(t.Context(), insert, "deleted")
			require.NoError(t, err)
			_, err = conn.ExecContext(t.Context(), insert, "active")
			require.NoError(t, err)
			assertDuplicate := func(status string) {
				t.Helper()
				_, err := conn.ExecContext(t.Context(), insert, status)
				var pgErr *pq.Error
				require.ErrorAs(t, err, &pgErr)
				require.Equal(t, "23505", string(pgErr.Code))
			}
			assertDuplicate("active")
			assertDuplicate("suspended")
			_, err = conn.ExecContext(t.Context(), string(down))
			var pgErr *pq.Error
			require.ErrorAs(t, err, &pgErr, "rollback must refuse to delete history to restore the old constraints")
			require.Equal(t, "23505", string(pgErr.Code))
			for _, table := range []string{"email_accounts", "subdomains"} {
				var partial bool
				err = conn.QueryRowContext(t.Context(), `SELECT indisunique AND indpred IS NOT NULL
					FROM pg_index WHERE indrelid=$1::regclass`, "pg_temp."+table).Scan(&partial)
				require.NoError(t, err)
				require.True(t, partial, "failed rollback must preserve both partial indexes")
			}
			var count int
			err = conn.QueryRowContext(t.Context(), fmt.Sprintf(`SELECT count(*) FROM %s`, tc.table)).Scan(&count)
			require.NoError(t, err)
			require.Equal(t, 2, count, "failed rollback must preserve both rows")
			assertDuplicate("active")
			_, err = conn.ExecContext(t.Context(), fmt.Sprintf(`DELETE FROM %s WHERE status='deleted'`, tc.table))
			require.NoError(t, err)
			_, err = conn.ExecContext(t.Context(), string(down))
			require.NoError(t, err)
			assertDuplicate("deleted")
		})
	}
}
