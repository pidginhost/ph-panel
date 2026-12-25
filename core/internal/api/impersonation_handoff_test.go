package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/impersonation"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedUser inserts a user with a unique username and returns its id.
// status<>'deleted' carries a partial-unique index on username, so a
// random suffix keeps repeated runs from colliding.
func seedUser(t *testing.T, db *sql.DB, role string) (uuid.UUID, string) {
	t.Helper()
	username := role + "-" + uuid.NewString()[:8]
	hash, _ := auth.HashPassword("testpass123")
	var id uuid.UUID
	err := db.QueryRow(
		`INSERT INTO users (email, username, password_hash, role, display_name, status)
		 VALUES ($1, $2, $3, $4, $5, 'active') RETURNING id`,
		username+"@phpanel.local", username, hash, role, username,
	).Scan(&id)
	if err != nil {
		t.Fatalf("seed %s user: %v", role, err)
	}
	t.Cleanup(func() {
		db.Exec(`DELETE FROM users WHERE id = $1`, id) //nolint:errcheck
	})
	return id, username
}

func seedAccount(t *testing.T, db *sql.DB, userID, resellerID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := db.QueryRow(
		`INSERT INTO accounts (user_id, reseller_id, main_domain, home_dir, status)
		 VALUES ($1, $2, $3, $4, 'active') RETURNING id`,
		userID, resellerID, "tenant-"+uuid.NewString()[:8]+".test", "/home/"+uuid.NewString()[:8],
	).Scan(&id)
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	t.Cleanup(func() {
		db.Exec(`DELETE FROM accounts WHERE id = $1`, id) //nolint:errcheck
	})
	return id
}

func TestImpersonationHandoffExchange_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	defer db.Close()    //nolint:errcheck
	defer redis.Close() //nolint:errcheck

	cfg := config.Load()
	cfg.AccountPublicURL = "https://account.example"
	cfg.AdminPublicURL = "https://admin.example"

	ownerID, _ := seedUser(t, db, "owner")
	tenantID, tenantName := seedUser(t, db, "account")

	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})

	exchange := func(t *testing.T, code string) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"code": code})
		req := httptest.NewRequest("POST", "/api/auth/impersonation-handoff", bytes.NewBuffer(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	t.Run("valid code yields tenant session and is single-use", func(t *testing.T) {
		code, err := impersonation.Create(t.Context(), redis, auth.Actor{UserID: ownerID}, tenantID, impersonation.DefaultTTL)
		if err != nil {
			t.Fatalf("mint handoff: %v", err)
		}

		rec := exchange(t, code)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
				ReturnURL    string `json:"return_url"`
				User         struct {
					ID       string `json:"id"`
					Username string `json:"username"`
					Role     string `json:"role"`
				} `json:"user"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.AccessToken == "" || resp.Data.RefreshToken == "" {
			t.Error("expected access + refresh tokens")
		}
		if resp.Data.User.ID != tenantID.String() {
			t.Errorf("expected tenant %s, got %s", tenantID, resp.Data.User.ID)
		}
		if resp.Data.User.Username != tenantName || resp.Data.User.Role != "account" {
			t.Errorf("unexpected user: %+v", resp.Data.User)
		}
		if resp.Data.ReturnURL != "https://admin.example" {
			t.Errorf("owner return_url should be the admin SPA, got %q", resp.Data.ReturnURL)
		}

		// The refresh token must work — impersonation is now a real,
		// refreshable session (regression guard for the old direct-token
		// flow that never registered the refresh token).
		refreshBody, _ := json.Marshal(map[string]string{"refresh_token": resp.Data.RefreshToken})
		refreshReq := httptest.NewRequest("POST", "/api/auth/refresh", bytes.NewBuffer(refreshBody))
		refreshReq.Header.Set("Content-Type", "application/json")
		refreshRec := httptest.NewRecorder()
		router.ServeHTTP(refreshRec, refreshReq)
		if refreshRec.Code != 200 {
			t.Errorf("impersonated refresh expected 200, got %d: %s", refreshRec.Code, refreshRec.Body.String())
		}

		// Second exchange of the same code must fail — single use.
		if rec2 := exchange(t, code); rec2.Code != 401 {
			t.Errorf("reused handoff code should be 401, got %d", rec2.Code)
		}
	})

	t.Run("unknown code is rejected", func(t *testing.T) {
		if rec := exchange(t, "not-a-real-code"); rec.Code != 401 {
			t.Errorf("expected 401, got %d", rec.Code)
		}
	})

	t.Run("empty code is rejected", func(t *testing.T) {
		if rec := exchange(t, ""); rec.Code != 401 {
			t.Errorf("expected 401, got %d", rec.Code)
		}
	})

	t.Run("reseller actor returns to account SPA", func(t *testing.T) {
		resellerID, _ := seedUser(t, db, "reseller")
		resellerTenantID, _ := seedUser(t, db, "account")
		seedAccount(t, db, resellerTenantID, resellerID)
		code, err := impersonation.Create(t.Context(), redis, auth.Actor{UserID: resellerID}, resellerTenantID, impersonation.DefaultTTL)
		if err != nil {
			t.Fatalf("mint handoff: %v", err)
		}

		rec := exchange(t, code)
		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Data struct {
				ReturnURL string `json:"return_url"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		if resp.Data.ReturnURL != "https://account.example" {
			t.Errorf("reseller return_url should be the account SPA, got %q", resp.Data.ReturnURL)
		}
	})

	t.Run("reseller actor must still own the target account", func(t *testing.T) {
		resellerID, _ := seedUser(t, db, "reseller")
		otherResellerID, _ := seedUser(t, db, "reseller")
		resellerTenantID, _ := seedUser(t, db, "account")
		accountID := seedAccount(t, db, resellerTenantID, resellerID)
		code, err := impersonation.Create(t.Context(), redis, auth.Actor{UserID: resellerID}, resellerTenantID, impersonation.DefaultTTL)
		if err != nil {
			t.Fatalf("mint handoff: %v", err)
		}
		if _, err := db.Exec(`UPDATE accounts SET reseller_id = $1 WHERE id = $2`, otherResellerID, accountID); err != nil {
			t.Fatalf("reassign account: %v", err)
		}

		if rec := exchange(t, code); rec.Code != 401 {
			t.Errorf("out-of-scope reseller handoff should be 401, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("inactive actor cannot consume a code", func(t *testing.T) {
		inactiveActorID, _ := seedUser(t, db, "reseller")
		inactiveTenantID, _ := seedUser(t, db, "account")
		code, err := impersonation.Create(t.Context(), redis, auth.Actor{UserID: inactiveActorID}, inactiveTenantID, impersonation.DefaultTTL)
		if err != nil {
			t.Fatalf("mint handoff: %v", err)
		}
		if _, err := db.Exec(`UPDATE users SET status = 'suspended' WHERE id = $1`, inactiveActorID); err != nil {
			t.Fatalf("suspend actor: %v", err)
		}
		if rec := exchange(t, code); rec.Code != 401 {
			t.Errorf("inactive actor should be 401, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("deleted target returns not found", func(t *testing.T) {
		deletedTargetID, _ := seedUser(t, db, "account")
		code, err := impersonation.Create(t.Context(), redis, auth.Actor{UserID: ownerID}, deletedTargetID, impersonation.DefaultTTL)
		if err != nil {
			t.Fatalf("mint handoff: %v", err)
		}
		if _, err := db.Exec(`UPDATE users SET status = 'deleted' WHERE id = $1`, deletedTargetID); err != nil {
			t.Fatalf("delete target: %v", err)
		}
		if rec := exchange(t, code); rec.Code != 404 {
			t.Errorf("deleted target should be 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("suspended target cannot receive a session", func(t *testing.T) {
		suspendedTargetID, _ := seedUser(t, db, "account")
		code, err := impersonation.Create(t.Context(), redis, auth.Actor{UserID: ownerID}, suspendedTargetID, impersonation.DefaultTTL)
		if err != nil {
			t.Fatalf("mint handoff: %v", err)
		}
		if _, err := db.Exec(`UPDATE users SET status = 'suspended' WHERE id = $1`, suspendedTargetID); err != nil {
			t.Fatalf("suspend target: %v", err)
		}
		if rec := exchange(t, code); rec.Code != 403 {
			t.Errorf("suspended target should be 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestAdminImpersonateReturnsHandoff_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	defer db.Close()    //nolint:errcheck
	defer redis.Close() //nolint:errcheck

	cfg := config.Load()
	cfg.AccountPublicURL = "https://account.example"
	cfg.AdminPublicURL = "https://admin.example"

	_, ownerName := seedUser(t, db, "owner")
	tenantID, _ := seedUser(t, db, "account")

	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})

	// Log in as the owner to obtain a JWT for the admin endpoint.
	loginBody, _ := json.Marshal(map[string]string{"username": ownerName, "password": "testpass123"})
	loginReq := httptest.NewRequest("POST", "/api/auth/login", bytes.NewBuffer(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("owner login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var login struct {
		Data struct {
			AccessToken string `json:"access_token"`
		} `json:"data"`
	}
	json.NewDecoder(loginRec.Body).Decode(&login) //nolint:errcheck

	// Owner impersonates the tenant -> expect a handoff code + account URL.
	impReq := httptest.NewRequest("POST", "/api/admin/impersonate/"+tenantID.String(), nil)
	impReq.Header.Set("Authorization", "Bearer "+login.Data.AccessToken)
	impRec := httptest.NewRecorder()
	router.ServeHTTP(impRec, impReq)
	if impRec.Code != 200 {
		t.Fatalf("admin impersonate expected 200, got %d: %s", impRec.Code, impRec.Body.String())
	}
	var imp struct {
		Data struct {
			HandoffCode string `json:"handoff_code"`
			AccountURL  string `json:"account_url"`
		} `json:"data"`
	}
	json.NewDecoder(impRec.Body).Decode(&imp) //nolint:errcheck
	if imp.Data.HandoffCode == "" {
		t.Fatal("expected a handoff_code")
	}
	if imp.Data.AccountURL != "https://account.example" {
		t.Errorf("expected account_url, got %q", imp.Data.AccountURL)
	}

	// The code must round-trip through the exchange to the tenant.
	exBody, _ := json.Marshal(map[string]string{"code": imp.Data.HandoffCode})
	exReq := httptest.NewRequest("POST", "/api/auth/impersonation-handoff", bytes.NewBuffer(exBody))
	exReq.Header.Set("Content-Type", "application/json")
	exRec := httptest.NewRecorder()
	router.ServeHTTP(exRec, exReq)
	if exRec.Code != 200 {
		t.Fatalf("exchange of admin-minted code expected 200, got %d: %s", exRec.Code, exRec.Body.String())
	}
	var ex struct {
		Data struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		} `json:"data"`
	}
	json.NewDecoder(exRec.Body).Decode(&ex) //nolint:errcheck
	if ex.Data.User.ID != tenantID.String() {
		t.Errorf("expected tenant %s, got %s", tenantID, ex.Data.User.ID)
	}

	// userRepo sanity: the seeded tenant exists (guards a silent seed
	// failure from masking the assertions above).
	if u, _ := repo.NewUserRepo(db).FindByID(t.Context(), tenantID); u == nil {
		t.Fatal("seeded tenant vanished")
	}

	t.Run("account URL must be configured before minting", func(t *testing.T) {
		missingAccountCfg := config.Load()
		missingAccountCfg.AccountPublicURL = ""
		missingAccountCfg.AdminPublicURL = "https://admin.example"
		missingAccountRouter := NewRouter(Deps{DB: db, Redis: redis, Config: missingAccountCfg})

		req := httptest.NewRequest("POST", "/api/admin/impersonate/"+tenantID.String(), nil)
		req.Header.Set("Authorization", "Bearer "+login.Data.AccessToken)
		rec := httptest.NewRecorder()
		missingAccountRouter.ServeHTTP(rec, req)
		if rec.Code != 503 {
			t.Fatalf("missing account URL expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("admin return URL must be configured for owners", func(t *testing.T) {
		missingAdminCfg := config.Load()
		missingAdminCfg.PublicURL = ""
		missingAdminCfg.AdminPublicURL = ""
		missingAdminCfg.AccountPublicURL = "https://account.example"
		missingAdminRouter := NewRouter(Deps{DB: db, Redis: redis, Config: missingAdminCfg})

		req := httptest.NewRequest("POST", "/api/admin/impersonate/"+tenantID.String(), nil)
		req.Header.Set("Authorization", "Bearer "+login.Data.AccessToken)
		rec := httptest.NewRecorder()
		missingAdminRouter.ServeHTTP(rec, req)
		if rec.Code != 503 {
			t.Fatalf("missing admin URL expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}
