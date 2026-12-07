package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"time"

	"github.com/pidginhost/ph-panel/core/internal/appmanifest"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// validManifest returns a minimal valid appmanifest.Manifest for tests.
func validManifest(slug string) appmanifest.Manifest {
	return appmanifest.Manifest{
		Slug:    slug,
		Name:    "Test App",
		Version: "1.0.0",
		Fetch: appmanifest.Fetch{
			URL:    "https://example.com/app.tar.gz",
			SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
		Setup: "echo installed",
	}
}

// TestCreateAppRejectsInvalidManifest verifies that an invalid manifest
// (bad sha256) results in a 400 response.
func TestCreateAppRejectsInvalidManifest(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	m := validManifest("bad-sha-app")
	m.Fetch.SHA256 = "not-a-valid-sha256" // deliberately broken

	payload := map[string]any{"manifest": m}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("POST", "/apps", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 400 {
		t.Fatalf("expected 400 for invalid manifest, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestCreateAndListApp verifies that a valid app can be created (201)
// and subsequently appears in the list (GET /apps).
func TestCreateAndListApp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	slug := "test-app-" + uuid.NewString()[:8]
	m := validManifest(slug)
	enabled := true
	payload := map[string]any{"manifest": m, "enabled": enabled}
	body, _ := json.Marshal(payload)

	// Create
	req := httptest.NewRequest("POST", "/apps", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 201 {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var createResp struct {
		Data models.AppCatalog `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&createResp); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if createResp.Data.Slug != slug {
		t.Errorf("slug = %s, want %s", createResp.Data.Slug, slug)
	}
	if createResp.Data.ID == uuid.Nil {
		t.Error("expected non-nil ID from create")
	}

	t.Cleanup(func() {
		db.Exec("DELETE FROM app_catalog WHERE id = $1", createResp.Data.ID) //nolint:errcheck
	})

	// List
	req = httptest.NewRequest("GET", "/apps", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200 on list, got %d: %s", rec.Code, rec.Body.String())
	}

	var listResp struct {
		Data []models.AppCatalog `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	found := false
	for _, app := range listResp.Data {
		if app.Slug == slug {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("created app with slug %q not found in list", slug)
	}
}

// TestCreateDuplicateSlug409 verifies that creating an app with a slug
// that already exists returns 409 Conflict.
func TestCreateDuplicateSlug409(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	slug := "dup-slug-" + uuid.NewString()[:8]
	m := validManifest(slug)
	payload := map[string]any{"manifest": m}
	body, _ := json.Marshal(payload)

	// First create — should succeed.
	req := httptest.NewRequest("POST", "/apps", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 201 {
		t.Fatalf("expected 201 on first create, got %d: %s", rec.Code, rec.Body.String())
	}

	var createResp struct {
		Data models.AppCatalog `json:"data"`
	}
	json.NewDecoder(rec.Body).Decode(&createResp) //nolint:errcheck
	t.Cleanup(func() {
		db.Exec("DELETE FROM app_catalog WHERE id = $1", createResp.Data.ID) //nolint:errcheck
	})

	// Second create with same slug — should return 409.
	body, _ = json.Marshal(payload)
	req = httptest.NewRequest("POST", "/apps", bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 409 {
		t.Fatalf("expected 409 on duplicate slug, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestUpdateAppNotFound404 verifies that updating a non-existent app
// returns 404.
func TestUpdateAppNotFound404(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nonExistentID := uuid.New().String()
	m := validManifest("nonexistent-app-slug")
	payload := map[string]any{"manifest": m}
	body, _ := json.Marshal(payload)

	req := httptest.NewRequest("PUT", "/apps/"+nonExistentID, bytes.NewBuffer(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 404 {
		t.Fatalf("expected 404 for update of nonexistent app, got %d: %s", rec.Code, rec.Body.String())
	}
}

// TestDeleteApp204 verifies that an existing app can be deleted and
// returns 204.
func TestDeleteApp204(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	// Seed an app directly.
	slug := "del-app-" + uuid.NewString()[:8]
	appRepo := repo.NewAppCatalogRepo(db)
	rec := &models.AppCatalog{
		Slug:     slug,
		Name:     "Delete Me",
		Version:  "1.0.0",
		Enabled:  true,
		Manifest: validManifest(slug),
	}
	if err := appRepo.Create(t.Context(), rec); err != nil {
		t.Fatalf("seed app: %v", err)
	}

	req := httptest.NewRequest("DELETE", "/apps/"+rec.ID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	httpRec := httptest.NewRecorder()
	router.ServeHTTP(httpRec, req)

	if httpRec.Code != 204 {
		t.Fatalf("expected 204 on delete, got %d: %s", httpRec.Code, httpRec.Body.String())
	}
}

// TestNonOwnerForbidden verifies that a non-owner (account-level) token
// cannot access any /apps endpoint (group middleware returns 403).
func TestNonOwnerForbidden(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, _ := setupTestRouter(t)

	// Seed a real account-role user so Authenticator can look them up in DB.
	userRepo := repo.NewUserRepo(db)
	suffix := uuid.NewString()[:8]
	accountUser, _ := userRepo.FindByUsername(t.Context(), "test-account-user-"+suffix)
	if accountUser == nil {
		hash, _ := auth.HashPassword("testpass")
		accountUser = &models.User{
			Email:        "account-user-" + suffix + "@test.local",
			Username:     "test-account-user-" + suffix,
			PasswordHash: hash,
			Role:         models.RoleAccount,
			DisplayName:  "Test Account User",
			Status:       models.StatusActive,
		}
		userRepo.Create(t.Context(), accountUser) //nolint:errcheck
	}
	t.Cleanup(func() {
		db.Exec("DELETE FROM users WHERE id = $1", accountUser.ID) //nolint:errcheck
	})

	nonOwnerToken, _ := auth.GenerateAccessToken("test-secret", 15*time.Minute, accountUser.ID,
		accountUser.Email, accountUser.Username, string(accountUser.Role), 0)

	req := httptest.NewRequest("GET", "/apps", nil)
	req.Header.Set("Authorization", "Bearer "+nonOwnerToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != 403 {
		t.Fatalf("expected 403 for non-owner token, got %d: %s", rec.Code, rec.Body.String())
	}
}
