package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestAccountLifecycle_SuspendActivateTerminate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, dispatcher := setupTestRouterWithEvents(t)

	// Count tenant.status_changed + tenant.deleted events fired by
	// the service layer. Each handler emits one; the count is what
	// the assertions key on so we know the wire path actually ran
	// (the agent push hook is not wired in this test, deliberately
	// — the panel-side service emit is what matters here).
	var statusChangedCount, deletedCount atomic.Int32
	dispatcher.On(service.EventTenantStatusChanged, func(_ context.Context, _ service.Event) {
		statusChangedCount.Add(1)
	})
	dispatcher.On(service.EventTenantDeleted, func(_ context.Context, _ service.Event) {
		deletedCount.Add(1)
	})

	// Seed account + linked user.
	suffix := uuid.New().String()[:8]
	hash, _ := auth.HashPassword("testpass")
	user := &models.User{
		Email:        "lc-" + suffix + "@test.local",
		Username:     "lc-" + suffix,
		PasswordHash: hash,
		Role:         models.RoleAccount,
		DisplayName:  "Lifecycle Test",
		Status:       models.StatusActive,
	}
	if err := repo.NewUserRepo(db).Create(t.Context(), user); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM users WHERE id = $1", user.ID) }()

	account := &models.Account{
		UserID:     user.ID,
		ResellerID: ownerID,
		MainDomain: "lc-" + suffix + ".test.local",
		HomeDir:    "/home/lc-" + suffix,
		Status:     models.StatusActive,
	}
	if err := repo.NewAccountRepo(db).Create(t.Context(), account); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM accounts WHERE id = $1", account.ID) }()

	token := ownerToken(t, ownerID)

	t.Run("suspend transitions to suspended and emits event", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/accounts/"+account.ID.String()+"/suspend", bytes.NewBufferString("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("suspend: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		got, _ := repo.NewAccountRepo(db).FindByID(t.Context(), account.ID)
		if got == nil || got.Status != models.StatusSuspended {
			t.Fatalf("suspend: account status = %q, want suspended", got.Status)
		}
		if statusChangedCount.Load() < 1 {
			t.Errorf("suspend: expected EventTenantStatusChanged emit")
		}
	})

	t.Run("activate reverses to active and emits event", func(t *testing.T) {
		before := statusChangedCount.Load()
		req := httptest.NewRequest("POST", "/accounts/"+account.ID.String()+"/activate", bytes.NewBufferString("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("activate: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		got, _ := repo.NewAccountRepo(db).FindByID(t.Context(), account.ID)
		if got == nil || got.Status != models.StatusActive {
			t.Fatalf("activate: account status = %q, want active", got.Status)
		}
		if statusChangedCount.Load() <= before {
			t.Errorf("activate: expected another EventTenantStatusChanged emit")
		}
	})

	t.Run("terminate soft-deletes and emits delete event", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/accounts/"+account.ID.String(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("terminate: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Status string `json:"status"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.Status != "deleted" {
			t.Fatalf("terminate: response status = %q, want deleted", resp.Data.Status)
		}
		if deletedCount.Load() < 1 {
			t.Errorf("terminate: expected EventTenantDeleted emit")
		}

		// FindByID filters out soft-deleted accounts.
		got, _ := repo.NewAccountRepo(db).FindByID(t.Context(), account.ID)
		if got != nil && got.Status != models.StatusDeleted {
			t.Errorf("terminate: account status = %q, want deleted (or filtered out)", got.Status)
		}
	})

	t.Run("terminate is idempotent", func(t *testing.T) {
		before := deletedCount.Load()
		req := httptest.NewRequest("DELETE", "/accounts/"+account.ID.String(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("re-terminate: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		// No extra event fires on a re-terminate (TerminateAccount
		// short-circuits when status is already deleted).
		if deletedCount.Load() != before {
			t.Errorf("re-terminate: extra event fired (count moved from %d to %d)", before, deletedCount.Load())
		}
	})
}
