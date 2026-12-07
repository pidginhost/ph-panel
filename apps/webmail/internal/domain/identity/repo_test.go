//go:build integration

package identity

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	testpostgres "github.com/pidginhost/ph-panel/apps/webmail/internal/testsupport/postgres"
)

// TestRepoCRUD walks Create -> List -> Get -> Update -> Delete on one
// identity row. We seed the FK chain inline because webmail_identity has
// a NOT NULL FK to email_accounts, which in turn requires its own parents.
func TestRepoCRUD(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	created, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "User",
		FromEmail:      "user@example.com",
		IsDefault:      true,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.ID == uuid.Nil {
		t.Fatal("create returned zero id")
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("timestamps not set: %+v", created)
	}

	list, err := repo.List(ctx, fx.emailID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("list length: got %d, want 1", len(list))
	}
	if list[0].ID != created.ID {
		t.Fatalf("list[0].ID: got %v, want %v", list[0].ID, created.ID)
	}

	got, err := repo.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.OwnerEmail != "user@example.com" {
		t.Fatalf("owner email: got %q", got.OwnerEmail)
	}

	name := "Renamed"
	updated, err := repo.Update(ctx, created.ID, Patch{DisplayName: &name})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.DisplayName != "Renamed" {
		t.Fatalf("display name: got %q, want %q", updated.DisplayName, "Renamed")
	}

	if err := repo.Delete(ctx, created.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := repo.Get(ctx, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: got %v, want ErrNotFound", err)
	}
}

// TestRepoUpdateNoFields returns the row untouched when Patch is empty.
func TestRepoUpdateNoFields(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	created, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "User",
		FromEmail:      "user@example.com",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { _ = repo.Delete(ctx, created.ID) })

	got, err := repo.Update(ctx, created.ID, Patch{})
	if err != nil {
		t.Fatalf("update empty patch: %v", err)
	}
	if got.ID != created.ID || got.DisplayName != "User" {
		t.Fatalf("update empty patch changed row: %+v", got)
	}
}

// TestRepoUpdateMissingReturnsNotFound exercises the RowsAffected guard.
func TestRepoUpdateMissingReturnsNotFound(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	name := "Nope"
	_, err := repo.Update(ctx, uuid.New(), Patch{DisplayName: &name})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing: got %v, want ErrNotFound", err)
	}
}

// TestRepoUpdateForAccountRejectsNilAccountID ensures scoped writes cannot
// fall through to the unscoped update path when accountID is uuid.Nil.
func TestRepoUpdateForAccountRejectsNilAccountID(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	created, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "User",
		FromEmail:      "user@example.com",
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	name := "Renamed"
	_, err = repo.UpdateForAccount(ctx, uuid.Nil, created.ID, Patch{DisplayName: &name})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("update with nil account id: got %v, want ErrNotFound", err)
	}

	got, err := repo.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("get after rejected update: %v", err)
	}
	if got.DisplayName != created.DisplayName {
		t.Fatalf("display name changed: got %q, want %q", got.DisplayName, created.DisplayName)
	}
	if got.FromEmail != created.FromEmail {
		t.Fatalf("from email changed: got %q, want %q", got.FromEmail, created.FromEmail)
	}
	if !got.UpdatedAt.Equal(created.UpdatedAt) {
		t.Fatalf("updated_at changed: got %v, want %v", got.UpdatedAt, created.UpdatedAt)
	}
}

// TestRepoGetMissingReturnsNotFound covers the pgx.ErrNoRows translation.
func TestRepoGetMissingReturnsNotFound(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	if _, err := repo.Get(context.Background(), uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing: got %v, want ErrNotFound", err)
	}
}

// TestRepoListOrderingDefaultFirst pins the ORDER BY contract: is_default
// rows come first, then by created_at ascending.
func TestRepoListOrderingDefaultFirst(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	first, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID, OwnerEmail: "user@example.com",
		DisplayName: "First", FromEmail: "user@example.com",
	})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	t.Cleanup(func() { _ = repo.Delete(ctx, first.ID) })

	second, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID, OwnerEmail: "user@example.com",
		DisplayName: "Second", FromEmail: "user@example.com", IsDefault: true,
	})
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	t.Cleanup(func() { _ = repo.Delete(ctx, second.ID) })

	list, err := repo.List(ctx, fx.emailID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("list length: got %d, want 2", len(list))
	}
	if list[0].ID != second.ID {
		t.Fatalf("list[0]: got %v, want default %v", list[0].ID, second.ID)
	}
	if list[1].ID != first.ID {
		t.Fatalf("list[1]: got %v, want %v", list[1].ID, first.ID)
	}
}

// TestRepoCreateDefaultReplacesExistingDefault verifies that Repo.Create owns
// the partial unique index rule for default identities.
func TestRepoCreateDefaultReplacesExistingDefault(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	first, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "First",
		FromEmail:      "user@example.com",
		IsDefault:      true,
	})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "Second",
		FromEmail:      "user@example.com",
		IsDefault:      true,
	})
	if err != nil {
		t.Fatalf("create second default: %v", err)
	}

	gotFirst, err := repo.Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("get first: %v", err)
	}
	gotSecond, err := repo.Get(ctx, second.ID)
	if err != nil {
		t.Fatalf("get second: %v", err)
	}
	if gotFirst.IsDefault {
		t.Fatal("first identity remained default after second default create")
	}
	if !gotSecond.IsDefault {
		t.Fatal("second identity was not stored as default")
	}
}

// TestRepoUpdateForAccountPromotesDefault keeps existing-row writes scoped by
// account and clears the previous default in the same transaction.
func TestRepoUpdateForAccountPromotesDefault(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	otherFx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, otherFx) })

	first, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "First",
		FromEmail:      "user@example.com",
		IsDefault:      true,
	})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "Second",
		FromEmail:      "user@example.com",
	})
	if err != nil {
		t.Fatalf("create second: %v", err)
	}
	isDefault := true
	updated, err := repo.UpdateForAccount(ctx, fx.emailID, second.ID, Patch{IsDefault: &isDefault})
	if err != nil {
		t.Fatalf("promote second: %v", err)
	}
	if !updated.IsDefault {
		t.Fatal("promoted identity is_default=false")
	}
	gotFirst, err := repo.Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("get first: %v", err)
	}
	if gotFirst.IsDefault {
		t.Fatal("first identity remained default after promotion")
	}

	_, err = repo.UpdateForAccount(ctx, otherFx.emailID, second.ID, Patch{IsDefault: &isDefault})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-account promote: got %v, want ErrNotFound", err)
	}
}

// TestRepoUpdateDefaultRollbackRestoresPreviousDefault forces the second
// UPDATE inside the promote transaction to fail after the old default is
// cleared. The old default must remain true after rollback.
func TestRepoUpdateDefaultRollbackRestoresPreviousDefault(t *testing.T) {
	pool := testpostgres.OpenTestPool(t)
	repo := NewRepo(pool)
	ctx := context.Background()

	fx := seedEmailAccount(t, pool)
	t.Cleanup(func() { cleanupEmailAccount(t, pool, fx) })

	first, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "First",
		FromEmail:      "user@example.com",
		IsDefault:      true,
	})
	if err != nil {
		t.Fatalf("create first: %v", err)
	}
	second, err := repo.Create(ctx, Identity{
		EmailAccountID: fx.emailID,
		OwnerEmail:     "user@example.com",
		DisplayName:    "Second",
		FromEmail:      "user@example.com",
	})
	if err != nil {
		t.Fatalf("create second: %v", err)
	}

	badName := "bad\x00name"
	isDefault := true
	_, err = repo.UpdateForAccount(ctx, fx.emailID, second.ID, Patch{
		DisplayName: &badName,
		IsDefault:   &isDefault,
	})
	if err == nil {
		t.Fatal("promote with invalid text succeeded")
	}

	gotFirst, err := repo.Get(ctx, first.ID)
	if err != nil {
		t.Fatalf("get first: %v", err)
	}
	gotSecond, err := repo.Get(ctx, second.ID)
	if err != nil {
		t.Fatalf("get second: %v", err)
	}
	if !gotFirst.IsDefault {
		t.Fatal("rollback did not restore the previous default")
	}
	if gotSecond.IsDefault {
		t.Fatal("failed promotion left second identity as default")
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
	_, _ = pool.Exec(ctx, `DELETE FROM webmail_identity WHERE email_account_id=$1`, fx.emailID)
	_, _ = pool.Exec(ctx, `DELETE FROM email_accounts WHERE id=$1`, fx.emailID)
	_, _ = pool.Exec(ctx, `DELETE FROM domains WHERE id=$1`, fx.domainID)
	_, _ = pool.Exec(ctx, `DELETE FROM accounts WHERE id=$1`, fx.accountID)
	_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, fx.userID)
}
