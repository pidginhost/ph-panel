//go:build integration

package pref

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

// TestRepo_SetThenGetAll round-trips two scalar JSON prefs and asserts both
// nil and empty key lists mean "get every preference".
func TestRepo_SetThenGetAll(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	if err := repo.Set(ctx, fx.emailID, "user@example.com", map[string]json.RawMessage{
		"display.density": json.RawMessage(`"compact"`),
		"keyboard.j":      json.RawMessage(`"next"`),
	}); err != nil {
		t.Fatalf("set: %v", err)
	}

	got, err := repo.Get(ctx, fx.emailID, nil)
	if err != nil {
		t.Fatalf("get all: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len: got %d, want 2 (%v)", len(got), got)
	}
	if string(got["display.density"]) != `"compact"` {
		t.Fatalf("display.density: %s", got["display.density"])
	}
	if string(got["keyboard.j"]) != `"next"` {
		t.Fatalf("keyboard.j: %s", got["keyboard.j"])
	}

	got, err = repo.Get(ctx, fx.emailID, []string{})
	if err != nil {
		t.Fatalf("get empty key list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("empty key list len: got %d, want 2 (%v)", len(got), got)
	}
}

// TestRepo_GetSubset confirms the $2::text[] = ANY filter limits the
// returned rows when keys is non-empty, including the case where one of
// the requested keys is absent.
func TestRepo_GetSubset(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	if err := repo.Set(ctx, fx.emailID, "user@example.com", map[string]json.RawMessage{
		"a": json.RawMessage(`1`),
		"b": json.RawMessage(`2`),
		"c": json.RawMessage(`3`),
	}); err != nil {
		t.Fatalf("set: %v", err)
	}

	got, err := repo.Get(ctx, fx.emailID, []string{"a", "c", "missing"})
	if err != nil {
		t.Fatalf("get subset: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len: got %d, want 2 (%v)", len(got), got)
	}
	if string(got["a"]) != `1` {
		t.Fatalf("a: %s", got["a"])
	}
	if string(got["c"]) != `3` {
		t.Fatalf("c: %s", got["c"])
	}
	if _, ok := got["b"]; ok {
		t.Fatalf("b should not be returned: %s", got["b"])
	}
}

// TestRepo_SetOverwrite confirms the ON CONFLICT upsert path replaces
// the value for an existing (account, key) pair instead of inserting a
// duplicate or rejecting the write.
func TestRepo_SetOverwrite(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	if err := repo.Set(ctx, fx.emailID, "user@example.com", map[string]json.RawMessage{
		"display.density": json.RawMessage(`"compact"`),
	}); err != nil {
		t.Fatalf("set initial: %v", err)
	}
	if err := repo.Set(ctx, fx.emailID, "user@example.com", map[string]json.RawMessage{
		"display.density": json.RawMessage(`"comfortable"`),
	}); err != nil {
		t.Fatalf("set overwrite: %v", err)
	}

	got, err := repo.Get(ctx, fx.emailID, []string{"display.density"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if string(got["display.density"]) != `"comfortable"` {
		t.Fatalf("display.density: %s", got["display.density"])
	}
}

// TestRepo_SetOverwriteRefreshesOwnerEmail keeps the denormalized owner field
// consistent when Set updates an existing key.
func TestRepo_SetOverwriteRefreshesOwnerEmail(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	if err := repo.Set(ctx, fx.emailID, "old@example.com", map[string]json.RawMessage{
		"display.density": json.RawMessage(`"compact"`),
	}); err != nil {
		t.Fatalf("set initial: %v", err)
	}
	if err := repo.Set(ctx, fx.emailID, "new@example.com", map[string]json.RawMessage{
		"display.density": json.RawMessage(`"comfortable"`),
	}); err != nil {
		t.Fatalf("set overwrite: %v", err)
	}

	var ownerEmail string
	if err := pool.QueryRow(ctx, `
		SELECT owner_email
		FROM webmail_pref
		WHERE email_account_id=$1 AND key=$2`,
		fx.emailID, "display.density").Scan(&ownerEmail); err != nil {
		t.Fatalf("query owner_email: %v", err)
	}
	if ownerEmail != "new@example.com" {
		t.Fatalf("owner_email: got %q, want %q", ownerEmail, "new@example.com")
	}
}

func TestRepo_UpdateSavedSearchesBranches(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	var currentAtCreate []byte
	if err := repo.UpdateSavedSearches(ctx, fx.emailID, "first@example.com", func(current []byte) ([]byte, error) {
		currentAtCreate = append([]byte(nil), current...)
		return []byte(`["first"]`), nil
	}); err != nil {
		t.Fatalf("create saved searches: %v", err)
	}
	if currentAtCreate != nil {
		t.Fatalf("first update saw existing payload %s, want nil", currentAtCreate)
	}
	assertSavedSearchList(t, repo, ctx, fx.emailID, []string{"first"})
	if got := readSavedSearchOwner(t, pool, ctx, fx.emailID); got != "first@example.com" {
		t.Fatalf("owner after create: got %q, want %q", got, "first@example.com")
	}

	var currentAtNoop []byte
	if err := repo.UpdateSavedSearches(ctx, fx.emailID, "noop@example.com", func(current []byte) ([]byte, error) {
		currentAtNoop = append([]byte(nil), current...)
		return nil, nil
	}); err != nil {
		t.Fatalf("no-op saved searches: %v", err)
	}
	if got := decodeStringList(t, currentAtNoop); !slices.Equal(got, []string{"first"}) {
		t.Fatalf("no-op current: got %v, want [first]", got)
	}
	assertSavedSearchList(t, repo, ctx, fx.emailID, []string{"first"})
	if got := readSavedSearchOwner(t, pool, ctx, fx.emailID); got != "first@example.com" {
		t.Fatalf("owner after no-op: got %q, want %q", got, "first@example.com")
	}

	stopUpdate := errors.New("stop saved-search update")
	err := repo.UpdateSavedSearches(ctx, fx.emailID, "error@example.com", func(_ []byte) ([]byte, error) {
		return []byte(`["bad"]`), stopUpdate
	})
	if !errors.Is(err, stopUpdate) {
		t.Fatalf("error branch: got %v, want %v", err, stopUpdate)
	}
	assertSavedSearchList(t, repo, ctx, fx.emailID, []string{"first"})
	if got := readSavedSearchOwner(t, pool, ctx, fx.emailID); got != "first@example.com" {
		t.Fatalf("owner after error: got %q, want %q", got, "first@example.com")
	}

	var currentAtUpdate []byte
	if err := repo.UpdateSavedSearches(ctx, fx.emailID, "second@example.com", func(current []byte) ([]byte, error) {
		currentAtUpdate = append([]byte(nil), current...)
		return []byte(`["second"]`), nil
	}); err != nil {
		t.Fatalf("update saved searches: %v", err)
	}
	if got := decodeStringList(t, currentAtUpdate); !slices.Equal(got, []string{"first"}) {
		t.Fatalf("update current: got %v, want [first]", got)
	}
	assertSavedSearchList(t, repo, ctx, fx.emailID, []string{"second"})
	if got := readSavedSearchOwner(t, pool, ctx, fx.emailID); got != "second@example.com" {
		t.Fatalf("owner after update: got %q, want %q", got, "second@example.com")
	}
}

func TestRepo_UpdateSavedSearchesLocksBeforeSelect(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	testCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	locker, err := pool.Begin(testCtx)
	if err != nil {
		t.Fatalf("begin lock holder: %v", err)
	}
	hi, lo := advisoryLockKey(fx.emailID)
	if _, err := locker.Exec(testCtx, `SELECT pg_advisory_xact_lock($1, $2)`, hi, lo); err != nil {
		_ = locker.Rollback(context.Background())
		t.Fatalf("take advisory lock: %v", err)
	}

	fnCurrent := make(chan []byte, 1)
	done := make(chan error, 1)
	go func() {
		done <- repo.UpdateSavedSearches(testCtx, fx.emailID, "updated@example.com", func(current []byte) ([]byte, error) {
			fnCurrent <- append([]byte(nil), current...)
			return []byte(`["seed","updated"]`), nil
		})
	}()

	waitForAdvisoryLockWaiter(t, pool, testCtx, hi, lo)
	select {
	case current := <-fnCurrent:
		_ = locker.Rollback(context.Background())
		t.Fatalf("fn ran while advisory lock was still held; current=%s", current)
	default:
	}

	if _, err := pool.Exec(testCtx, `
		INSERT INTO webmail_pref (email_account_id, owner_email, key, value)
		VALUES ($1, $2, $3, $4)`,
		fx.emailID, "seed@example.com", ReservedKeySavedSearches, []byte(`["seed"]`)); err != nil {
		_ = locker.Rollback(context.Background())
		t.Fatalf("seed saved searches while lock held: %v", err)
	}
	if err := locker.Commit(testCtx); err != nil {
		t.Fatalf("release advisory lock: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("locked update: %v", err)
		}
	case <-testCtx.Done():
		t.Fatalf("locked update timed out: %v", testCtx.Err())
	}
	select {
	case current := <-fnCurrent:
		if got := decodeStringList(t, current); !slices.Equal(got, []string{"seed"}) {
			t.Fatalf("fn current after lock release: got %v, want [seed]", got)
		}
	default:
		t.Fatal("update function did not run")
	}
	assertSavedSearchList(t, repo, ctx, fx.emailID, []string{"seed", "updated"})
	if got := readSavedSearchOwner(t, pool, ctx, fx.emailID); got != "updated@example.com" {
		t.Fatalf("owner after locked update: got %q, want %q", got, "updated@example.com")
	}
}

func TestRepo_SetConcurrentOverlapUsesStableLockOrder(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	seed := make(map[string]json.RawMessage, 64)
	left := make(map[string]json.RawMessage, 64)
	right := make(map[string]json.RawMessage, 64)
	for i := 0; i < 64; i++ {
		key := fmt.Sprintf("concurrent.%02d", i)
		seed[key] = json.RawMessage(`"seed"`)
		left[key] = json.RawMessage(fmt.Sprintf(`"left-%02d"`, i))
		right[key] = json.RawMessage(fmt.Sprintf(`"right-%02d"`, i))
	}
	if err := repo.Set(ctx, fx.emailID, "seed@example.com", seed); err != nil {
		t.Fatalf("set seed: %v", err)
	}

	setCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	run := func(label string, values map[string]json.RawMessage) {
		defer wg.Done()
		<-start
		if err := repo.Set(setCtx, fx.emailID, label+"@example.com", values); err != nil {
			errs <- fmt.Errorf("%s set: %w", label, err)
			return
		}
		errs <- nil
	}

	wg.Add(2)
	go run("left", left)
	go run("right", right)
	close(start)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("concurrent Set calls did not stop after context cancellation")
		}
		t.Fatal("concurrent Set calls did not complete before timeout")
	}

	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Set: %v", err)
		}
	}
}

// TestRepo_IsolatesAccounts proves same-named preference keys cannot bleed
// between two email_account_id scopes.
func TestRepo_IsolatesAccounts(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	left := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, left) })
	right := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, right) })

	if err := repo.Set(ctx, left.emailID, "left@example.com", map[string]json.RawMessage{
		"display.density": json.RawMessage(`"compact"`),
	}); err != nil {
		t.Fatalf("set left: %v", err)
	}
	if err := repo.Set(ctx, right.emailID, "right@example.com", map[string]json.RawMessage{
		"display.density": json.RawMessage(`"comfortable"`),
		"keyboard.j":      json.RawMessage(`"next"`),
	}); err != nil {
		t.Fatalf("set right: %v", err)
	}

	gotLeft, err := repo.Get(ctx, left.emailID, nil)
	if err != nil {
		t.Fatalf("get left: %v", err)
	}
	if len(gotLeft) != 1 {
		t.Fatalf("left len: got %d, want 1 (%v)", len(gotLeft), gotLeft)
	}
	if string(gotLeft["display.density"]) != `"compact"` {
		t.Fatalf("left density: %s", gotLeft["display.density"])
	}

	gotRight, err := repo.Get(ctx, right.emailID, []string{"display.density"})
	if err != nil {
		t.Fatalf("get right: %v", err)
	}
	if len(gotRight) != 1 {
		t.Fatalf("right len: got %d, want 1 (%v)", len(gotRight), gotRight)
	}
	if string(gotRight["display.density"]) != `"comfortable"` {
		t.Fatalf("right density: %s", gotRight["display.density"])
	}
}

// TestRepo_GetEmptyReturnsEmptyMap confirms a freshly seeded account
// with no prefs returns an empty (non-nil) map without erroring.
func TestRepo_GetEmptyReturnsEmptyMap(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	got, err := repo.Get(ctx, fx.emailID, nil)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got == nil {
		t.Fatal("get returned nil map, want non-nil empty map")
	}
	if len(got) != 0 {
		t.Fatalf("len: got %d, want 0", len(got))
	}
}

// seedFixture mirrors the FK chain helper in
// internal/domain/session/repo_test.go. We do not extract it to
// testsupport because Go test files are not importable; keep the schema
// knowledge in sync with the migrations under core/migrations/.
type seedFixture struct {
	userID    uuid.UUID
	accountID uuid.UUID
	domainID  uuid.UUID
	emailID   uuid.UUID
}

// seedEmailAccount inserts the full FK chain webmail_pref needs:
// users -> accounts -> domains -> email_accounts. Returns the id of
// the seeded email_accounts row so the caller can reference it.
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

// cleanupEmailAccount tears the FK chain down bottom-up. webmail_pref
// rows are dropped first because the table CASCADEs from email_accounts
// but we want a deterministic teardown order, not an implicit one.
func cleanupEmailAccount(t *testing.T, pool *pgxpool.Pool, fx seedFixture) {
	t.Helper()
	ctx := context.Background()
	cleanupExec(t, pool, ctx, "webmail_pref", `DELETE FROM webmail_pref WHERE email_account_id=$1`, fx.emailID)
	cleanupExec(t, pool, ctx, "email_accounts", `DELETE FROM email_accounts WHERE id=$1`, fx.emailID)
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

func waitForAdvisoryLockWaiter(t *testing.T, pool *pgxpool.Pool, ctx context.Context, hi int32, lo int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1
				FROM pg_locks
				WHERE locktype = 'advisory'
				  AND mode = 'ExclusiveLock'
				  AND objsubid = 2
				  AND NOT granted
				  AND classid::text::bigint = CASE WHEN $1::int4 < 0 THEN $1::bigint + 4294967296 ELSE $1::bigint END
				  AND objid::text::bigint = CASE WHEN $2::int4 < 0 THEN $2::bigint + 4294967296 ELSE $2::bigint END
			)`,
			hi, lo).Scan(&waiting); err != nil {
			t.Fatalf("query advisory lock waiter: %v", err)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for UpdateSavedSearches to block on the advisory lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertSavedSearchList(t *testing.T, repo *Repo, ctx context.Context, accountID uuid.UUID, want []string) {
	t.Helper()
	gotPrefs, err := repo.Get(ctx, accountID, []string{ReservedKeySavedSearches})
	if err != nil {
		t.Fatalf("get saved searches: %v", err)
	}
	got := decodeStringList(t, gotPrefs[ReservedKeySavedSearches])
	if !slices.Equal(got, want) {
		t.Fatalf("saved searches: got %v, want %v", got, want)
	}
}

func readSavedSearchOwner(t *testing.T, pool *pgxpool.Pool, ctx context.Context, accountID uuid.UUID) string {
	t.Helper()
	var ownerEmail string
	if err := pool.QueryRow(ctx, `
		SELECT owner_email
		FROM webmail_pref
		WHERE email_account_id=$1 AND key=$2`,
		accountID, ReservedKeySavedSearches).Scan(&ownerEmail); err != nil {
		t.Fatalf("query saved-search owner: %v", err)
	}
	return ownerEmail
}

func decodeStringList(t *testing.T, raw []byte) []string {
	t.Helper()
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode string list %s: %v", raw, err)
	}
	return out
}
