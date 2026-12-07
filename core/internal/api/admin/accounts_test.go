package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAdminUpdateAccountRedisOverride(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	accountUserID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		accountUserID, "redis-user-"+uuid.NewString()[:8], "redis-user-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain)
		VALUES ($1, $2, $3, 'active', $4)`,
		accountID, accountUserID, ownerID, "redis-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", accountUserID)
	})

	// Set override_redis_max_memory_mb
	body, _ := json.Marshal(map[string]interface{}{
		"override_redis_max_memory_mb": 512,
	})
	req := httptest.NewRequest("PUT", "/accounts/"+accountID.String(), bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	if account.OverrideRedisMaxMemoryMB == nil || *account.OverrideRedisMaxMemoryMB != 512 {
		t.Fatalf("override_redis_max_memory_mb not persisted: %v", account.OverrideRedisMaxMemoryMB)
	}

	// Clear override
	body = []byte(`{"override_redis_max_memory_mb":null}`)
	req = httptest.NewRequest("PUT", "/accounts/"+accountID.String(), bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200 clearing redis override, got %d: %s", rec.Code, rec.Body.String())
	}
	account, err = repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("reload account: %v", err)
	}
	if account.OverrideRedisMaxMemoryMB != nil {
		t.Fatalf("redis override = %v, want nil", *account.OverrideRedisMaxMemoryMB)
	}

	// Reject negative override_redis_max_memory_mb
	negative, _ := json.Marshal(map[string]interface{}{
		"override_redis_max_memory_mb": -1,
	})
	req = httptest.NewRequest("PUT", "/accounts/"+accountID.String(), bytes.NewBuffer(negative))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 422 {
		t.Fatalf("expected 422 for negative override_redis_max_memory_mb, got %d: %s", rec.Code, rec.Body.String())
	}
}
