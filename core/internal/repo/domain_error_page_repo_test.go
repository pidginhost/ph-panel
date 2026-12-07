package repo_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func seedErrorPageDomain(t *testing.T, db *sql.DB) (accountID, domainID uuid.UUID, cleanup func()) {
	t.Helper()
	ownerID := uuid.New()
	userID := uuid.New()
	accountID = uuid.New()
	domainID = uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@ep.test")
	if err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@ep.test")
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, NULL, 'active', $4)`,
		accountID, userID, ownerID, "ep-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	_, err = db.Exec(`INSERT INTO domains (id, account_id, name, type, document_root, status)
		VALUES ($1, $2, $3, 'main', 'public_html', 'active')`,
		domainID, accountID, "ep-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	return accountID, domainID, func() {
		_, _ = db.Exec("DELETE FROM domain_error_pages WHERE account_id = $1", accountID)
		_, _ = db.Exec("DELETE FROM domains WHERE id = $1", domainID)
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	}
}

func TestDomainErrorPageRepo_UpsertListDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, domainID, cleanup := seedErrorPageDomain(t, db)
	defer cleanup()

	r := repo.NewDomainErrorPageRepo(db)
	ctx := context.Background()

	page := &models.DomainErrorPage{AccountID: accountID, DomainID: domainID, StatusCode: 404, ContentHTML: "<h1>gone</h1>"}
	if err := r.Upsert(ctx, page); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if page.ID == uuid.Nil {
		t.Fatal("expected id populated")
	}

	// Upsert again with same code overwrites, no duplicate row.
	firstUpdatedAt := page.UpdatedAt
	time.Sleep(2 * time.Millisecond)
	page2 := &models.DomainErrorPage{AccountID: accountID, DomainID: domainID, StatusCode: 404, ContentHTML: "<h1>still gone</h1>"}
	if err := r.Upsert(ctx, page2); err != nil {
		t.Fatalf("upsert overwrite: %v", err)
	}
	if !page2.UpdatedAt.After(firstUpdatedAt) {
		t.Fatalf("expected updated_at to bump from %s to %s", firstUpdatedAt, page2.UpdatedAt)
	}

	pages, err := r.ListByDomain(ctx, domainID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(pages) != 1 {
		t.Fatalf("expected 1 page, got %d", len(pages))
	}
	if pages[0].ContentHTML != "<h1>still gone</h1>" {
		t.Fatalf("expected overwritten content, got %q", pages[0].ContentHTML)
	}

	// Second code coexists, ordered by status_code.
	if err := r.Upsert(ctx, &models.DomainErrorPage{AccountID: accountID, DomainID: domainID, StatusCode: 500, ContentHTML: "<h1>boom</h1>"}); err != nil {
		t.Fatalf("upsert 500: %v", err)
	}
	pages, err = r.ListByDomain(ctx, domainID)
	if err != nil {
		t.Fatalf("list 2: %v", err)
	}
	if len(pages) != 2 || pages[0].StatusCode != 404 || pages[1].StatusCode != 500 {
		t.Fatalf("expected [404,500], got %+v", pages)
	}

	if err := r.DeleteByDomainAndCode(ctx, domainID, 404); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := r.DeleteByDomainAndCode(ctx, domainID, 404); err != sql.ErrNoRows {
		t.Fatalf("expected ErrNoRows on second delete, got %v", err)
	}
	pages, err = r.ListByDomain(ctx, domainID)
	if err != nil {
		t.Fatalf("list 3: %v", err)
	}
	if len(pages) != 1 || pages[0].StatusCode != 500 {
		t.Fatalf("expected only 500 left, got %+v", pages)
	}
}

func TestDomainErrorPageRepo_RejectsBadStatusCode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, domainID, cleanup := seedErrorPageDomain(t, db)
	defer cleanup()

	r := repo.NewDomainErrorPageRepo(db)
	err := r.Upsert(context.Background(), &models.DomainErrorPage{AccountID: accountID, DomainID: domainID, StatusCode: 418, ContentHTML: "<h1>teapot</h1>"})
	if err == nil {
		t.Fatal("expected CHECK constraint to reject status 418")
	}
}

func TestDomainErrorPageRepo_RejectsInvalidContentSize(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, domainID, cleanup := seedErrorPageDomain(t, db)
	defer cleanup()

	r := repo.NewDomainErrorPageRepo(db)
	err := r.Upsert(context.Background(), &models.DomainErrorPage{AccountID: accountID, DomainID: domainID, StatusCode: 404, ContentHTML: ""})
	if err == nil {
		t.Fatal("expected CHECK constraint to reject empty content")
	}
	err = r.Upsert(context.Background(), &models.DomainErrorPage{
		AccountID:   accountID,
		DomainID:    domainID,
		StatusCode:  404,
		ContentHTML: strings.Repeat("x", models.DomainErrorPageMaxContentBytes+1),
	})
	if err == nil {
		t.Fatal("expected CHECK constraint to reject oversized content")
	}
}
