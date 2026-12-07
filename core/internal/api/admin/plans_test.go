package admin_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	_ "github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

var (
	adminTestMigrateOnce sync.Once
	adminTestMigrateErr  error
)

// adminTestMigrationsDir resolves the migrations directory from the
// running test's working directory (core/internal/api/admin). The
// embedded migrations live at core/migrations.
func adminTestMigrationsDir() (string, error) {
	for _, candidate := range []string{"../../../migrations", "../../../../core/migrations"} {
		if stat, err := os.Stat(candidate); err == nil && stat.IsDir() {
			return candidate, nil
		}
	}
	wd, _ := os.Getwd()
	return "", fmt.Errorf("admin test migrations directory not found relative to %s", wd)
}

func ensureAdminTestSchema(t *testing.T, dsn string) {
	t.Helper()
	adminTestMigrateOnce.Do(func() {
		dir, err := adminTestMigrationsDir()
		if err != nil {
			adminTestMigrateErr = err
			return
		}
		if err := coredb.RunMigrations(dsn, os.DirFS(dir)); err != nil {
			adminTestMigrateErr = fmt.Errorf("run migrations from %s: %w", dir, err)
		}
	})
	if adminTestMigrateErr != nil {
		t.Fatalf("admin test DB migration failed: %v", adminTestMigrateErr)
	}
}

func setupTestRouter(t *testing.T) (*chi.Mux, *sql.DB, uuid.UUID) {
	r, db, id, _, _ := setupTestRouterFull(t)
	return r, db, id
}

// setupTestRouterWithEvents returns the same trio plus the
// EventDispatcher wired into the handler. Used by orphan-adopt tests
// that need to assert architectural invariants on event flow (e.g.
// "adopting a domain MUST NOT dispatch EventDomainCreated").
func setupTestRouterWithEvents(t *testing.T) (*chi.Mux, *sql.DB, uuid.UUID, *service.EventDispatcher) {
	r, db, id, events, _ := setupTestRouterFull(t)
	return r, db, id, events
}

// setupTestRouterFull additionally exposes the AuditLogger wired into
// the handler so tests can Flush() async audit writes instead of
// sleeping (the sleep was a CI flake: TestAuditLogs_WrittenByHandlers).
func setupTestRouterFull(t *testing.T) (*chi.Mux, *sql.DB, uuid.UUID, *service.EventDispatcher, *service.AuditLogger) {
	t.Helper()
	return setupTestRouterWith(t, nil)
}

// setupTestRouterWith lets a test adjust the handler before its routes are
// mounted, for example to route agent calls to a fake agent.
func setupTestRouterWith(t *testing.T, configure func(*admin.Handler)) (*chi.Mux, *sql.DB, uuid.UUID, *service.EventDispatcher, *service.AuditLogger) {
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
	// Registered here rather than deferred by each caller: a test function's
	// defers run before its t.Cleanup functions, so a deferred close ran
	// before every fixture delete and each delete then failed silently
	// against a closed pool. The rows survived, and the next run against the
	// same database tripped over its own leftovers.
	t.Cleanup(func() { _ = db.Close() })

	ensureAdminTestSchema(t, dbURL)

	// Get or create test owner
	userRepo := repo.NewUserRepo(db)
	owner, _ := userRepo.FindByUsername(t.Context(), "test-admin-owner")
	if owner == nil {
		hash, _ := auth.HashPassword("testpass")
		owner = &models.User{
			Email: "test-admin-owner@test.local", Username: "test-admin-owner",
			PasswordHash: hash, Role: models.RoleOwner,
			DisplayName: "Test Owner", Status: models.StatusActive,
		}
		userRepo.Create(t.Context(), owner) //nolint:errcheck
	}

	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, userRepo, nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	audit := service.NewAuditLogger(db)
	events := service.NewEventDispatcher()
	// Test EncryptionKey is a fixed 32-byte hex so AlertChannelRepo can
	// encrypt/decrypt config_enc round-trips during integration tests.
	// 64 hex chars = 32 bytes per crypto.Encrypt's contract.
	cfg := &config.Config{
		EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		// Match the production default so fleet-health freshness logic is
		// exercised; a zero window flags every heartbeat as stale.
		HeartbeatStaleAfter: 30 * time.Second,
	}
	handler := admin.NewHandler(db, cfg, audit, events, nil, nil)
	if configure != nil {
		configure(handler)
	}
	handler.Routes(r)
	handler.ArchiveRoutes(r)

	return r, db, owner.ID, events, audit
}

func ownerToken(t *testing.T, ownerID uuid.UUID) string {
	t.Helper()
	token, _ := auth.GenerateAccessToken("test-secret", 15*time.Minute, ownerID,
		"test-admin-owner@test.local", "test-admin-owner", "owner", 0)
	return token
}

func TestPlans_CRUD(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	var planID string

	t.Run("create plan", func(t *testing.T) {
		body := `{"name":"Test Plan","description":"test","disk_space_mb":1024,"max_domains":5,"max_email_accounts":10,"apps_enabled":["file-manager"]}`
		req := httptest.NewRequest("POST", "/plans", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		planID = resp.Data.ID
		if resp.Data.Name != "Test Plan" {
			t.Errorf("name = %s, want Test Plan", resp.Data.Name)
		}
	})

	t.Run("list plans", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/plans", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})

	t.Run("get plan", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/plans/"+planID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("update plan", func(t *testing.T) {
		body := `{"name":"Updated Plan","description":"updated","disk_space_mb":2048,"max_domains":10,"max_email_accounts":20,"apps_enabled":["file-manager","db-manager"]}`
		req := httptest.NewRequest("PUT", "/plans/"+planID, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("delete plan", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/plans/"+planID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("create plan missing name", func(t *testing.T) {
		body := `{"description":"no name"}`
		req := httptest.NewRequest("POST", "/plans", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d", rec.Code)
		}
	})

	t.Run("get nonexistent plan", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/plans/"+uuid.New().String(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 404 {
			t.Fatalf("expected 404, got %d", rec.Code)
		}
	})

	t.Run("unauthenticated request", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/plans", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 401 {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})
}

func TestAdminPlansPersistQuotaAndLVEFields(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	body, _ := json.Marshal(map[string]interface{}{
		"name":                   "Quota Plan " + uuid.NewString()[:8],
		"description":            "full quota surface",
		"disk_space_mb":          2048,
		"bandwidth_mb":           40960,
		"memory_mb":              1536,
		"cpu_cores":              2,
		"max_domains":            5,
		"max_subdomains":         25,
		"max_parked_domains":     3,
		"max_email_accounts":     15,
		"max_email_forwarders":   20,
		"max_email_lists":        4,
		"email_quota_mb":         512,
		"outbound_mail_per_hour": 150,
		"max_databases":          8,
		"max_database_users":     9,
		"cpu_limit":              1200,
		"pmem_mb":                2048,
		"vmem_mb":                4096,
		"max_entry_procs":        30,
		"nproc":                  180,
		"io_limit":               20480,
		"iops_limit":             2000,
		"inodes_soft":            100000,
		"inodes_hard":            120000,
		"mysql_cpu_limit":        300,
		"mysql_io_limit":         4096,
		"dedicated_ip":           true,
	})
	req := httptest.NewRequest("POST", "/plans", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 201 {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data models.Plan `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", resp.Data.ID)
	})
	if resp.Data.MemoryMB != 1536 || resp.Data.CPUCores != 2 ||
		resp.Data.MaxParkedDomains != 3 || resp.Data.MaxEmailLists != 4 ||
		resp.Data.EmailQuotaMB != 512 || resp.Data.CPULimit != 1200 ||
		resp.Data.PmemMB != 2048 || resp.Data.IOPSLimit != 2000 ||
		!resp.Data.DedicatedIP {
		t.Fatalf("quota/LVE fields not persisted on create: %#v", resp.Data)
	}

	partialUpdate, _ := json.Marshal(map[string]interface{}{
		"name":                   resp.Data.Name + " no-lve",
		"disk_space_mb":          1024,
		"bandwidth_mb":           20480,
		"memory_mb":              768,
		"cpu_cores":              1,
		"max_domains":            2,
		"max_subdomains":         10,
		"max_parked_domains":     1,
		"max_email_accounts":     7,
		"max_email_forwarders":   9,
		"max_email_lists":        2,
		"email_quota_mb":         256,
		"outbound_mail_per_hour": 75,
		"max_databases":          3,
		"max_database_users":     4,
	})
	req = httptest.NewRequest("PUT", "/plans/"+resp.Data.ID.String(), bytes.NewBuffer(partialUpdate))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200 for partial LVE update, got %d: %s", rec.Code, rec.Body.String())
	}
	var partial struct {
		Data models.Plan `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&partial); err != nil {
		t.Fatalf("decode partial update response: %v", err)
	}
	if partial.Data.CPULimit != 1200 || partial.Data.PmemMB != 2048 ||
		partial.Data.VmemMB != 4096 || partial.Data.MaxEntryProcs != 30 ||
		partial.Data.Nproc != 180 || partial.Data.IOLimit != 20480 ||
		partial.Data.IOPSLimit != 2000 || partial.Data.InodesSoft != 100000 ||
		partial.Data.InodesHard != 120000 || partial.Data.MysqlCPULimit != 300 ||
		partial.Data.MysqlIOLimit != 4096 || !partial.Data.DedicatedIP {
		t.Fatalf("omitted LVE fields were not preserved: %#v", partial.Data)
	}

	update, _ := json.Marshal(map[string]interface{}{
		"name":                   resp.Data.Name + " updated",
		"disk_space_mb":          1024,
		"bandwidth_mb":           20480,
		"memory_mb":              768,
		"cpu_cores":              1,
		"max_domains":            2,
		"max_subdomains":         10,
		"max_parked_domains":     1,
		"max_email_accounts":     7,
		"max_email_forwarders":   9,
		"max_email_lists":        2,
		"email_quota_mb":         256,
		"outbound_mail_per_hour": 75,
		"max_databases":          3,
		"max_database_users":     4,
		"cpu_limit":              800,
		"pmem_mb":                1024,
		"vmem_mb":                2048,
		"max_entry_procs":        15,
		"nproc":                  90,
		"io_limit":               10240,
		"iops_limit":             1000,
		"inodes_soft":            50000,
		"inodes_hard":            60000,
		"mysql_cpu_limit":        150,
		"mysql_io_limit":         2048,
		"dedicated_ip":           false,
	})
	req = httptest.NewRequest("PUT", "/plans/"+resp.Data.ID.String(), bytes.NewBuffer(update))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var updated struct {
		Data models.Plan `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&updated); err != nil {
		t.Fatalf("decode update response: %v", err)
	}
	if updated.Data.MemoryMB != 768 || updated.Data.CPUCores != 1 ||
		updated.Data.MaxParkedDomains != 1 || updated.Data.MaxEmailLists != 2 ||
		updated.Data.EmailQuotaMB != 256 || updated.Data.CPULimit != 800 ||
		updated.Data.PmemMB != 1024 || updated.Data.IOPSLimit != 1000 ||
		updated.Data.DedicatedIP {
		t.Fatalf("quota/LVE fields not persisted on update: %#v", updated.Data)
	}

	negative, _ := json.Marshal(map[string]interface{}{
		"name":      updated.Data.Name,
		"cpu_limit": -1,
	})
	req = httptest.NewRequest("PUT", "/plans/"+resp.Data.ID.String(), bytes.NewBuffer(negative))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != 422 {
		t.Fatalf("expected 422 for negative LVE value, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestResellers_CRUD(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	var resellerID string

	// Reseller creation requires an existing plan to attach.
	resellerPlan := &models.Plan{Name: "Reseller Plan " + uuid.NewString()[:8], BandwidthMB: 8192}
	if err := repo.NewPlanRepo(db).Create(t.Context(), resellerPlan); err != nil {
		t.Fatalf("seed reseller plan: %v", err)
	}

	t.Run("create reseller", func(t *testing.T) {
		suffix := uuid.New().String()[:8]
		body := `{"username":"test-reseller-` + suffix + `","email":"reseller-` + suffix + `@test.local","password":"testpass123","display_name":"Test Reseller","plan_id":"` + resellerPlan.ID.String() + `"}`
		req := httptest.NewRequest("POST", "/resellers", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data struct {
				ID   string `json:"id"`
				Role string `json:"role"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		resellerID = resp.Data.ID
		if resp.Data.Role != "reseller" {
			t.Errorf("role = %s, want reseller", resp.Data.Role)
		}
	})

	t.Run("list resellers", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/resellers", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})

	t.Run("get reseller", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/resellers/"+resellerID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("update reseller", func(t *testing.T) {
		body := `{"display_name":"Updated Reseller"}`
		req := httptest.NewRequest("PUT", "/resellers/"+resellerID, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("delete reseller (soft)", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/resellers/"+resellerID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestStats(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	req := httptest.NewRequest("GET", "/stats", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Data statsResp `json:"data"`
	}
	json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
	// Just verify the shape — values depend on test data
	if resp.Data.TotalAccounts < 0 {
		t.Error("total_accounts should be >= 0")
	}
}

type statsResp struct {
	TotalAccounts    int   `json:"total_accounts"`
	TotalResellers   int   `json:"total_resellers"`
	TotalDiskUsedMB  int64 `json:"total_disk_used_mb"`
	TotalBandwidthMB int64 `json:"total_bandwidth_used_mb"`
}

// A plan that accounts still use is refused with the stable code the UI
// translates, and the plan stays.
func TestDeletePlanInUseAnswersStableCode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	plan := &models.Plan{Name: "in-use-" + uuid.NewString()[:8], AppsEnabled: []string{}}
	if err := repo.NewPlanRepo(db).Create(t.Context(), plan); err != nil {
		t.Fatalf("create plan: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM plans WHERE id = $1`, plan.ID) })
	nodeID := seedMigrationNode(t, db, "planuse")
	accountID := seedMigrationAccount(t, db, ownerID, nodeID, "planuse"+uuid.NewString()[:8])
	if _, err := db.Exec(`UPDATE accounts SET plan_id = $1 WHERE id = $2`, plan.ID, accountID); err != nil {
		t.Fatalf("assign plan: %v", err)
	}

	rec := doRequest(t, router, token, "DELETE", "/plans/"+plan.ID.String(), nil)
	if rec.Code != 409 {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body) != 1 || body["error"] != "plan_delete_failed" {
		t.Fatalf("body = %s, want only the code plan_delete_failed", rec.Body.String())
	}
	if got, err := repo.NewPlanRepo(db).FindByID(t.Context(), plan.ID); err != nil || got == nil {
		t.Fatalf("plan must survive a refused delete: plan=%v err=%v", got, err)
	}
}

// Plan names are unique. Reusing one on create or on rename is refused
// with the stable code the UI translates, not with a server error.
func TestPlanNameTakenAnswersStableCode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	taken := &models.Plan{Name: "taken-" + uuid.NewString()[:8], AppsEnabled: []string{}}
	other := &models.Plan{Name: "other-" + uuid.NewString()[:8], AppsEnabled: []string{}}
	for _, p := range []*models.Plan{taken, other} {
		if err := repo.NewPlanRepo(db).Create(t.Context(), p); err != nil {
			t.Fatalf("create plan: %v", err)
		}
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM plans WHERE id = $1`, p.ID) })
	}

	body := map[string]any{"name": taken.Name}
	for _, tc := range []struct{ method, path string }{
		{"POST", "/plans"},
		{"PUT", "/plans/" + other.ID.String()},
	} {
		rec := doRequest(t, router, token, tc.method, tc.path, body)
		if rec.Code != 409 || strings.TrimSpace(rec.Body.String()) != `{"error":"plan_name_taken"}` {
			t.Fatalf("%s %s: expected 409 with only plan_name_taken, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
