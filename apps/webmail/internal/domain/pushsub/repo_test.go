//go:build integration

package pushsub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

func TestRepo_UpsertCreatesRow(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	rec := makeRecord(fx.emailID, "https://push.example/aaa")
	got, err := repo.Upsert(ctx, rec)
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got.ID == uuid.Nil {
		t.Fatal("upsert returned zero id")
	}
	if got.CreatedAt.IsZero() {
		t.Fatal("created_at not populated")
	}
	if got.LastSeenAt.IsZero() {
		t.Fatal("last_seen_at not populated")
	}
	if got.FailedAt != nil {
		t.Fatalf("failed_at should be nil on fresh row, got %v", got.FailedAt)
	}
}

func TestRepo_UpsertReplacesExistingByEndpoint(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	first := makeRecord(fx.emailID, "https://push.example/dup")
	first.Auth = []byte("aaaaaaaaaaaaaaaa")
	first.KeyID = "old-key"
	a, err := repo.Upsert(ctx, first)
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}

	second := makeRecord(fx.emailID, "https://push.example/dup")
	second.Auth = []byte("bbbbbbbbbbbbbbbb")
	second.KeyID = "new-key"
	second.UserAgent = "Mozilla/5.0 v2"
	// Mark the existing row failed first; the upsert must clear it.
	if err := repo.MarkFailed(ctx, a, time.Now()); err != nil {
		t.Fatalf("mark failed: %v", err)
	}

	b, err := repo.Upsert(ctx, second)
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if b.ID != a.ID {
		t.Fatalf("expected same id on conflict, got old=%s new=%s", a.ID, b.ID)
	}
	stored, err := repo.Get(ctx, b.ID)
	if err != nil {
		t.Fatalf("get refreshed row: %v", err)
	}
	if stored.KeyID != "new-key" || string(stored.Auth) != "bbbbbbbbbbbbbbbb" {
		t.Fatalf("conflict did not refresh stored fields: %+v", stored)
	}
	if stored.UserAgent != "Mozilla/5.0 v2" {
		t.Fatalf("conflict did not refresh stored user_agent: %q", stored.UserAgent)
	}
	if stored.FailedAt != nil {
		t.Fatalf("conflict did not clear stored failed_at: %v", stored.FailedAt)
	}
}

func TestRepo_UpsertAllowsSameEndpointAcrossAccounts(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	left := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, left) })
	right := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, right) })

	const endpoint = "https://push.example/shared-browser"
	leftFirst := makeRecord(left.emailID, endpoint)
	leftFirst.KeyID = "left-old"
	leftRow, err := repo.Upsert(ctx, leftFirst)
	if err != nil {
		t.Fatalf("left first upsert: %v", err)
	}
	rightFirst := makeRecord(right.emailID, endpoint)
	rightFirst.KeyID = "right-key"
	rightRow, err := repo.Upsert(ctx, rightFirst)
	if err != nil {
		t.Fatalf("right upsert with shared endpoint: %v", err)
	}

	leftSecond := makeRecord(left.emailID, endpoint)
	leftSecond.KeyID = "left-new"
	leftSecond.Auth = []byte("cccccccccccccccc")
	leftAgain, err := repo.Upsert(ctx, leftSecond)
	if err != nil {
		t.Fatalf("left second upsert: %v", err)
	}
	if leftAgain.ID != leftRow.ID {
		t.Fatalf("same account should upsert in place: got %s, want %s", leftAgain.ID, leftRow.ID)
	}
	leftRows, err := repo.ListLive(ctx, left.emailID)
	if err != nil {
		t.Fatalf("list left: %v", err)
	}
	if len(leftRows) != 1 {
		t.Fatalf("left account rows: got %d, want 1", len(leftRows))
	}
	if leftRows[0].ID != leftRow.ID || leftRows[0].KeyID != "left-new" || string(leftRows[0].Auth) != "cccccccccccccccc" {
		t.Fatalf("same account did not refresh stored row: %+v", leftRows[0])
	}

	rightRows, err := repo.ListLive(ctx, right.emailID)
	if err != nil {
		t.Fatalf("list right: %v", err)
	}
	if len(rightRows) != 1 {
		t.Fatalf("right account rows: got %d, want 1", len(rightRows))
	}
	if rightRows[0].ID != rightRow.ID || rightRows[0].KeyID != "right-key" {
		t.Fatalf("cross-account shared endpoint was replaced: %+v", rightRows[0])
	}
}

// TestRepo_UpsertRefusesPastAccountCap bounds the fan-out one account
// can create: a new endpoint past MaxSubscriptionsPerAccount live rows is
// refused, refreshing a live one is not, and a failed row cannot be
// revived past the cap.
func TestRepo_UpsertRefusesPastAccountCap(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	var rows []Record
	for i := 0; i < MaxSubscriptionsPerAccount; i++ {
		rec, err := repo.Upsert(ctx, makeRecord(fx.emailID, fmt.Sprintf("https://push.example/cap-%d", i)))
		if err != nil {
			t.Fatalf("upsert %d under the cap: %v", i, err)
		}
		rows = append(rows, rec)
	}
	if _, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/cap-over")); !errors.Is(err, ErrTooManySubscriptions) {
		t.Fatalf("upsert past the cap: got %v, want ErrTooManySubscriptions", err)
	}
	if _, err := repo.Upsert(ctx, makeRecord(fx.emailID, rows[0].Endpoint)); err != nil {
		t.Fatalf("refreshing a live subscription at the cap must succeed: %v", err)
	}

	if err := repo.MarkFailed(ctx, rows[1], time.Now()); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	if _, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/cap-replacement")); err != nil {
		t.Fatalf("a failed row frees a slot: %v", err)
	}
	if _, err := repo.Upsert(ctx, makeRecord(fx.emailID, rows[1].Endpoint)); !errors.Is(err, ErrTooManySubscriptions) {
		t.Fatalf("reviving a failed row past the cap: got %v, want ErrTooManySubscriptions", err)
	}

	other := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, other) })
	if _, err := repo.Upsert(ctx, makeRecord(other.emailID, "https://push.example/cap-over")); err != nil {
		t.Fatalf("the cap is per account: %v", err)
	}
}

func TestRepo_UpsertCapHoldsUnderConcurrency(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	const attempts = MaxSubscriptionsPerAccount + 10
	var wg sync.WaitGroup
	errs := make(chan error, attempts)
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := repo.Upsert(ctx, makeRecord(fx.emailID, fmt.Sprintf("https://push.example/race-%d", i)))
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	var ok, refused int
	for err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, ErrTooManySubscriptions):
			refused++
		default:
			t.Fatalf("unexpected upsert error: %v", err)
		}
	}
	if ok != MaxSubscriptionsPerAccount || refused != attempts-MaxSubscriptionsPerAccount {
		t.Fatalf("concurrent upserts: ok=%d refused=%d, want %d/%d", ok, refused, MaxSubscriptionsPerAccount, attempts-MaxSubscriptionsPerAccount)
	}
	live, err := repo.ListLive(ctx, fx.emailID)
	if err != nil {
		t.Fatalf("list live: %v", err)
	}
	if len(live) != MaxSubscriptionsPerAccount {
		t.Fatalf("live rows: got %d, want %d", len(live), MaxSubscriptionsPerAccount)
	}
}

func TestRepo_MarkFailedDoesNotStaleRenewedSubscription(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	first := makeRecord(fx.emailID, "https://push.example/renew")
	first.Auth = []byte("aaaaaaaaaaaaaaaa")
	first.KeyID = "old-key"
	oldRow, err := repo.Upsert(ctx, first)
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}

	second := makeRecord(fx.emailID, "https://push.example/renew")
	second.Auth = []byte("bbbbbbbbbbbbbbbb")
	second.KeyID = "new-key"
	newRow, err := repo.Upsert(ctx, second)
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if newRow.ID != oldRow.ID {
		t.Fatalf("renew should keep row id: old=%s new=%s", oldRow.ID, newRow.ID)
	}

	if err := repo.MarkFailed(ctx, oldRow, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale mark failed: got %v, want ErrNotFound", err)
	}
	stored, err := repo.Get(ctx, newRow.ID)
	if err != nil {
		t.Fatalf("get renewed row: %v", err)
	}
	if stored.FailedAt != nil {
		t.Fatalf("stale failure marked renewed row failed: %v", stored.FailedAt)
	}
	if stored.KeyID != "new-key" || string(stored.Auth) != "bbbbbbbbbbbbbbbb" {
		t.Fatalf("renewed row lost refreshed fields: %+v", stored)
	}
}

func TestRepo_DeleteIsIdempotent(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	if err := repo.Delete(ctx, fx.emailID, "https://push.example/none"); err != nil {
		t.Fatalf("delete missing: %v", err)
	}

	rec, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/gone"))
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := repo.Delete(ctx, fx.emailID, rec.Endpoint); err != nil {
		t.Fatalf("delete present: %v", err)
	}
	if err := repo.Delete(ctx, fx.emailID, rec.Endpoint); err != nil {
		t.Fatalf("delete repeat: %v", err)
	}
}

func TestRepo_DeleteIsTenantScoped(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	left := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, left) })
	right := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, right) })

	const endpoint = "https://push.example/shared"
	if _, err := repo.Upsert(ctx, makeRecord(left.emailID, endpoint)); err != nil {
		t.Fatalf("left upsert: %v", err)
	}
	if _, err := repo.Upsert(ctx, makeRecord(right.emailID, endpoint)); err != nil {
		t.Fatalf("right upsert: %v", err)
	}

	if err := repo.Delete(ctx, left.emailID, endpoint); err != nil {
		t.Fatalf("delete left: %v", err)
	}
	// Right side must still be present.
	rows, err := repo.ListLive(ctx, right.emailID)
	if err != nil {
		t.Fatalf("list right: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("right side lost its row: %d rows", len(rows))
	}
}

func TestRepo_ListLiveSkipsFailed(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	live, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/live"))
	if err != nil {
		t.Fatalf("upsert live: %v", err)
	}
	dead, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/dead"))
	if err != nil {
		t.Fatalf("upsert dead: %v", err)
	}
	if err := repo.MarkFailed(ctx, dead, time.Now()); err != nil {
		t.Fatalf("mark failed: %v", err)
	}

	rows, err := repo.ListLive(ctx, fx.emailID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != live.ID {
		t.Fatalf("expected only live row, got %+v", rows)
	}
}

func TestRepo_ListLiveUsesPartialLiveIndex(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	if _, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/index-live")); err != nil {
		t.Fatalf("upsert live: %v", err)
	}
	for i := range 50 {
		dead, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/index-dead-"+uuid.NewString()))
		if err != nil {
			t.Fatalf("upsert dead %d: %v", i, err)
		}
		if err := repo.MarkFailed(ctx, dead, time.Now()); err != nil {
			t.Fatalf("mark failed %d: %v", i, err)
		}
	}
	if _, err := pool.Exec(ctx, `ANALYZE webmail_push_subscription`); err != nil {
		t.Fatalf("analyze push subscriptions: %v", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
		t.Fatalf("disable seq scan: %v", err)
	}
	rows, err := tx.Query(ctx, `EXPLAIN (FORMAT TEXT, COSTS OFF) `+listLiveSQL, fx.emailID)
	if err != nil {
		t.Fatalf("explain list live: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan explain row: %v", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate explain rows: %v", err)
	}
	plan := strings.Join(lines, "\n")
	if !strings.Contains(plan, "webmail_push_subscription_account_live_idx") {
		t.Fatalf("ListLive plan did not use live partial index:\n%s", plan)
	}
}

func TestRepo_TouchSeenBumpsTimestamp(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	rec, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/touch"))
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	original := rec.LastSeenAt
	bumped := original.Add(2 * time.Hour)
	if err := repo.TouchSeen(ctx, rec, bumped); err != nil {
		t.Fatalf("touch: %v", err)
	}
	got, err := repo.Get(ctx, rec.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !got.LastSeenAt.Equal(bumped) {
		t.Fatalf("last_seen_at not bumped: got %v, want %v", got.LastSeenAt, bumped)
	}
}

func TestRepo_DeleteFailedOlderThanGarbageCollects(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	live, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/keep"))
	if err != nil {
		t.Fatalf("upsert live: %v", err)
	}
	old, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/old"))
	if err != nil {
		t.Fatalf("upsert old: %v", err)
	}
	failedAt := time.Now().Add(-48 * time.Hour)
	if err := repo.MarkFailed(ctx, old, failedAt); err != nil {
		t.Fatalf("mark failed: %v", err)
	}

	pruned, err := repo.DeleteFailedOlderThan(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("expected 1 pruned row, got %d", pruned)
	}
	if _, err := repo.Get(ctx, old.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old row should be gone, got err=%v", err)
	}
	if _, err := repo.Get(ctx, live.ID); err != nil {
		t.Fatalf("live row should still exist, got err=%v", err)
	}
}

func TestRepo_EmailAccountHardDeleteCascades(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	rec, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/hard-delete"))
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM email_accounts WHERE id=$1`, fx.emailID); err != nil {
		t.Fatalf("delete email account: %v", err)
	}
	if _, err := repo.Get(ctx, rec.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("push subscription should cascade on hard delete, got err=%v", err)
	}
}

func TestRepo_EmailAccountSoftDeleteCleanupRemovesRows(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	rec, err := repo.Upsert(ctx, makeRecord(fx.emailID, "https://push.example/soft-delete"))
	if err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE email_accounts SET status='deleted' WHERE id=$1`, fx.emailID); err != nil {
		t.Fatalf("soft delete email account: %v", err)
	}
	if _, err := repo.Get(ctx, rec.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("push subscription should be removed on soft delete, got err=%v", err)
	}
}

func makeRecord(emailID uuid.UUID, endpoint string) Record {
	return Record{
		EmailAccountID: emailID,
		Endpoint:       endpoint,
		P256DH:         []byte("0123456789012345678901234567890123456789012345678901234567890123A"),
		Auth:           []byte("0123456789abcdef"),
		KeyID:          "test-key-1",
		UserAgent:      "Mozilla/5.0 (test)",
	}
}

// seedFixture mirrors the FK-chain helper used in session/pref/draft
// tests. Kept private here because Go test files are not importable;
// schema knowledge stays in sync with core/migrations/.
type seedFixture struct {
	userID    uuid.UUID
	accountID uuid.UUID
	domainID  uuid.UUID
	emailID   uuid.UUID
}

func seedEmailAccount(t *testing.T, pool *pgxpool.Pool) seedFixture {
	t.Helper()
	ctx := context.Background()
	fx := seedFixture{
		userID:    uuid.New(),
		accountID: uuid.New(),
		domainID:  uuid.New(),
		emailID:   uuid.New(),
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
		INSERT INTO email_accounts (id, account_id, domain_id, local_part, password_hash)
		VALUES ($1, $2, $3, $4, 'x')`,
		fx.emailID, fx.accountID, fx.domainID, "user-"+suffix,
	); err != nil {
		t.Fatalf("seed email_accounts: %v", err)
	}
	return fx
}

func cleanupEmailAccount(t *testing.T, pool *pgxpool.Pool, fx seedFixture) {
	t.Helper()
	ctx := context.Background()
	cleanupExec(t, pool, ctx, "webmail_push_subscription",
		`DELETE FROM webmail_push_subscription WHERE email_account_id=$1`, fx.emailID)
	cleanupExec(t, pool, ctx, "email_accounts",
		`DELETE FROM email_accounts WHERE id=$1`, fx.emailID)
	cleanupExec(t, pool, ctx, "domains", `DELETE FROM domains WHERE id=$1`, fx.domainID)
	cleanupExec(t, pool, ctx, "accounts", `DELETE FROM accounts WHERE id=$1`, fx.accountID)
	cleanupExec(t, pool, ctx, "users", `DELETE FROM users WHERE id=$1`, fx.userID)
}

func cleanupExec(t *testing.T, pool *pgxpool.Pool, ctx context.Context, label string, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, sql, args...); err != nil {
		t.Errorf("cleanup %s: %v", label, err)
	}
}
