package admin_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestAdminChangeAccountPlanUpdatesUserAndEmits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, events := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	accountUserID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		accountUserID, "plan-user-"+uuid.NewString()[:8], "plan-user-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain)
		VALUES ($1, $2, $3, 'active', $4)`,
		accountID, accountUserID, ownerID, "plan-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM audit_logs WHERE resource_type = 'account' AND resource_id = $1", accountID.String())
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", accountUserID)
	})

	plan := &models.Plan{Name: "Admin Plan " + uuid.NewString()[:8], BandwidthMB: 8192}
	if err := repo.NewPlanRepo(db).Create(t.Context(), plan); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("UPDATE accounts SET plan_id = NULL WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", plan.ID)
	})

	var emitted atomic.Int64
	events.On(service.EventAccountUpdated, func(_ctx context.Context, e service.Event) {
		if e.AccountID == accountID {
			emitted.Add(1)
		}
	})

	wrong := &models.Plan{Name: "static-" + uuid.NewString()[:8], Kind: "static"}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), wrong))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM plans WHERE id=$1", wrong.ID); require.NoError(t, err) })
	rejected, _ := json.Marshal(map[string]string{"plan_id": wrong.ID.String()})
	for _, path := range []string{"/accounts/" + accountID.String() + "/plan", "/accounts/" + accountID.String()} {
		request := httptest.NewRequest("PUT", path, bytes.NewReader(rejected))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		require.Equal(t, 409, response.Code, response.Body.String())
		require.True(t, json.Valid(response.Body.Bytes()), response.Body.String())
		require.Contains(t, response.Body.String(), "plan_kind_mismatch")
		require.Zero(t, emitted.Load())
	}
	body, _ := json.Marshal(map[string]string{"plan_id": plan.ID.String()})
	req := httptest.NewRequest("PUT", "/accounts/"+accountID.String()+"/plan", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if emitted.Load() != 1 {
		t.Fatalf("EventAccountUpdated count = %d, want 1", emitted.Load())
	}

	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	if account.PlanID == nil || *account.PlanID != plan.ID {
		t.Fatalf("account plan = %v, want %s", account.PlanID, plan.ID)
	}
	user, err := repo.NewUserRepo(db).FindByID(t.Context(), accountUserID)
	if err != nil {
		t.Fatalf("load user: %v", err)
	}
	if user.PlanID == nil || *user.PlanID != plan.ID {
		t.Fatalf("user plan = %v, want %s", user.PlanID, plan.ID)
	}
}

func TestAdminUpdateAccountQuotaOverrides(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, events := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	accountUserID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		accountUserID, "quota-user-"+uuid.NewString()[:8], "quota-user-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatalf("seed user: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain)
		VALUES ($1, $2, $3, 'active', $4)`,
		accountID, accountUserID, ownerID, "quota-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", accountUserID)
	})

	var emitted atomic.Int64
	events.On(service.EventAccountUpdated, func(_ctx context.Context, e service.Event) {
		if e.AccountID == accountID {
			emitted.Add(1)
		}
	})

	body, _ := json.Marshal(map[string]interface{}{
		"override_disk_space_mb":      512,
		"override_bandwidth_mb":       4096,
		"override_max_domains":        3,
		"override_max_subdomains":     12,
		"override_max_email_accounts": 7,
		"override_max_databases":      4,
	})
	req := httptest.NewRequest("PUT", "/accounts/"+accountID.String(), bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if emitted.Load() != 1 {
		t.Fatalf("EventAccountUpdated count = %d, want 1", emitted.Load())
	}

	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("load account: %v", err)
	}
	if account.OverrideDiskSpaceMB == nil || *account.OverrideDiskSpaceMB != 512 ||
		account.OverrideBandwidthMB == nil || *account.OverrideBandwidthMB != 4096 ||
		account.OverrideMaxDomains == nil || *account.OverrideMaxDomains != 3 ||
		account.OverrideMaxSubdomains == nil || *account.OverrideMaxSubdomains != 12 ||
		account.OverrideMaxEmailAccounts == nil || *account.OverrideMaxEmailAccounts != 7 ||
		account.OverrideMaxDatabases == nil || *account.OverrideMaxDatabases != 4 {
		t.Fatalf("overrides not persisted: %#v", account)
	}
	details := latestAccountAuditDetails(t, db, accountID)
	for _, key := range []string{
		"override_disk_space_mb",
		"override_bandwidth_mb",
		"override_max_domains",
		"override_max_subdomains",
		"override_max_email_accounts",
		"override_max_databases",
	} {
		if details[key] != "changed" {
			t.Fatalf("audit details missing %s: %#v", key, details)
		}
	}

	body = []byte(`{"override_disk_space_mb":null}`)
	req = httptest.NewRequest("PUT", "/accounts/"+accountID.String(), bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200 clearing disk override, got %d: %s", rec.Code, rec.Body.String())
	}
	account, err = repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("reload account: %v", err)
	}
	if account.OverrideDiskSpaceMB != nil {
		t.Fatalf("disk override = %v, want nil", *account.OverrideDiskSpaceMB)
	}
	if account.OverrideBandwidthMB == nil || *account.OverrideBandwidthMB != 4096 {
		t.Fatalf("omitted bandwidth override should remain 4096, got %#v", account.OverrideBandwidthMB)
	}
}

func latestAccountAuditDetails(t *testing.T, db *sql.DB, accountID uuid.UUID) map[string]string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var raw []byte
		err := db.QueryRow(`SELECT details
			FROM audit_logs
			WHERE resource_type = 'account'
			  AND resource_id = $1
			  AND action = $2
			  AND details IS NOT NULL
			ORDER BY created_at DESC
			LIMIT 1`, accountID.String(), models.AuditUpdate).Scan(&raw)
		if err == nil && len(raw) > 0 {
			var details map[string]string
			if err := json.Unmarshal(raw, &details); err != nil {
				t.Fatalf("decode audit details: %v", err)
			}
			return details
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for account audit details")
	return nil
}
