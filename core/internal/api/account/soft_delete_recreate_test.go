package account_test

import (
	"fmt"
	"testing"
)

// Mailboxes and subdomains are soft-deleted: the row stays with
// status='deleted'. These tests prove the deleted row no longer holds the
// name, while a live row still does.

func TestMailboxCanBeRecreatedAfterDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)
	domainID := mainDomainID(t, db, accountID)
	t.Cleanup(func() {
		db.Exec(`DELETE FROM email_accounts WHERE account_id=$1`, accountID) //nolint:errcheck
	})

	localPart := "again" + shortSuffix()
	path := "/domains/" + domainID + "/email-accounts"
	first := createEmailAccount(t, router, token, domainID, localPart)

	rec := doJSON(t, router, token, "POST", path, emailAccountBody(localPart))
	if rec.Code != 409 {
		t.Fatalf("a live mailbox must still block its name: got %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, token, "DELETE", "/email-accounts/"+first, "")
	if rec.Code != 200 {
		t.Fatalf("delete mailbox: got %d: %s", rec.Code, rec.Body.String())
	}

	second := createEmailAccount(t, router, token, domainID, localPart)
	if second == first {
		t.Fatalf("recreated mailbox reused the deleted row %s", first)
	}

	var live int
	if err := db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM email_accounts WHERE domain_id=$1 AND local_part=$2 AND status <> 'deleted'`,
		domainID, localPart,
	).Scan(&live); err != nil {
		t.Fatalf("count live mailboxes: %v", err)
	}
	if live != 1 {
		t.Errorf("want exactly one live mailbox named %s, got %d", localPart, live)
	}
}

func TestSubdomainCanBeRecreatedAfterDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { db.Close() }) //nolint:errcheck
	token := accountToken(t, userID)
	domainID := mainDomainID(t, db, accountID)
	t.Cleanup(func() {
		db.Exec(`DELETE FROM subdomains WHERE account_id=$1`, accountID) //nolint:errcheck
	})

	prefix := fmt.Sprintf("again%s", shortSuffix())
	path := "/domains/" + domainID + "/subdomains"
	first := createSubdomain(t, router, token, domainID, prefix)

	rec := doJSON(t, router, token, "POST", path, subdomainBody(prefix))
	if rec.Code != 409 {
		t.Fatalf("a live subdomain must still block its prefix: got %d: %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, token, "DELETE", "/subdomains/"+first, "")
	if rec.Code != 200 {
		t.Fatalf("delete subdomain: got %d: %s", rec.Code, rec.Body.String())
	}

	second := createSubdomain(t, router, token, domainID, prefix)
	if second == first {
		t.Fatalf("recreated subdomain reused the deleted row %s", first)
	}

	var live int
	if err := db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM subdomains WHERE domain_id=$1 AND prefix=$2 AND status <> 'deleted'`,
		domainID, prefix,
	).Scan(&live); err != nil {
		t.Fatalf("count live subdomains: %v", err)
	}
	if live != 1 {
		t.Errorf("want exactly one live subdomain named %s, got %d", prefix, live)
	}
}
