package reseller_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// errorCode extracts the error code from an httputil.RespondError body, which
// has the shape {"error":"<code>"}.
func errorCode(body []byte) string {
	var resp struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &resp)
	return resp.Error
}

// seedReseller inserts a reseller user (no plan assigned) and registers cleanup.
func seedReseller(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'reseller', 'active')`,
		id, "rs-"+uuid.NewString()[:8], "rs-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatalf("seed reseller: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM users WHERE id = $1", id) })
	return id
}

// seedAccount inserts an active account (and its owning user) belonging to
// resellerID, and registers cleanup.
func seedAccount(t *testing.T, db *sql.DB, resellerID uuid.UUID) uuid.UUID {
	t.Helper()
	userID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "ra-"+uuid.NewString()[:8], "ra-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatalf("seed account user: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain)
		VALUES ($1, $2, $3, 'active', $4)`,
		accountID, userID, resellerID, "ra-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", userID)
	})
	return accountID
}

// TestResellerAccountIsolation verifies that every account-scoped reseller
// endpoint refuses a reseller who does not own the target account. Before the
// fix, SuspendAccount/ActivateAccount and all five app-connection/app-registry
// handlers acted on any account UUID without an ownership check, letting any
// reseller suspend accounts or read/overwrite app-connection credentials
// installation-wide.
func TestResellerAccountIsolation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupRouter(t)
	defer db.Close() //nolint:errcheck

	victim := seedReseller(t, db)
	attacker := seedReseller(t, db)
	accountID := seedAccount(t, db, victim).String()

	attackerTok := makeToken(t, attacker, "reseller")

	// Every guarded endpoint must reject the attacker with 403 not_your_account.
	cases := []struct {
		name, method, path, body string
	}{
		{"get", "GET", "/accounts/" + accountID, ""},
		{"update", "PUT", "/accounts/" + accountID, `{"main_domain":"x.test"}`},
		{"suspend", "POST", "/accounts/" + accountID + "/suspend", ""},
		{"activate", "POST", "/accounts/" + accountID + "/activate", ""},
		{"assign-plan", "PUT", "/accounts/" + accountID + "/plan", `{"plan_id":"` + uuid.New().String() + `"}`},
		{"list-connections", "GET", "/accounts/" + accountID + "/connections", ""},
		{"set-connection", "PUT", "/accounts/" + accountID + "/connections/file-manager", `{"protocol":"ftp","host":"h"}`},
		{"delete-connection", "DELETE", "/accounts/" + accountID + "/connections/file-manager", ""},
		{"list-apps", "GET", "/accounts/" + accountID + "/apps", ""},
		{"set-app", "PUT", "/accounts/" + accountID + "/apps/file-manager", `{"enabled":true}`},
	}
	for _, c := range cases {
		t.Run("attacker blocked: "+c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, bytes.NewBufferString(c.body))
			req.Header.Set("Authorization", "Bearer "+attackerTok)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != 403 {
				t.Fatalf("%s: expected 403 not_your_account, got %d: %s", c.name, rec.Code, rec.Body.String())
			}
			if code := errorCode(rec.Body.Bytes()); code != "not_your_account" {
				t.Fatalf("%s: expected error code not_your_account, got %q (%s)", c.name, code, rec.Body.String())
			}
		})
	}

	// The account's true owner (the victim reseller) still reaches a
	// newly-guarded endpoint — the check blocks strangers, not the owner.
	t.Run("owning reseller allowed: list-connections", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/accounts/"+accountID+"/connections", nil)
		req.Header.Set("Authorization", "Bearer "+makeToken(t, victim, "reseller"))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("owning reseller list-connections: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// Owner bypasses the ownership check entirely.
	t.Run("owner allowed: get", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/accounts/"+accountID, nil)
		req.Header.Set("Authorization", "Bearer "+makeToken(t, ownerID, "owner"))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("owner get: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// TestResellerCreateAccountPlanOwnership verifies that a reseller may only
// create accounts on plans they own. Before the fix, CreateAccount passed the
// request plan_id straight through with no CreatedBy check (unlike AssignPlan),
// letting a reseller attach a system plan or another reseller's plan by ID.
func TestResellerCreateAccountPlanOwnership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupRouter(t)
	defer db.Close() //nolint:errcheck

	victim := seedReseller(t, db)
	attacker := seedReseller(t, db)

	planRepo := repo.NewPlanRepo(db)
	victimPlan := &models.Plan{Name: "Victim Plan " + uuid.NewString()[:8], CreatedBy: &victim}
	if err := planRepo.Create(t.Context(), victimPlan); err != nil {
		t.Fatalf("create victim plan: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", victimPlan.ID) })

	systemPlan := &models.Plan{Name: "System Plan " + uuid.NewString()[:8]} // CreatedBy nil
	if err := planRepo.Create(t.Context(), systemPlan); err != nil {
		t.Fatalf("create system plan: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", systemPlan.ID) })

	mkBody := func(planID uuid.UUID) []byte {
		b, _ := json.Marshal(map[string]interface{}{
			"username":    "acc-" + uuid.NewString()[:8],
			"email":       "acc-" + uuid.NewString()[:8] + "@test.local",
			"password":    "testpass123",
			"plan_id":     planID.String(),
			"main_domain": uuid.NewString()[:8] + ".example.com",
		})
		return b
	}
	post := func(t *testing.T, tok string, planID uuid.UUID) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "/accounts", bytes.NewBuffer(mkBody(planID)))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	attackerTok := makeToken(t, attacker, "reseller")

	t.Run("reseller cannot use another reseller's plan", func(t *testing.T) {
		rec := post(t, attackerTok, victimPlan.ID)
		if rec.Code != 403 {
			t.Fatalf("expected 403 plan_not_assignable, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("reseller cannot use a system plan", func(t *testing.T) {
		rec := post(t, attackerTok, systemPlan.ID)
		if rec.Code != 403 {
			t.Fatalf("expected 403 plan_not_assignable, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("owner may use a system plan", func(t *testing.T) {
		rec := post(t, makeToken(t, ownerID, "owner"), systemPlan.ID)
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				Account struct {
					ID string `json:"id"`
				} `json:"account"`
				User struct {
					ID string `json:"id"`
				} `json:"user"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		t.Cleanup(func() {
			if resp.Data.Account.ID != "" {
				// The account's auto-created main domain FK-blocks the account
				// delete; remove domains first.
				_, _ = db.Exec("DELETE FROM domains WHERE account_id = $1", resp.Data.Account.ID)
				_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", resp.Data.Account.ID)
			}
			if resp.Data.User.ID != "" {
				_, _ = db.Exec("DELETE FROM users WHERE id = $1", resp.Data.User.ID)
			}
		})
	})
}

// assignResellerCapPlan gives the reseller an owner-assigned ceiling plan
// (users.plan_id) and returns it, registering FK-safe cleanup.
func assignResellerCapPlan(t *testing.T, db *sql.DB, resellerID uuid.UUID, maxDomains int) *models.Plan {
	t.Helper()
	capPlan := &models.Plan{Name: "Cap Plan " + uuid.NewString()[:8], MaxDomains: maxDomains}
	if err := repo.NewPlanRepo(db).Create(t.Context(), capPlan); err != nil {
		t.Fatalf("create cap plan: %v", err)
	}
	if _, err := db.Exec("UPDATE users SET plan_id = $1 WHERE id = $2", capPlan.ID, resellerID); err != nil {
		t.Fatalf("assign cap plan: %v", err)
	}
	t.Cleanup(func() {
		// NULL the reference before deleting the plan — users.plan_id is a
		// RESTRICT foreign key.
		_, _ = db.Exec("UPDATE users SET plan_id = NULL WHERE id = $1", resellerID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", capPlan.ID)
	})
	return capPlan
}

// TestResellerPlanCapEnforced proves the reseller plan ceiling is actually
// applied: a reseller with a cap plan is blocked (422) when creating a plan
// that exceeds it and allowed (201) within it. This exercises the
// getResellerPlanCap success path that the fail-closed change guards.
func TestResellerPlanCapEnforced(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, _ := setupRouter(t)
	defer db.Close() //nolint:errcheck

	reseller := seedReseller(t, db)
	assignResellerCapPlan(t, db, reseller, 10) // ceiling: at most 10 domains
	tok := makeToken(t, reseller, "reseller")

	t.Run("exceeding the cap is rejected", func(t *testing.T) {
		over, _ := json.Marshal(map[string]interface{}{"name": "Over " + uuid.NewString()[:8], "max_domains": 999})
		req := httptest.NewRequest("POST", "/plans", bytes.NewBuffer(over))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d: %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(rec.Body.Bytes()); code != "plan_exceeds_domains" {
			t.Fatalf("expected plan_exceeds_domains, got %q", code)
		}
	})

	t.Run("within the cap is allowed", func(t *testing.T) {
		under, _ := json.Marshal(map[string]interface{}{"name": "Under " + uuid.NewString()[:8], "max_domains": 5})
		req := httptest.NewRequest("POST", "/plans", bytes.NewBuffer(under))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.ID != "" {
			t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", resp.Data.ID) })
		}
	})
}

// TestResellerUpdatePlan covers UpdatePlan, which previously had no test: a
// reseller may update their own plan but not another reseller's (ownership is
// gated on plan.CreatedBy, returning 404 to avoid leaking existence).
func TestResellerUpdatePlan(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, _ := setupRouter(t)
	defer db.Close() //nolint:errcheck

	creator := seedReseller(t, db)
	stranger := seedReseller(t, db)

	plan := &models.Plan{Name: "Owned " + uuid.NewString()[:8], MaxDomains: 3, CreatedBy: &creator}
	if err := repo.NewPlanRepo(db).Create(t.Context(), plan); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", plan.ID) })

	body, _ := json.Marshal(map[string]interface{}{"name": "Renamed " + uuid.NewString()[:8], "max_domains": 7})

	t.Run("creator updates own plan", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/plans/"+plan.ID.String(), bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+makeToken(t, creator, "reseller"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("stranger cannot update another reseller's plan", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/plans/"+plan.ID.String(), bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+makeToken(t, stranger, "reseller"))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// TestResellerCreatePlanWithoutOwnPlanSucceeds guards the fail-closed cap
// change: a reseller with no plan of their own has no ceiling (getResellerPlanCap
// returns nil,nil), so plan creation must still succeed — the new error handling
// must only fail closed on an actual lookup error, not on the no-cap case.
func TestResellerCreatePlanWithoutOwnPlanSucceeds(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, _ := setupRouter(t)
	defer db.Close() //nolint:errcheck

	reseller := seedReseller(t, db) // no plan assigned → no cap

	body, _ := json.Marshal(map[string]interface{}{
		"name":        "P-" + uuid.NewString()[:8],
		"max_domains": 5,
	})
	req := httptest.NewRequest("POST", "/plans", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+makeToken(t, reseller, "reseller"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("expected 201 (no cap when reseller has no plan), got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
	if resp.Data.ID != "" {
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", resp.Data.ID) })
	}
}

// serve sends a JSON request as tok and returns the recorded response.
func serve(t *testing.T, router http.Handler, method, path, tok string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// assignResellerCap makes capPlan the reseller's owner-assigned ceiling and
// registers FK-safe cleanup.
func assignResellerCap(t *testing.T, db *sql.DB, resellerID uuid.UUID, capPlan *models.Plan) {
	t.Helper()
	capPlan.Name = "Cap Plan " + uuid.NewString()[:8]
	if err := repo.NewPlanRepo(db).Create(t.Context(), capPlan); err != nil {
		t.Fatalf("create cap plan: %v", err)
	}
	if _, err := db.Exec("UPDATE users SET plan_id = $1 WHERE id = $2", capPlan.ID, resellerID); err != nil {
		t.Fatalf("assign cap plan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("UPDATE users SET plan_id = NULL WHERE id = $1", resellerID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", capPlan.ID)
	})
}

// seedResellerPlan inserts a plan created by resellerID and registers cleanup
// that first detaches any account or user still on it.
func seedResellerPlan(t *testing.T, db *sql.DB, resellerID uuid.UUID) uuid.UUID {
	t.Helper()
	plan := &models.Plan{Name: "Own Plan " + uuid.NewString()[:8], MaxDomains: 1, CreatedBy: &resellerID}
	if err := repo.NewPlanRepo(db).Create(t.Context(), plan); err != nil {
		t.Fatalf("create reseller plan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("UPDATE accounts SET plan_id = NULL WHERE plan_id = $1", plan.ID)
		_, _ = db.Exec("UPDATE users SET plan_id = NULL WHERE plan_id = $1", plan.ID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", plan.ID)
	})
	return plan.ID
}

// TestResellerPlanCapTreatsZeroAsUnlimited pins that 0 is unlimited in the
// limit checks and the agent limits, so a plan field left at 0 under a
// finite reseller cap is an uncapped plan and must be refused.
func TestResellerPlanCapTreatsZeroAsUnlimited(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	defer db.Close() //nolint:errcheck

	reseller := seedReseller(t, db)
	assignResellerCap(t, db, reseller, &models.Plan{
		MaxDomains: 10, MaxParkedDomains: 2, MaxDatabaseUsers: 3, EmailQuotaMB: 500, MemoryMB: 1024,
	})
	tok := makeToken(t, reseller, "reseller")
	within := func() map[string]any {
		return map[string]any{
			"name": "P-" + uuid.NewString()[:8], "max_domains": 5, "max_parked_domains": 1,
			"max_database_users": 1, "email_quota_mb": 100, "memory_mb": 512,
		}
	}

	cases := []struct {
		name  string
		field string
		value any
		code  string
	}{
		{"zero domains is unlimited", "max_domains", 0, "plan_exceeds_domains"},
		{"negative domains", "max_domains", -1, "plan_exceeds_domains"},
		{"parked domains over cap", "max_parked_domains", 3, "plan_exceeds_parked_domains"},
		{"zero database users is unlimited", "max_database_users", 0, "plan_exceeds_database_users"},
		{"zero mailbox quota is unlimited", "email_quota_mb", 0, "plan_exceeds_email_quota"},
		// The agent enforces vmem_mb and falls back to memory_mb only when it is 0.
		{"vmem above the memory cap", "vmem_mb", 4096, "plan_exceeds_vmem"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := within()
			body[c.field] = c.value
			rec := serve(t, router, "POST", "/plans", tok, body)
			if rec.Code != 422 || errorCode(rec.Body.Bytes()) != c.code {
				t.Fatalf("expected 422 %s, got %d: %s", c.code, rec.Code, rec.Body.String())
			}
		})
	}

	t.Run("within every cap is allowed", func(t *testing.T) {
		rec := serve(t, router, "POST", "/plans", tok, within())
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", resp.Data.ID) })
	})
}

// TestResellerCreateAccountRequiresPlan pins that a reseller cannot create a
// plan-less account: an account without a plan has no limits at all.
func TestResellerCreateAccountRequiresPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	defer db.Close() //nolint:errcheck

	reseller := seedReseller(t, db)
	rec := serve(t, router, "POST", "/accounts", makeToken(t, reseller, "reseller"), map[string]any{
		"username": "acc-" + uuid.NewString()[:8], "email": uuid.NewString()[:8] + "@test.local",
		"password": "testpass123",
	})
	if rec.Code != 422 || errorCode(rec.Body.Bytes()) != "plan_required" {
		t.Fatalf("expected 422 plan_required, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestResellerUpdateAccountLimits covers the reseller account PUT: overrides
// are held to the reseller's cap, plan_id is applied through the plan-change
// path, and only active/suspended are accepted as a status.
func TestResellerUpdateAccountLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	defer db.Close() //nolint:errcheck

	reseller := seedReseller(t, db)
	other := seedReseller(t, db)
	assignResellerCap(t, db, reseller, &models.Plan{MaxDomains: 10})
	accountID := seedAccount(t, db, reseller)
	tok := makeToken(t, reseller, "reseller")
	path := "/accounts/" + accountID.String()
	load := func(t *testing.T) *models.Account {
		t.Helper()
		account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
		if err != nil || account == nil {
			t.Fatalf("load account: %v", err)
		}
		return account
	}

	for _, c := range []struct {
		name  string
		value int
		code  string
	}{
		{"zero override is unlimited", 0, "plan_exceeds_domains"},
		{"override above the cap", 11, "plan_exceeds_domains"},
		{"negative override", -1, "invalid_override"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := serve(t, router, "PUT", path, tok, map[string]any{"override_max_domains": c.value})
			if rec.Code != 422 || errorCode(rec.Body.Bytes()) != c.code {
				t.Fatalf("expected 422 %s, got %d: %s", c.code, rec.Code, rec.Body.String())
			}
			if got := load(t).OverrideMaxDomains; got != nil {
				t.Fatalf("refused override was written: %d", *got)
			}
		})
	}

	t.Run("override within the cap is stored", func(t *testing.T) {
		rec := serve(t, router, "PUT", path, tok, map[string]any{"override_max_domains": 5})
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := load(t).OverrideMaxDomains; got == nil || *got != 5 {
			t.Fatalf("override_max_domains = %v, want 5", got)
		}
	})

	t.Run("plan_id changes the plan", func(t *testing.T) {
		planID := seedResellerPlan(t, db, reseller)
		rec := serve(t, router, "PUT", path, tok, map[string]any{"plan_id": planID})
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := load(t).PlanID; got == nil || *got != planID {
			t.Fatalf("plan_id = %v, want %s", got, planID)
		}
		var userPlan *uuid.UUID
		if err := db.QueryRow(`SELECT u.plan_id FROM users u JOIN accounts a ON a.user_id = u.id WHERE a.id = $1`,
			accountID).Scan(&userPlan); err != nil {
			t.Fatalf("load user plan: %v", err)
		}
		if userPlan == nil || *userPlan != planID {
			t.Fatalf("user plan_id = %v, want %s", userPlan, planID)
		}
	})

	t.Run("another reseller's plan is refused", func(t *testing.T) {
		before := load(t).PlanID
		rec := serve(t, router, "PUT", path, tok, map[string]any{"plan_id": seedResellerPlan(t, db, other)})
		if rec.Code != 403 || errorCode(rec.Body.Bytes()) != "plan_not_assignable" {
			t.Fatalf("expected 403 plan_not_assignable, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := load(t).PlanID; (got == nil) != (before == nil) || (got != nil && *got != *before) {
			t.Fatalf("plan_id changed to %v after a refused plan", got)
		}
	})

	t.Run("deleted is not a status a reseller can set", func(t *testing.T) {
		rec := serve(t, router, "PUT", path, tok, map[string]any{"status": "deleted"})
		if rec.Code != 422 || errorCode(rec.Body.Bytes()) != "invalid_status" {
			t.Fatalf("expected 422 invalid_status, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := load(t).Status; got != models.StatusActive {
			t.Fatalf("status = %q, want active", got)
		}
	})

	t.Run("status suspends and reactivates the account and its user", func(t *testing.T) {
		userStatus := func(t *testing.T) string {
			t.Helper()
			var s string
			if err := db.QueryRow(`SELECT u.status FROM users u JOIN accounts a ON a.user_id = u.id WHERE a.id = $1`,
				accountID).Scan(&s); err != nil {
				t.Fatalf("load user status: %v", err)
			}
			return s
		}
		rec := serve(t, router, "PUT", path, tok, map[string]any{"status": "suspended"})
		if rec.Code != 200 {
			t.Fatalf("suspend: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if a := load(t); a.Status != models.StatusSuspended || a.SuspensionReason != models.SuspensionReasonReseller {
			t.Fatalf("after suspend: status %q reason %q", a.Status, a.SuspensionReason)
		}
		if s := userStatus(t); s != models.StatusSuspended {
			t.Fatalf("user status after suspend = %q", s)
		}
		rec = serve(t, router, "PUT", path, tok, map[string]any{"status": "active"})
		if rec.Code != 200 {
			t.Fatalf("activate: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if a := load(t); a.Status != models.StatusActive || a.SuspensionReason != "" {
			t.Fatalf("after activate: status %q reason %q", a.Status, a.SuspensionReason)
		}
		if s := userStatus(t); s != models.StatusActive {
			t.Fatalf("user status after activate = %q", s)
		}
	})
}

// TestResellerCannotLiftForeignSuspension pins that a reseller lifts only a
// suspension they set. One set by the owner, the system or the bandwidth
// enforcer stays until its owner lifts it, through either the activate route
// or the status field, and a reseller suspend does not take it over.
func TestResellerCannotLiftForeignSuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupRouter(t)
	defer db.Close() //nolint:errcheck

	reseller := seedReseller(t, db)
	tok := makeToken(t, reseller, "reseller")

	for _, reason := range []string{"", models.SuspensionReasonBandwidth} {
		t.Run("reason "+reason, func(t *testing.T) {
			accountID := seedAccount(t, db, reseller)
			path := "/accounts/" + accountID.String()
			if _, err := db.Exec(`UPDATE accounts SET status='suspended', suspension_reason=$2 WHERE id=$1`,
				accountID, reason); err != nil {
				t.Fatalf("suspend: %v", err)
			}
			assertSuspended := func(t *testing.T) {
				t.Helper()
				var status, got string
				if err := db.QueryRow(`SELECT status, suspension_reason FROM accounts WHERE id=$1`, accountID).
					Scan(&status, &got); err != nil {
					t.Fatalf("load: %v", err)
				}
				if status != models.StatusSuspended || got != reason {
					t.Fatalf("status %q reason %q, want suspended %q", status, got, reason)
				}
			}

			rec := serve(t, router, "POST", path+"/activate", tok, nil)
			if rec.Code != 403 || errorCode(rec.Body.Bytes()) != "suspension_not_owned" {
				t.Fatalf("activate: expected 403 suspension_not_owned, got %d: %s", rec.Code, rec.Body.String())
			}
			assertSuspended(t)

			rec = serve(t, router, "PUT", path, tok, map[string]any{"status": "active"})
			if rec.Code != 403 || errorCode(rec.Body.Bytes()) != "suspension_not_owned" {
				t.Fatalf("status edit: expected 403 suspension_not_owned, got %d: %s", rec.Code, rec.Body.String())
			}
			assertSuspended(t)

			rec = serve(t, router, "POST", path+"/suspend", tok, nil)
			if rec.Code != 200 {
				t.Fatalf("suspend: expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			assertSuspended(t)

			rec = serve(t, router, "POST", path+"/activate", makeToken(t, ownerID, "owner"), nil)
			if rec.Code != 200 {
				t.Fatalf("owner activate: expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}

	t.Run("a reseller lifts their own suspension", func(t *testing.T) {
		path := "/accounts/" + seedAccount(t, db, reseller).String()
		if rec := serve(t, router, "POST", path+"/suspend", tok, nil); rec.Code != 200 {
			t.Fatalf("suspend: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if rec := serve(t, router, "POST", path+"/activate", tok, nil); rec.Code != 200 {
			t.Fatalf("activate: expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// TestResellerDeletedAccountIsGone pins that a soft-deleted account is not
// reachable through any reseller account route.
func TestResellerDeletedAccountIsGone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupRouter(t)
	defer db.Close() //nolint:errcheck

	reseller := seedReseller(t, db)
	accountID := seedAccount(t, db, reseller)
	if _, err := db.Exec(`UPDATE accounts SET status='deleted' WHERE id=$1`, accountID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	path := "/accounts/" + accountID.String()
	for _, tok := range []string{makeToken(t, reseller, "reseller"), makeToken(t, ownerID, "owner")} {
		for _, c := range []struct{ method, path string }{
			{"GET", path}, {"PUT", path}, {"POST", path + "/suspend"}, {"POST", path + "/activate"},
			{"GET", path + "/connections"},
		} {
			rec := serve(t, router, c.method, c.path, tok, map[string]any{"status": "active"})
			if rec.Code != 404 || errorCode(rec.Body.Bytes()) != "account_not_found" {
				t.Fatalf("%s %s: expected 404 account_not_found, got %d: %s", c.method, c.path, rec.Code, rec.Body.String())
			}
		}
	}
	var status string
	if err := db.QueryRow(`SELECT status FROM accounts WHERE id=$1`, accountID).Scan(&status); err != nil {
		t.Fatalf("load: %v", err)
	}
	if status != models.StatusDeleted {
		t.Fatalf("status = %q, want deleted", status)
	}
}

// TestResellerDeletePlanInUseAnswersStableCode pins the refusal the plans
// page translates, and that another reseller cannot delete the plan at all.
func TestResellerDeletePlanInUseAnswersStableCode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	t.Cleanup(func() { _ = db.Close() })

	reseller := seedReseller(t, db)
	planID := seedResellerPlan(t, db, reseller)
	accountID := seedAccount(t, db, reseller)
	if _, err := db.Exec(`UPDATE accounts SET plan_id = $1 WHERE id = $2`, planID, accountID); err != nil {
		t.Fatalf("assign plan: %v", err)
	}

	rec := serve(t, router, "DELETE", "/plans/"+planID.String(), makeToken(t, reseller, "reseller"), nil)
	if rec.Code != 409 || strings.TrimSpace(rec.Body.String()) != `{"error":"plan_delete_failed"}` {
		t.Fatalf("expected 409 with only plan_delete_failed, got %d: %s", rec.Code, rec.Body.String())
	}

	other := seedReseller(t, db)
	rec = serve(t, router, "DELETE", "/plans/"+planID.String(), makeToken(t, other, "reseller"), nil)
	if rec.Code != 404 || errorCode(rec.Body.Bytes()) != "plan_not_found" {
		t.Fatalf("another reseller: expected 404 plan_not_found, got %d: %s", rec.Code, rec.Body.String())
	}
}

// Plan names are unique across the panel. A reseller who reuses one on
// create or on rename gets the stable code the UI translates.
func TestResellerPlanNameTakenAnswersStableCode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	t.Cleanup(func() { _ = db.Close() })

	reseller := seedReseller(t, db)
	taken := &models.Plan{Name: "taken-" + uuid.NewString()[:8], CreatedBy: &reseller}
	other := &models.Plan{Name: "other-" + uuid.NewString()[:8], CreatedBy: &reseller}
	for _, p := range []*models.Plan{taken, other} {
		if err := repo.NewPlanRepo(db).Create(t.Context(), p); err != nil {
			t.Fatalf("create plan: %v", err)
		}
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", p.ID) })
	}

	body := map[string]any{"name": taken.Name}
	token := makeToken(t, reseller, "reseller")
	for _, tc := range []struct{ method, path string }{
		{"POST", "/plans"},
		{"PUT", "/plans/" + other.ID.String()},
	} {
		rec := serve(t, router, tc.method, tc.path, token, body)
		if rec.Code != 409 || strings.TrimSpace(rec.Body.String()) != `{"error":"plan_name_taken"}` {
			t.Fatalf("%s %s: expected 409 with only plan_name_taken, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	t.Run("a failed write is a server error", func(t *testing.T) {
		// Restrict only the connection used by this router.
		db.SetMaxOpenConns(1)
		if _, err := db.Exec("SET default_transaction_read_only = on"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := db.Exec("RESET default_transaction_read_only"); err != nil {
				t.Error(err)
			}
		})
		rec := serve(t, router, http.MethodPost, "/plans", token, map[string]string{"name": uuid.NewString()})
		if rec.Code != http.StatusInternalServerError || errorCode(rec.Body.Bytes()) != "plan_create_failed" {
			t.Fatalf("expected 500 plan_create_failed, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestResellerStaticPlanCaps(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	router, db, _ := setupRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	owner := seedReseller(t, db)
	capPlan := assignResellerCapPlan(t, db, owner, 4)
	capPlan.DiskSpaceMB, capPlan.MaxEmailAccounts, capPlan.MaxDatabases, capPlan.MaxSubdomains, capPlan.VmemMB, capPlan.InodesHard = 100, 5, 2, 4, 256, 1000
	require.NoError(t, repo.NewPlanRepo(db).Update(t.Context(), capPlan))
	token := makeToken(t, owner, "reseller")
	name := "Static " + uuid.NewString()[:8]
	submit := func(id, kind string, domains, disk, status int) models.Plan {
		t.Helper()
		method := "POST"
		if id != "" {
			method = "PUT"
			id = "/" + id
		}
		body, err := json.Marshal(map[string]any{"name": name, "kind": kind, "max_domains": domains, "disk_space_mb": disk})
		require.NoError(t, err)
		req := httptest.NewRequest(method, "/plans"+id, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, rec.Body.String())
		var data struct {
			Data models.Plan `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &data))
		return data.Data
	}
	plan := submit("", "static", 2, 80, 201)
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM plans WHERE id=$1", plan.ID); require.NoError(t, err) })
	require.Equal(t, 256, plan.EnforcedMemoryMB())
	require.Equal(t, 1000, plan.InodesHard)
	submit(plan.ID.String(), "", 3, 85, 200)
	submit(plan.ID.String(), "static", 5, 85, 422)
	submit(plan.ID.String(), "static", 2, 101, 422)
	submit(plan.ID.String(), "hosting", 2, 85, 409)
}
