//go:build integration

package session

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

func TestRepoCreateRejectsRevokedLogin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	pool := testpostgres.OpenTestPool(t)
	for _, tc := range []struct{ name, change string }{
		{"password reset", `UPDATE email_accounts SET password_hash='changed' WHERE id=$1`},
		{"mailbox login suspended", `UPDATE email_accounts SET login_suspended=true WHERE id=$1`},
		{"domain suspended", `UPDATE domains SET status='suspended' WHERE id=(SELECT domain_id FROM email_accounts WHERE id=$1)`},
		{"account suspended", `UPDATE accounts SET status='suspended' WHERE id=(SELECT account_id FROM email_accounts WHERE id=$1)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			fx := seedEmailAccount(t, pool)
			t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })
			in := revocationCreateInput(fx)
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			_, err = tx.Exec(ctx, tc.change, fx.emailID)
			require.NoError(t, err)
			blocked := make(chan error, 1)
			go func() {
				_, err := NewRepo(pool).Create(ctx, in)
				blocked <- err
			}()
			waitForSessionLock(t, pool, tx.Conn().PgConn().PID())
			require.NoError(t, tx.Commit(ctx))
			require.ErrorIs(t, <-blocked, ErrNotFound)
			var count int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM webmail_session WHERE email_account_id=$1`, fx.emailID).Scan(&count))
			require.Zero(t, count)
		})
	}
}

func TestMailboxRevocationSeesConcurrentSessionInsert(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	pool := testpostgres.OpenTestPool(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	id := uuid.New()
	_, err = tx.Exec(ctx, `SELECT id FROM email_accounts WHERE id=$1 FOR SHARE`, fx.emailID)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `INSERT INTO webmail_session
		(id, email_account_id, owner_email, csrf_token, imap_password_enc, ip, expires_at)
		VALUES ($1, $2, 'user@example.test', 'test-csrf', '\x01'::bytea, '203.0.113.10', $3)`,
		id, fx.emailID, time.Now().Add(time.Hour))
	require.NoError(t, err)
	updated := make(chan error, 1)
	go func() {
		_, err := pool.Exec(ctx, `UPDATE email_accounts SET password_hash='changed' WHERE id=$1`, fx.emailID)
		updated <- err
	}()
	waitForSessionLock(t, pool, tx.Conn().PgConn().PID())
	repo := NewRepo(pool)
	require.NoError(t, tx.Commit(ctx))
	require.NoError(t, <-updated)
	_, err = repo.Get(ctx, id)
	require.ErrorIs(t, err, ErrNotFound)
	live, err := repo.LiveIDs(ctx, []uuid.UUID{id})
	require.NoError(t, err)
	require.Empty(t, live)
}

func TestRolledBackRevocationPreservesLogin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	pool := testpostgres.OpenTestPool(t)
	ctx := t.Context()
	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	_, err = tx.Exec(ctx, `UPDATE email_accounts SET password_hash='changed' WHERE id=$1`, fx.emailID)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback(ctx))
	repo := NewRepo(pool)
	sess, err := repo.Create(ctx, revocationCreateInput(fx))
	require.NoError(t, err)
	_, err = repo.Get(ctx, sess.ID)
	require.NoError(t, err)
}

func revocationCreateInput(fx seedFixture) CreateInput {
	return CreateInput{
		EmailAccountID: fx.emailID, AuthVersion: fx.authVersion,
		OwnerEmail: "user@example.test", CSRFToken: "test-csrf",
		IMAPPasswordEnc: []byte{1}, IP: net.ParseIP("203.0.113.10"),
		ExpiresAt: time.Now().Add(time.Hour),
	}
}

func waitForSessionLock(t *testing.T, pool *pgxpool.Pool, blocker uint32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		var waiting bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting)
		require.NoError(t, err)
		if waiting {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("session write did not wait for the mailbox change")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
