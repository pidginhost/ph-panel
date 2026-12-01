package account_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// decodeData unwraps the {"data": ...} envelope every account handler
// emits via httputil.RespondJSON and decodes the inner object into dst.
func decodeData(t *testing.T, body []byte, dst any) {
	t.Helper()
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode response envelope: %v (body: %s)", err, body)
	}
	if err := json.Unmarshal(env.Data, dst); err != nil {
		t.Fatalf("decode response data: %v", err)
	}
}

// TestAPITokens_FullLifecycle exercises create → list → rotate → revoke
// end-to-end against a live Postgres + the real handler chain. Postgres-
// gated — skipped in short mode. The test is a single function so
// setup/teardown happens once; ordering between sub-tests is
// intentional because each subsequent step depends on state from the
// previous one (the rotate test needs a token from create, etc.).

func TestAPITokens_FullLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	var created struct {
		ID         string   `json:"id"`
		Name       string   `json:"name"`
		Token      string   `json:"token"`
		Scopes     []string `json:"scopes"`
		AllowedIPs []string `json:"allowed_ips"`
	}

	t.Run("create with scopes and allowlist", func(t *testing.T) {
		body := map[string]interface{}{
			"name":        "ci-bot",
			"scopes":      []string{"dns:write"},
			"allowed_ips": []string{"10.0.0.0/8", "1.2.3.4"},
		}
		b, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/api-tokens", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("create: got %d: %s", rec.Code, rec.Body.String())
		}
		decodeData(t, rec.Body.Bytes(), &created)
		if created.Token == "" {
			t.Error("create must return plaintext token exactly once")
		}
		if len(created.AllowedIPs) != 2 {
			t.Errorf("allowed_ips count: got %d, want 2", len(created.AllowedIPs))
		}
		// Bare IP must have been normalised to /32 by the handler.
		found := false
		for _, ip := range created.AllowedIPs {
			if ip == "1.2.3.4/32" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("bare IP should normalise to /32, got %v", created.AllowedIPs)
		}
	})

	t.Run("create rejects malformed CIDR", func(t *testing.T) {
		body := `{"name":"bad","scopes":["dns:read"],"allowed_ips":["not-an-ip"]}`
		req := httptest.NewRequest("POST", "/api-tokens", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("malformed CIDR should 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list excludes plaintext", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api-tokens", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("list: %d: %s", rec.Code, rec.Body.String())
		}
		// Any serialised token must lack the "token":"..." plaintext
		// field — models.APIToken has json:"-" on TokenHash, and list
		// handlers never carry the raw plaintext. A regression here
		// would leak every caller's token on every list call.
		body := rec.Body.String()
		if strings.Contains(body, `"token":`) {
			t.Errorf("list response contains plaintext token field: %s", body)
		}
	})

	var rotated struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}

	t.Run("rotate returns new plaintext and preserves id", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api-tokens/"+created.ID+"/rotate", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("rotate: %d: %s", rec.Code, rec.Body.String())
		}
		decodeData(t, rec.Body.Bytes(), &rotated)
		if rotated.ID != created.ID {
			t.Errorf("rotate changed the id: got %s, was %s", rotated.ID, created.ID)
		}
		if rotated.Token == "" {
			t.Error("rotate must return new plaintext")
		}
		if rotated.Token == created.Token {
			t.Error("rotate must produce a different plaintext than the original")
		}
	})

	t.Run("rotate 404s for another user's token", func(t *testing.T) {
		// Make a second user so the 404 is a real ownership check,
		// not "the token doesn't exist".
		_, _, otherUserID, _ := setupAccountRouter(t)
		otherToken := accountToken(t, otherUserID)
		req := httptest.NewRequest("POST", "/api-tokens/"+created.ID+"/rotate", nil)
		req.Header.Set("Authorization", "Bearer "+otherToken)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("cross-user rotate should 404 (not 403, to avoid leaking ids), got %d", rec.Code)
		}
	})

	t.Run("revoke", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/api-tokens/"+created.ID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("revoke: %d: %s", rec.Code, rec.Body.String())
		}
		// Subsequent delete of the same id should 404, not 204.
		req2 := httptest.NewRequest("DELETE", "/api-tokens/"+created.ID, nil)
		req2.Header.Set("Authorization", "Bearer "+token)
		rec2 := httptest.NewRecorder()
		router.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusNotFound {
			t.Errorf("second revoke should 404, got %d", rec2.Code)
		}
	})
}

// TestAPITokens_CreateRejectsInvalidScope guards the scope validation
// that sits above the normalisation logic. The per-scope whitelist
// and the dns:domain:<uuid> pattern both need to work; anything else
// must 400.
func TestAPITokens_CreateRejectsInvalidScope(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	body := `{"name":"bad","scopes":["unknown:scope"]}`
	req := httptest.NewRequest("POST", "/api-tokens", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown scope should 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestAPITokens_CreateRejectsEmptyName: defensive front-door check
// that is easy to regress.
func TestAPITokens_CreateRejectsEmptyName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	body := `{"name":"","scopes":["dns:read"]}`
	req := httptest.NewRequest("POST", "/api-tokens", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty name should 400, got %d", rec.Code)
	}
}

// TestAPITokens_RotateUnknownID returns 400 for a malformed id and 404
// for a well-formed but missing one. Covers the happy error paths of
// the handler.
func TestAPITokens_RotateUnknownID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, _ := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	t.Run("malformed uuid", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api-tokens/not-a-uuid/rotate", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("malformed id should 400, got %d", rec.Code)
		}
	})

	t.Run("well-formed unknown uuid", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api-tokens/"+uuid.NewString()+"/rotate", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("unknown id should 404, got %d", rec.Code)
		}
	})
}
