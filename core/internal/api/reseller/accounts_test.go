package reseller_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	_ "github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/api/reseller"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

const testSecret = "test-secret"

func setupRouter(t *testing.T) (*chi.Mux, *sql.DB, uuid.UUID) {
	r, db, ownerID, _ := setupRouterWithEvents(t)
	return r, db, ownerID
}

func setupRouterWithEvents(t *testing.T) (*chi.Mux, *sql.DB, uuid.UUID, *service.EventDispatcher) {
	t.Helper()

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}

	userRepo := repo.NewUserRepo(db)
	owner, _ := userRepo.FindByUsername(t.Context(), "test-reseller-owner")
	if owner == nil {
		hash, _ := auth.HashPassword("testpass")
		owner = &models.User{
			Email: "reseller-owner@test.local", Username: "test-reseller-owner",
			PasswordHash: hash, Role: models.RoleOwner,
			DisplayName: "Test Owner", Status: models.StatusActive,
		}
		userRepo.Create(t.Context(), owner) //nolint:errcheck
	}

	// Account creation places the new tenant on an eligible node, so one
	// must exist with a fresh health row or the create returns 409.
	seedEligibleNode(t, db)

	cfg := config.Load()
	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{testSecret}, userRepo, nil))
	r.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller))
	audit := service.NewAuditLogger(db)
	events := service.NewEventDispatcher()
	handler := reseller.NewHandler(db, cfg, audit, events)
	handler.Routes(r)
	handler.PanelRoutes(r)

	return r, db, owner.ID, events
}

func seedEligibleNode(t *testing.T, db *sql.DB) {
	t.Helper()
	n := &models.Node{
		Name:        "reseller-test-node-" + uuid.New().String()[:8],
		Hostname:    "reseller-test-host",
		IPAddress:   "10.0.0.51",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 1000,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	if err := repo.NewNodeRepo(db).Create(t.Context(), n); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	if err := repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{NodeID: n.ID}); err != nil {
		t.Fatalf("seed node_health: %v", err)
	}
}

func makeToken(t *testing.T, id uuid.UUID, role string) string {
	t.Helper()
	token, _ := auth.GenerateAccessToken(testSecret, 15*time.Minute, id, "x@x.com", "x", role, 0)
	return token
}

func TestResellerAccounts_CRUD(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupRouter(t)
	defer db.Close() //nolint:errcheck
	token := makeToken(t, ownerID, "owner")

	suffix := uuid.New().String()[:8]
	var accountID string

	t.Run("create account", func(t *testing.T) {
		body, _ := json.Marshal(map[string]interface{}{
			"username":     "acc-" + suffix,
			"email":        "acc-" + suffix + "@test.local",
			"password":     "testpass123",
			"display_name": "Test Account",
			"main_domain":  suffix + ".example.com",
		})
		req := httptest.NewRequest("POST", "/accounts", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data struct {
				Account struct {
					ID string `json:"id"`
				} `json:"account"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		accountID = resp.Data.Account.ID
	})

	t.Run("list accounts", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/accounts", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})

	t.Run("get account", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/accounts/"+accountID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("suspend account", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/accounts/"+accountID+"/suspend", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("activate account", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/accounts/"+accountID+"/activate", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("set app connection", func(t *testing.T) {
		body, _ := json.Marshal(map[string]interface{}{
			"protocol":  "ftp",
			"host":      "ftp.example.com",
			"port":      21,
			"username":  "ftpuser",
			"password":  "ftppass",
			"root_path": "/home/ftpuser",
		})
		req := httptest.NewRequest("PUT", "/accounts/"+accountID+"/connections/file-manager", bytes.NewBuffer(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list connections", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/accounts/"+accountID+"/connections", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})

	t.Run("enable app", func(t *testing.T) {
		body := `{"enabled":true}`
		req := httptest.NewRequest("PUT", "/accounts/"+accountID+"/apps/file-manager", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("list apps", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/accounts/"+accountID+"/apps", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})
}

func TestResellerAssignPlanUpdatesUserAndEmits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID, events := setupRouterWithEvents(t)
	defer db.Close() //nolint:errcheck

	resellerID := uuid.New()
	accountUserID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'reseller', 'active')`,
		resellerID, "rs-"+uuid.NewString()[:8], "rs-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatalf("seed reseller: %v", err)
	}
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		accountUserID, "ra-"+uuid.NewString()[:8], "ra-"+uuid.NewString()[:8]+"@example.test")
	if err != nil {
		t.Fatalf("seed account user: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain)
		VALUES ($1, $2, $3, 'active', $4)`,
		accountID, accountUserID, resellerID, "ra-"+uuid.NewString()[:8]+".test")
	if err != nil {
		t.Fatalf("seed account: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", resellerID, accountUserID)
	})

	plan := &models.Plan{Name: "Reseller Plan " + uuid.NewString()[:8], BandwidthMB: 2048, CreatedBy: &resellerID}
	if err := repo.NewPlanRepo(db).Create(t.Context(), plan); err != nil {
		t.Fatalf("create reseller plan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("UPDATE accounts SET plan_id = NULL WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", plan.ID)
	})

	var emitted atomic.Int64
	events.On(service.EventAccountUpdated, func(_ context.Context, e service.Event) {
		if e.AccountID == accountID {
			emitted.Add(1)
		}
	})

	body, _ := json.Marshal(map[string]string{"plan_id": plan.ID.String()})
	req := httptest.NewRequest("PUT", "/accounts/"+accountID.String()+"/plan", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+makeToken(t, resellerID, "reseller"))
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

	systemPlan := &models.Plan{Name: "System Plan " + uuid.NewString()[:8], BandwidthMB: 4096}
	if err := repo.NewPlanRepo(db).Create(t.Context(), systemPlan); err != nil {
		t.Fatalf("create system plan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("UPDATE accounts SET plan_id = NULL WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", systemPlan.ID)
	})
	body, _ = json.Marshal(map[string]string{"plan_id": systemPlan.ID.String()})
	req = httptest.NewRequest("PUT", "/accounts/"+accountID.String()+"/plan", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+makeToken(t, resellerID, "reseller"))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("expected 403 for system plan assignment, got %d: %s", rec.Code, rec.Body.String())
	}

	ownerBody, _ := json.Marshal(map[string]string{"plan_id": systemPlan.ID.String()})
	req = httptest.NewRequest("PUT", "/accounts/"+accountID.String()+"/plan", bytes.NewBuffer(ownerBody))
	req.Header.Set("Authorization", "Bearer "+makeToken(t, ownerID, "owner"))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected owner override 200, got %d: %s", rec.Code, rec.Body.String())
	}
}
