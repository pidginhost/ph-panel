package core

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestTOTPSecretRollbackWaitsForConcurrentEnrolment(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("skipping integration test: DATABASE_URL is unset")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	schema := pq.QuoteIdentifier("totp_rollback_" + uuid.NewString())
	_, err = db.ExecContext(ctx, `CREATE SCHEMA `+schema)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		require.NoError(t, err)
	})
	_, err = db.ExecContext(ctx, `CREATE TABLE `+schema+`.users (totp_secret_enc bytea)`)
	require.NoError(t, err)
	writer, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer writer.Rollback() //nolint:errcheck
	_, err = writer.ExecContext(ctx, `INSERT INTO `+schema+`.users VALUES ('sealed')`)
	require.NoError(t, err)

	migration, err := db.Conn(ctx)
	require.NoError(t, err)
	defer migration.Close() //nolint:errcheck
	_, err = migration.ExecContext(ctx, `SET search_path TO `+schema)
	require.NoError(t, err)
	var pid int
	require.NoError(t, migration.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	script, err := MigrationsFS.ReadFile("migrations/000165_users_totp_secret_enc.down.sql")
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := migration.ExecContext(ctx, string(script))
		done <- err
	}()
	// The migration must wait for the uncommitted enrolment before deciding
	// whether it is safe to drop the column.
	require.Eventually(t, func() bool {
		var waiting bool
		err := db.QueryRowContext(ctx, `SELECT wait_event_type = 'Lock' FROM pg_stat_activity WHERE pid=$1`, pid).Scan(&waiting)
		return err == nil && waiting
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, writer.Commit())
	err = <-done
	require.ErrorContains(t, err, "holds sealed TOTP secrets")
	var retained []byte
	require.NoError(t, db.QueryRowContext(ctx, `SELECT totp_secret_enc FROM `+schema+`.users`).Scan(&retained))
	require.Equal(t, []byte("sealed"), retained)

	_, err = db.ExecContext(ctx, `DELETE FROM `+schema+`.users`)
	require.NoError(t, err)
	_, err = migration.ExecContext(ctx, string(script))
	require.NoError(t, err, "rollback must succeed once no sealed enrolments remain")
	var columns int
	require.NoError(t, migration.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema=current_schema() AND table_name='users' AND column_name='totp_secret_enc'`).Scan(&columns))
	require.Zero(t, columns)
}
