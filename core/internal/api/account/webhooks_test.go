package account_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// testWebhookEncryptionKey is a 32-byte hex key so webhook secret storage
// (crypto.Keyring.Encrypt) has something to encrypt under. Without
// ENCRYPTION_KEY set, the keyring is "unconfigured" and Encrypt fails
// closed, so creating a webhook with a non-empty secret would 500.
const testWebhookEncryptionKey = "d79c08ba82dbbc00cec5996a4380e015da4b42095c11ce24feb1d2ccbb5e07de"

// TestWebhookEndpointsLifecycle exercises the full DB-backed webhook CRUD
// flow: event catalog, create, list, update, deliveries, delete. Webhooks
// have no agent/Redis dependency, so the happy path is fully reachable.
func TestWebhookEndpointsLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("ENCRYPTION_KEY", testWebhookEncryptionKey)

	router, db, userID, _ := setupAccountRouter(t)
	// Registered before any row-delete cleanups so it runs LAST (t.Cleanup
	// is LIFO) — the connection stays open while cleanup deletes rows.
	t.Cleanup(func() { _ = db.Close() })
	token := accountToken(t, userID)

	var createdIDs []string
	t.Cleanup(func() {
		for _, id := range createdIDs {
			_, _ = db.Exec(`DELETE FROM webhook_endpoints WHERE id=$1`, id)
		}
	})

	t.Run("list webhook events catalog", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/webhook-events", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []string `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		foundWildcard, foundDomainCreated := false, false
		for _, e := range resp.Data {
			if e == "*" {
				foundWildcard = true
			}
			if e == "domain.created" {
				foundDomainCreated = true
			}
		}
		if !foundWildcard || !foundDomainCreated {
			t.Fatalf("expected event catalog to include '*' and 'domain.created', got %+v", resp.Data)
		}
	})

	t.Run("list webhooks before any created", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/webhooks", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	var webhookID string
	t.Run("create webhook", func(t *testing.T) {
		body := `{"name":"Order events","url":"https://example.com/hooks/incoming","event_types":["domain.created"],"secret":"shh-secret"}`
		req := httptest.NewRequest("POST", "/webhooks", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID         string   `json:"id"`
				Name       string   `json:"name"`
				URL        string   `json:"url"`
				EventTypes []string `json:"event_types"`
				Enabled    bool     `json:"enabled"`
				SecretSet  bool     `json:"secret_set"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		webhookID = resp.Data.ID
		if webhookID != "" {
			createdIDs = append(createdIDs, webhookID)
		}
		if webhookID == "" {
			t.Fatalf("expected webhook id in response")
		}
		if resp.Data.Name != "Order events" || resp.Data.URL != "https://example.com/hooks/incoming" {
			t.Fatalf("unexpected webhook fields: %+v", resp.Data)
		}
		if len(resp.Data.EventTypes) != 1 || resp.Data.EventTypes[0] != "domain.created" {
			t.Fatalf("unexpected event types: %+v", resp.Data.EventTypes)
		}
		if !resp.Data.Enabled {
			t.Fatalf("expected webhook enabled by default")
		}
		if !resp.Data.SecretSet {
			t.Fatalf("expected secret_set=true when a secret is provided")
		}
		if bytes.Contains(rec.Body.Bytes(), []byte("shh-secret")) {
			t.Fatalf("response must never leak the raw secret: %s", rec.Body.String())
		}
	})

	t.Run("create webhook rejects missing name", func(t *testing.T) {
		body := `{"url":"https://example.com/x","event_types":["domain.created"]}`
		req := httptest.NewRequest("POST", "/webhooks", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_webhook_name")) {
			t.Fatalf("expected invalid_webhook_name, got %s", rec.Body.String())
		}
	})

	t.Run("create webhook rejects missing url", func(t *testing.T) {
		body := `{"name":"No URL","event_types":["domain.created"]}`
		req := httptest.NewRequest("POST", "/webhooks", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_webhook_url")) {
			t.Fatalf("expected invalid_webhook_url, got %s", rec.Body.String())
		}
	})

	t.Run("create webhook rejects invalid event type", func(t *testing.T) {
		body := `{"name":"Bad Event","url":"https://example.com/x","event_types":["not.a.real.event"]}`
		req := httptest.NewRequest("POST", "/webhooks", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("invalid_webhook_event_type")) {
			t.Fatalf("expected invalid_webhook_event_type, got %s", rec.Body.String())
		}
	})

	t.Run("create webhook rejects empty event types", func(t *testing.T) {
		body := `{"name":"No Events","url":"https://example.com/x","event_types":[]}`
		req := httptest.NewRequest("POST", "/webhooks", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("webhook_event_type_required")) {
			t.Fatalf("expected webhook_event_type_required, got %s", rec.Body.String())
		}
	})

	t.Run("create webhook rejects malformed json body", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/webhooks", bytes.NewBufferString("{not-json"))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 400 {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list webhooks contains created", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/webhooks", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		found := false
		for _, w := range resp.Data {
			if w.ID == webhookID {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected webhook %s in list, got %+v", webhookID, resp.Data)
		}
	})

	t.Run("update webhook", func(t *testing.T) {
		body := `{"name":"Renamed hook","url":"https://example.com/hooks/updated","event_types":["domain.created","domain.deleted"],"enabled":false}`
		req := httptest.NewRequest("PUT", "/webhooks/"+webhookID, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID         string   `json:"id"`
				Name       string   `json:"name"`
				URL        string   `json:"url"`
				EventTypes []string `json:"event_types"`
				Enabled    bool     `json:"enabled"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.ID != webhookID || resp.Data.Name != "Renamed hook" || resp.Data.URL != "https://example.com/hooks/updated" {
			t.Fatalf("unexpected update response: %+v", resp.Data)
		}
		if resp.Data.Enabled {
			t.Fatalf("expected enabled=false after update")
		}
		if len(resp.Data.EventTypes) != 2 {
			t.Fatalf("expected two event types, got %+v", resp.Data.EventTypes)
		}
	})

	t.Run("update webhook rejects malformed id", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/webhooks/not-a-uuid", bytes.NewBufferString(`{"name":"x","url":"https://example.com","event_types":["domain.created"]}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 400 {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("update webhook 404s for unknown id", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/webhooks/"+uuid.NewString(), bytes.NewBufferString(`{"name":"x","url":"https://example.com","event_types":["domain.created"]}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("get webhook deliveries empty", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/webhooks/"+webhookID+"/deliveries", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if len(resp.Data) != 0 {
			t.Fatalf("expected no deliveries yet, got %+v", resp.Data)
		}
	})

	t.Run("delete webhook", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/webhooks/"+webhookID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte(`"deleted":true`)) {
			t.Fatalf("expected deleted:true, got %s", rec.Body.String())
		}
	})

	t.Run("deleted webhook 404s on deliveries", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/webhooks/"+webhookID+"/deliveries", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// TestWebhookEndpointOwnership proves a webhook belonging to one account is
// completely inaccessible (404, not leaked) to a different account.
func TestWebhookEndpointOwnership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, _ := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	token := accountToken(t, userID)

	router2, db2, userID2, _ := setupAccountRouter(t)
	t.Cleanup(func() { _ = db2.Close() })
	token2 := accountToken(t, userID2)

	var webhookID2 string
	{
		body := `{"name":"Foreign hook","url":"https://example.com/foreign","event_types":["domain.created"]}`
		req := httptest.NewRequest("POST", "/webhooks", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token2)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router2.ServeHTTP(rec, req)
		if rec.Code != 201 {
			t.Fatalf("expected 201 creating account2 webhook, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		webhookID2 = resp.Data.ID
		if webhookID2 == "" {
			t.Fatalf("expected webhook id for account2's webhook")
		}
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM webhook_endpoints WHERE id=$1`, webhookID2) })

	t.Run("cross-account update returns 404", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/webhooks/"+webhookID2, bytes.NewBufferString(`{"name":"hijacked","url":"https://evil.example.com","event_types":["domain.created"]}`))
		req.Header.Set("Authorization", "Bearer "+token) // account 1's token
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("cross-account deliveries returns 404", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/webhooks/"+webhookID2+"/deliveries", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("cross-account list excludes foreign webhook", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/webhooks", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		for _, w := range resp.Data {
			if w.ID == webhookID2 {
				t.Fatalf("account1's webhook list leaked account2's webhook %s", webhookID2)
			}
		}
	})

	t.Run("cross-account delete returns 404", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/webhooks/"+webhookID2, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}
