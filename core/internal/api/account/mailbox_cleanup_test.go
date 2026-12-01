package account_test

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// TestMailboxUsageAndCleanupGuards covers the reachable guards of the
// agent-backed mailbox usage/cleanup endpoints: id validation, ownership
// (404 for an unknown email id), and request-body validation, all of which
// run before the handler ever reaches out to the tenant's agent. The
// agent-dependent happy path (real usage/cleanup RPC) is NOT reachable
// without a live agent and is intentionally not stubbed here — see
// setupAccountRouter, which wires account.NewHandler with a nil
// applyPusher, so withMailClient fails closed with 503
// agent_dialer_not_configured for any otherwise-valid request.
func TestMailboxUsageAndCleanupGuards(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	token := accountToken(t, userID)

	email, _ := createAccountMailboxRow(t, db, accountID, "owner-"+uuid.New().String()[:8])
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM email_accounts WHERE id=$1`, email.ID) })

	t.Run("usage rejects malformed email id", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/email-accounts/not-a-uuid/usage", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 400 {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_email_id")) {
			t.Fatalf("expected invalid_email_id, got %s", rec.Body.String())
		}
	})

	t.Run("usage 404s for unknown email id", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/email-accounts/"+uuid.NewString()+"/usage", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("email_account_not_found")) {
			t.Fatalf("expected email_account_not_found, got %s", rec.Body.String())
		}
	})

	t.Run("usage without agent returns 503", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/email-accounts/"+email.ID.String()+"/usage", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 503 {
			t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("agent_dialer_not_configured")) {
			t.Fatalf("expected agent_dialer_not_configured, got %s", rec.Body.String())
		}
	})

	t.Run("cleanup rejects malformed json body", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/email-accounts/"+email.ID.String()+"/cleanup", bytes.NewBufferString("{not-json"))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 400 {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("cleanup rejects invalid action", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/email-accounts/"+email.ID.String()+"/cleanup", bytes.NewBufferString(`{"action":"nonsense","folder":"INBOX"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_mailbox_cleanup_action")) {
			t.Fatalf("expected invalid_mailbox_cleanup_action, got %s", rec.Body.String())
		}
	})

	t.Run("cleanup rejects missing folder", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/email-accounts/"+email.ID.String()+"/cleanup", bytes.NewBufferString(`{"action":"empty_folder","folder":""}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("mailbox_cleanup_folder_required")) {
			t.Fatalf("expected mailbox_cleanup_folder_required, got %s", rec.Body.String())
		}
	})

	t.Run("cleanup rejects out-of-range older_than_days", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/email-accounts/"+email.ID.String()+"/cleanup", bytes.NewBufferString(`{"action":"delete_older_than","folder":"INBOX","older_than_days":0}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_mailbox_cleanup_age")) {
			t.Fatalf("expected invalid_mailbox_cleanup_age, got %s", rec.Body.String())
		}
	})

	t.Run("cleanup without agent returns 503 once validation passes", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/email-accounts/"+email.ID.String()+"/cleanup", bytes.NewBufferString(`{"action":"empty_folder","folder":"Trash"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 503 {
			t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("agent_dialer_not_configured")) {
			t.Fatalf("expected agent_dialer_not_configured, got %s", rec.Body.String())
		}
	})

	t.Run("cleanup 404s for unknown email id", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/email-accounts/"+uuid.NewString()+"/cleanup", bytes.NewBufferString(`{"action":"empty_folder","folder":"Trash"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// TestMailboxUsageOwnershipGuard proves an email account belonging to a
// different account is refused (404) rather than reaching the agent call
// (which would surface as a 503/502, not a 404).
func TestMailboxUsageOwnershipGuard(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, _ := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	token := accountToken(t, userID)

	_, db2, _, acct2ID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db2.Close() })

	victimEmail, _ := createAccountMailboxRow(t, db, acct2ID, "victim-"+uuid.New().String()[:8])
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM email_accounts WHERE id=$1`, victimEmail.ID) })

	t.Run("usage cross-account returns 404 not an agent error", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/email-accounts/"+victimEmail.ID.String()+"/usage", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("email_account_not_found")) {
			t.Fatalf("expected email_account_not_found, got %s", rec.Body.String())
		}
	})

	t.Run("cleanup cross-account returns 404 not an agent error", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/email-accounts/"+victimEmail.ID.String()+"/cleanup", bytes.NewBufferString(`{"action":"empty_folder","folder":"Trash"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("email_account_not_found")) {
			t.Fatalf("expected email_account_not_found, got %s", rec.Body.String())
		}
	})
}
