package account_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

// TestSessionsWithoutRedisConfigured covers the only reachable behavior of
// the Redis-backed session endpoints when built via setupAccountRouter,
// which wires account.NewHandler without a call to WithRedis (so h.redis
// stays nil). Standing up a real Redis is out of scope here; see the
// handler comments in sessions.go for what each branch does when Redis is
// configured — that happy path (session listing with `current` flag,
// actual jti revocation) is NOT exercised by this test.
func TestSessionsWithoutRedisConfigured(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, _ := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	token := accountToken(t, userID)

	t.Run("list sessions returns empty list when redis is not configured", func(t *testing.T) {
		// ListSessions fails open to an empty array (not an error) when
		// h.redis is nil — see sessions.go: `if h.redis == nil { ... []any{} }`.
		req := httptest.NewRequest("GET", "/sessions", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data []any `json:"data"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(resp.Data) != 0 {
			t.Fatalf("expected empty session list, got %+v", resp.Data)
		}
	})

	t.Run("revoke session returns 503 when redis is not configured", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/sessions/"+uuid.NewString(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 503 {
			t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Error string `json:"error"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Error != "redis_not_configured" {
			t.Fatalf("expected redis_not_configured, got %q", resp.Error)
		}
	})

	t.Run("revoke session returns 503 for an arbitrary jti regardless of shape", func(t *testing.T) {
		// RevokeSession checks h.redis==nil before it ever looks at the jti
		// path param, so the redis-not-configured guard fires unconditionally;
		// there is no separate "invalid jti" branch reachable without Redis.
		req := httptest.NewRequest("DELETE", "/sessions/not-a-real-jti", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 503 {
			t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}
