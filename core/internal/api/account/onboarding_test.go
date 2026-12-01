package account_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

type onboardingStateDTO struct {
	AccountID   string  `json:"account_id"`
	SkippedAt   *string `json:"skipped_at"`
	CompletedAt *string `json:"completed_at"`
}

type onboardingStepDTO struct {
	Key      string `json:"key"`
	Label    string `json:"label"`
	Complete bool   `json:"complete"`
	Href     string `json:"href"`
}

type onboardingResponseDTO struct {
	Data struct {
		State     *onboardingStateDTO `json:"state"`
		Steps     []onboardingStepDTO `json:"steps"`
		Completed bool                `json:"completed"`
		Skipped   bool                `json:"skipped"`
	} `json:"data"`
}

func decodeOnboarding(t *testing.T, rec *httptest.ResponseRecorder) onboardingResponseDTO {
	t.Helper()
	var resp onboardingResponseDTO
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode onboarding response: %v", err)
	}
	return resp
}

func onboardingStepMap(steps []onboardingStepDTO) map[string]bool {
	m := make(map[string]bool, len(steps))
	for _, s := range steps {
		m[s.Key] = s.Complete
	}
	return m
}

// TestOnboardingStateTransitions walks the account_onboarding_states state
// machine: no row -> skip -> resume -> complete, asserting the persisted
// state via a follow-up GET after each transition. This handler is fully
// DB-backed (no agent/Redis dependency), so the whole flow is reachable.
func TestOnboardingStateTransitions(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, userID, accountID := setupAccountRouter(t)
	// Registered before the row-delete cleanup below so it runs LAST
	// (t.Cleanup is LIFO) — the connection stays open while cleanup runs.
	t.Cleanup(func() { _ = db.Close() })
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM account_onboarding_states WHERE account_id=$1`, accountID) })
	token := accountToken(t, userID)

	t.Run("initial state has no onboarding row and is not complete", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/onboarding", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		resp := decodeOnboarding(t, rec)
		if resp.Data.State != nil {
			t.Fatalf("expected no onboarding state row yet, got %+v", resp.Data.State)
		}
		if resp.Data.Skipped {
			t.Fatalf("expected skipped=false initially")
		}
		if resp.Data.Completed {
			t.Fatalf("expected completed=false initially (fresh account has no mailbox/database)")
		}
		keys := onboardingStepMap(resp.Data.Steps)
		if keys["mailbox"] {
			t.Fatalf("expected mailbox step incomplete for a fresh account")
		}
		if keys["database"] {
			t.Fatalf("expected database step incomplete for a fresh account")
		}
		if _, ok := keys["domain"]; !ok {
			t.Fatalf("expected a domain step in the checklist, got %+v", resp.Data.Steps)
		}
		// The account panel translates each step by its key, so the keys
		// are a contract. The English label stays for clients that show it.
		wantKeys := []string{"domain", "dns", "mailbox", "database", "runtime", "ssl"}
		if len(resp.Data.Steps) != len(wantKeys) {
			t.Fatalf("expected steps %v, got %+v", wantKeys, resp.Data.Steps)
		}
		for i, step := range resp.Data.Steps {
			if step.Key != wantKeys[i] || step.Label == "" {
				t.Fatalf("step %d: got key %q label %q, want key %q and a label", i, step.Key, step.Label, wantKeys[i])
			}
		}
	})

	t.Run("skip sets skipped_at and persists", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/onboarding/skip", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		resp := decodeOnboarding(t, rec)
		if resp.Data.State == nil || resp.Data.State.SkippedAt == nil {
			t.Fatalf("expected skipped_at set after skip, got %+v", resp.Data.State)
		}
		if !resp.Data.Skipped {
			t.Fatalf("expected skipped=true after skip")
		}

		getReq := httptest.NewRequest("GET", "/onboarding", nil)
		getReq.Header.Set("Authorization", "Bearer "+token)
		getRec := httptest.NewRecorder()
		router.ServeHTTP(getRec, getReq)
		getResp := decodeOnboarding(t, getRec)
		if !getResp.Data.Skipped || getResp.Data.State == nil || getResp.Data.State.SkippedAt == nil {
			t.Fatalf("expected persisted skipped state, got %+v", getResp.Data)
		}
	})

	t.Run("resume clears skipped_at and completed_at", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/onboarding/resume", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		resp := decodeOnboarding(t, rec)
		if resp.Data.Skipped {
			t.Fatalf("expected skipped=false after resume")
		}
		if resp.Data.State == nil {
			t.Fatalf("expected onboarding row to still exist after resume (upsert), got nil state")
		}
		if resp.Data.State.SkippedAt != nil || resp.Data.State.CompletedAt != nil {
			t.Fatalf("expected both skipped_at/completed_at cleared, got %+v", resp.Data.State)
		}

		getReq := httptest.NewRequest("GET", "/onboarding", nil)
		getReq.Header.Set("Authorization", "Bearer "+token)
		getRec := httptest.NewRecorder()
		router.ServeHTTP(getRec, getReq)
		getResp := decodeOnboarding(t, getRec)
		if getResp.Data.Skipped {
			t.Fatalf("expected persisted skipped=false after resume, got %+v", getResp.Data)
		}
	})

	t.Run("complete sets completed_at and persists", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/onboarding/complete", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		resp := decodeOnboarding(t, rec)
		if !resp.Data.Completed {
			t.Fatalf("expected completed=true after complete, got %+v", resp.Data)
		}
		if resp.Data.State == nil || resp.Data.State.CompletedAt == nil {
			t.Fatalf("expected completed_at set, got %+v", resp.Data.State)
		}
		if resp.Data.Skipped {
			t.Fatalf("expected skipped=false (complete does not touch skipped_at), got %+v", resp.Data)
		}

		getReq := httptest.NewRequest("GET", "/onboarding", nil)
		getReq.Header.Set("Authorization", "Bearer "+token)
		getRec := httptest.NewRecorder()
		router.ServeHTTP(getRec, getReq)
		getResp := decodeOnboarding(t, getRec)
		if !getResp.Data.Completed || getResp.Data.State == nil || getResp.Data.State.CompletedAt == nil {
			t.Fatalf("expected persisted completed state, got %+v", getResp.Data)
		}
	})
}
