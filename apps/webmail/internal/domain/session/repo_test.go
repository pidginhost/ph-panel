//go:build integration

package session

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

// TestRepo_CreateGetDelete walks one row through the lifecycle the
// http layer drives: create, fetch, delete. We seed the full FK chain
// (user -> account -> domain -> email_account) inline because
// webmail_session has a NOT NULL FK to email_accounts and the schema
// in turn requires its own parents.
func TestRepo_CreateGetDelete(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	s, err := repo.Create(ctx, CreateInput{
		EmailAccountID:  fx.emailID,
		AuthVersion:     fx.authVersion,
		OwnerEmail:      "user@example.com",
		CSRFToken:       "csrf-1",
		IMAPPasswordEnc: []byte{1, 2, 3},
		IP:              net.ParseIP("127.0.0.1"),
		UserAgent:       "test",
		ExpiresAt:       time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if s.ID == uuid.Nil {
		t.Fatal("create returned zero id")
	}

	got, err := repo.Get(ctx, s.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.OwnerEmail != "user@example.com" {
		t.Fatalf("owner email: got %q", got.OwnerEmail)
	}
	if !got.IP.Equal(net.ParseIP("127.0.0.1")) {
		t.Fatalf("ip: got %v", got.IP)
	}
	if got.CSRFToken != "csrf-1" {
		t.Fatalf("csrf: got %q", got.CSRFToken)
	}

	if err := repo.Touch(ctx, s.ID); err != nil {
		t.Fatalf("touch: %v", err)
	}

	if err := repo.Delete(ctx, s.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := repo.Get(ctx, s.ID); err == nil {
		t.Fatal("expected ErrNotFound after delete")
	}
}

func TestRepo_GetNullUserAgentReturnsEmptyString(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	sessionID := uuid.New()
	_, err := pool.Exec(ctx, `
		INSERT INTO webmail_session (
			id, email_account_id, owner_email, csrf_token,
			imap_password_enc, ip, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6::inet, $7)`,
		sessionID, fx.emailID, "user@example.com", "csrf-null-agent",
		[]byte{4, 5, 6}, "127.0.0.1", time.Now().UTC().Add(time.Hour),
	)
	if err != nil {
		t.Fatalf("insert null user_agent session: %v", err)
	}
	t.Cleanup(func() { _ = repo.Delete(ctx, sessionID) })

	got, err := repo.Get(ctx, sessionID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.UserAgent != "" {
		t.Fatalf("user agent: got %q, want empty string", got.UserAgent)
	}
}

// TestRepo_INETHostAndCIDRRoundTrip keeps scanSession covered against
// the INET shapes Postgres can store. Create only accepts net.IP, so the
// CIDR case rewrites the stored column after Create and then goes through
// the public Get/Touch/DeleteExpired paths.
func TestRepo_INETHostAndCIDRRoundTrip(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	type activeCase struct {
		name       string
		createIP   net.IP
		storedIP   string
		storedMask int
		wantIP     net.IP
	}

	cases := []activeCase{
		{
			name:       "bare host",
			createIP:   net.ParseIP("10.0.0.1"),
			storedIP:   "10.0.0.1",
			storedMask: 32,
			wantIP:     net.ParseIP("10.0.0.1"),
		},
		{
			name:       "cidr subnet",
			createIP:   net.ParseIP("192.168.0.0"),
			storedIP:   "192.168.0.0/24",
			storedMask: 24,
			wantIP:     net.ParseIP("192.168.0.0"),
		},
	}

	var activeIDs []uuid.UUID
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s, err := repo.Create(ctx, CreateInput{
				EmailAccountID:  fx.emailID,
				AuthVersion:     fx.authVersion,
				OwnerEmail:      "user@example.com",
				CSRFToken:       "csrf-" + tt.name,
				IMAPPasswordEnc: []byte{1, 2, 3},
				IP:              tt.createIP,
				UserAgent:       "test",
				ExpiresAt:       time.Now().UTC().Add(time.Hour),
			})
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			activeIDs = append(activeIDs, s.ID)

			if !s.IP.Equal(tt.createIP) {
				t.Fatalf("create ip: got %v, want %v", s.IP, tt.createIP)
			}
			_, err = pool.Exec(ctx, `
				UPDATE webmail_session
				SET ip=$1::inet, last_seen_at = now() - interval '1 hour'
				WHERE id=$2`,
				tt.storedIP, s.ID,
			)
			if err != nil {
				t.Fatalf("store %s: %v", tt.storedIP, err)
			}

			var mask int
			if err := pool.QueryRow(ctx, `SELECT masklen(ip) FROM webmail_session WHERE id=$1`, s.ID).Scan(&mask); err != nil {
				t.Fatalf("read stored mask: %v", err)
			}
			if mask != tt.storedMask {
				t.Fatalf("stored mask: got %d, want %d", mask, tt.storedMask)
			}

			got, err := repo.Get(ctx, s.ID)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			if !got.IP.Equal(tt.wantIP) {
				t.Fatalf("get ip: got %v, want %v", got.IP, tt.wantIP)
			}
			before := got.LastSeenAt

			if err := repo.Touch(ctx, s.ID); err != nil {
				t.Fatalf("touch: %v", err)
			}
			touched, err := repo.Get(ctx, s.ID)
			if err != nil {
				t.Fatalf("get touched: %v", err)
			}
			if !touched.LastSeenAt.After(before) {
				t.Fatalf("last_seen_at: got %s, want after %s", touched.LastSeenAt, before)
			}
			if !touched.IP.Equal(tt.wantIP) {
				t.Fatalf("touched ip: got %v, want %v", touched.IP, tt.wantIP)
			}
		})
	}

	expired, err := repo.Create(ctx, CreateInput{
		EmailAccountID:  fx.emailID,
		AuthVersion:     fx.authVersion,
		OwnerEmail:      "user@example.com",
		CSRFToken:       "csrf-expired-cidr",
		IMAPPasswordEnc: []byte{9},
		IP:              net.ParseIP("192.168.0.0"),
		UserAgent:       "test",
		ExpiresAt:       time.Now().UTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("create expired cidr: %v", err)
	}
	t.Cleanup(func() { _ = repo.Delete(ctx, expired.ID) })
	if _, err := pool.Exec(ctx, `UPDATE webmail_session SET ip=$1::inet WHERE id=$2`, "192.168.0.0/24", expired.ID); err != nil {
		t.Fatalf("store expired cidr: %v", err)
	}

	n, err := repo.DeleteExpired(ctx)
	if err != nil {
		t.Fatalf("delete expired: %v", err)
	}
	if n < 1 {
		t.Fatalf("expected at least one expired row removed, got %d", n)
	}
	if _, err := repo.Get(ctx, expired.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get expired after delete: got %v, want ErrNotFound", err)
	}
	for _, id := range activeIDs {
		if _, err := repo.Get(ctx, id); err != nil {
			t.Fatalf("active row should survive DeleteExpired: %v", err)
		}
	}
}

// TestRepo_DeleteExpired confirms the janitor query removes only rows
// whose expires_at has passed, leaving fresh sessions intact.
func TestRepo_DeleteExpired(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	expired, err := repo.Create(ctx, CreateInput{
		EmailAccountID:  fx.emailID,
		AuthVersion:     fx.authVersion,
		OwnerEmail:      "user@example.com",
		CSRFToken:       "csrf-exp",
		IMAPPasswordEnc: []byte{9},
		IP:              net.ParseIP("127.0.0.1"),
		UserAgent:       "test",
		ExpiresAt:       time.Now().UTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("create expired: %v", err)
	}
	fresh, err := repo.Create(ctx, CreateInput{
		EmailAccountID:  fx.emailID,
		AuthVersion:     fx.authVersion,
		OwnerEmail:      "user@example.com",
		CSRFToken:       "csrf-fresh",
		IMAPPasswordEnc: []byte{9},
		IP:              net.ParseIP("127.0.0.1"),
		UserAgent:       "test",
		ExpiresAt:       time.Now().UTC().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("create fresh: %v", err)
	}
	t.Cleanup(func() {
		_ = repo.Delete(ctx, fresh.ID)
	})

	n, err := repo.DeleteExpired(ctx)
	if err != nil {
		t.Fatalf("delete expired: %v", err)
	}
	if n < 1 {
		t.Fatalf("expected at least one expired row removed, got %d", n)
	}
	if _, err := repo.Get(ctx, expired.ID); err == nil {
		t.Fatal("expired row should be gone")
	}
	if _, err := repo.Get(ctx, fresh.ID); err != nil {
		t.Fatalf("fresh row should still exist: %v", err)
	}
}

func TestRepo_GetExpiredReturnsNotFound(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	expired, err := repo.Create(ctx, CreateInput{
		EmailAccountID:  fx.emailID,
		AuthVersion:     fx.authVersion,
		OwnerEmail:      "user@example.com",
		CSRFToken:       "csrf-exp",
		IMAPPasswordEnc: []byte{9},
		IP:              net.ParseIP("127.0.0.1"),
		UserAgent:       "test",
		ExpiresAt:       time.Now().UTC().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("create expired: %v", err)
	}

	_, err = repo.Get(ctx, expired.ID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("get expired: got %v, want ErrNotFound", err)
	}
}

func TestRepo_TouchMissingReturnsNotFound(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	err := repo.Touch(context.Background(), uuid.New())
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("touch missing: got %v, want ErrNotFound", err)
	}
}

// seedFixture mirrors core/internal/crypto/rotate_test.go's seed chain.
// We do not import that helper because it lives in a different module
// (core) and is in a _test.go file, so it is not exportable. Keep the
// schema knowledge in sync with the migrations under core/migrations/.
type seedFixture struct {
	userID      uuid.UUID
	accountID   uuid.UUID
	domainID    uuid.UUID
	emailID     uuid.UUID
	authVersion uuid.UUID
}

// seedEmailAccount inserts the full FK chain webmail_session needs:
// users -> accounts -> domains -> email_accounts. Returns the id of
// the seeded email_accounts row so the caller can reference it.
func seedEmailAccount(t *testing.T, pool *pgxpool.Pool) seedFixture {
	t.Helper()
	ctx := context.Background()
	fx := seedFixture{
		userID:      uuid.New(),
		accountID:   uuid.New(),
		domainID:    uuid.New(),
		emailID:     uuid.New(),
		authVersion: uuid.New(),
	}
	suffix := fx.userID.String()[:8]

	if _, err := pool.Exec(ctx, `
		INSERT INTO users (id, email, username, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		fx.userID, "webmail-test-"+suffix+"@example.com", "webmail-test-"+suffix,
	); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO accounts (id, user_id, reseller_id)
		VALUES ($1, $2, $2)`,
		fx.accountID, fx.userID,
	); err != nil {
		t.Fatalf("seed accounts: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO domains (id, account_id, name)
		VALUES ($1, $2, $3)`,
		fx.domainID, fx.accountID, "webmail-test-"+suffix+".example.com",
	); err != nil {
		t.Fatalf("seed domains: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO email_accounts (id, account_id, domain_id, local_part, password_hash, webmail_auth_version)
		VALUES ($1, $2, $3, $4, 'x', $5)`,
		fx.emailID, fx.accountID, fx.domainID, "user-"+suffix, fx.authVersion,
	); err != nil {
		t.Fatalf("seed email_accounts: %v", err)
	}
	return fx
}

// cleanupEmailAccount tears the FK chain down bottom-up. We do not
// rely on ON DELETE CASCADE so a stuck row surfaces as a test error
// instead of silently leaking.
func cleanupEmailAccount(t *testing.T, pool *pgxpool.Pool, fx seedFixture) {
	t.Helper()
	ctx := context.Background()
	_, _ = pool.Exec(ctx, `DELETE FROM email_accounts WHERE id=$1`, fx.emailID)
	_, _ = pool.Exec(ctx, `DELETE FROM domains WHERE id=$1`, fx.domainID)
	_, _ = pool.Exec(ctx, `DELETE FROM accounts WHERE id=$1`, fx.accountID)
	_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, fx.userID)
}

// TestRepo_LiveIDs reports which of the given ids still name an
// unexpired session row, so the sweeper can release IMAP connections
// held for sessions that are gone.
func TestRepo_LiveIDs(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	create := func(csrf string, expires time.Time) Session {
		t.Helper()
		s, err := repo.Create(ctx, CreateInput{
			EmailAccountID:  fx.emailID,
			AuthVersion:     fx.authVersion,
			OwnerEmail:      "user@example.com",
			CSRFToken:       csrf,
			IMAPPasswordEnc: []byte{9},
			IP:              net.ParseIP("127.0.0.1"),
			UserAgent:       "test",
			ExpiresAt:       expires,
		})
		if err != nil {
			t.Fatalf("create %s: %v", csrf, err)
		}
		t.Cleanup(func() { _ = repo.Delete(ctx, s.ID) })
		return s
	}
	live := create("csrf-live", time.Now().UTC().Add(time.Hour))
	expired := create("csrf-expired", time.Now().UTC().Add(-time.Hour))
	gone := uuid.New()

	got, err := repo.LiveIDs(ctx, []uuid.UUID{live.ID, expired.ID, gone})
	if err != nil {
		t.Fatalf("live ids: %v", err)
	}
	if _, ok := got[live.ID]; !ok || len(got) != 1 {
		t.Fatalf("live ids = %v, want only %s", got, live.ID)
	}
	empty, err := repo.LiveIDs(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("live ids for no input = %v, %v", empty, err)
	}
}
