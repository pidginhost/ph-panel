package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// skipIfNoServices skips the test if PostgreSQL and Redis are not available.
func skipIfNoServices(t *testing.T) (*sql.DB, *redis_store.Store) {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379/0"
	}

	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: cannot connect to postgres: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}

	redis, err := redis_store.Connect(redisURL)
	if err != nil {
		t.Skipf("skipping: redis not available: %v", err)
	}

	return db, redis
}

func TestAuthLogin_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}

	db, redis := skipIfNoServices(t)
	defer db.Close()    //nolint:errcheck
	defer redis.Close() //nolint:errcheck

	cfg := config.Load()
	userRepo := repo.NewUserRepo(db)

	// Ensure test user exists
	existing, _ := userRepo.FindByEmail(t.Context(), "test-auth@phpanel.local")
	if existing == nil {
		hash, _ := auth.HashPassword("testpass123")
		testUser := &models_stub{
			Email:        "test-auth@phpanel.local",
			Username:     "test-auth",
			PasswordHash: hash,
			Role:         "owner",
			DisplayName:  "Test Auth",
			Status:       "active",
		}
		// No ON CONFLICT: users has no unique constraint on email (only a
		// partial unique index on username WHERE status<>'deleted'), so
		// ON CONFLICT (email) errors and the insert is silently dropped.
		// The existing == nil guard above already makes this idempotent.
		if _, err := db.Exec(
			`INSERT INTO users (email, username, password_hash, role, display_name, status)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			testUser.Email, testUser.Username, testUser.PasswordHash,
			testUser.Role, testUser.DisplayName, testUser.Status,
		); err != nil {
			t.Fatalf("seed auth user: %v", err)
		}
	}

	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})

	t.Run("successful login", func(t *testing.T) {
		body := `{"username":"test-auth","password":"testpass123"}`
		req := httptest.NewRequest("POST", "/api/auth/login", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 200 {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp struct {
			Data struct {
				AccessToken  string `json:"access_token"`
				RefreshToken string `json:"refresh_token"`
				User         struct {
					Email string `json:"email"`
					Role  string `json:"role"`
				} `json:"user"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck

		if resp.Data.AccessToken == "" {
			t.Error("expected access_token")
		}
		if resp.Data.RefreshToken == "" {
			t.Error("expected refresh_token")
		}
		if resp.Data.User.Role != "owner" {
			t.Errorf("expected role owner, got %s", resp.Data.User.Role)
		}
	})

	t.Run("wrong password", func(t *testing.T) {
		body := `{"username":"test-auth","password":"wrongpass"}`
		req := httptest.NewRequest("POST", "/api/auth/login", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 401 {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})

	t.Run("nonexistent user", func(t *testing.T) {
		body := `{"username":"nobody","password":"x"}`
		req := httptest.NewRequest("POST", "/api/auth/login", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 401 {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})

	t.Run("missing fields", func(t *testing.T) {
		body := `{"username":""}`
		req := httptest.NewRequest("POST", "/api/auth/login", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != 422 {
			t.Fatalf("expected 422, got %d", rec.Code)
		}
	})

	t.Run("refresh token flow", func(t *testing.T) {
		// Login first
		loginBody := `{"username":"test-auth","password":"testpass123"}`
		loginReq := httptest.NewRequest("POST", "/api/auth/login", bytes.NewBufferString(loginBody))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		router.ServeHTTP(loginRec, loginReq)

		var loginResp struct {
			Data struct {
				RefreshToken string `json:"refresh_token"`
			} `json:"data"`
		}
		json.NewDecoder(loginRec.Body).Decode(&loginResp) //nolint:errcheck

		// Refresh
		refreshBody, _ := json.Marshal(map[string]string{
			"refresh_token": loginResp.Data.RefreshToken,
		})
		refreshReq := httptest.NewRequest("POST", "/api/auth/refresh", bytes.NewBuffer(refreshBody))
		refreshReq.Header.Set("Content-Type", "application/json")
		refreshRec := httptest.NewRecorder()
		router.ServeHTTP(refreshRec, refreshReq)

		if refreshRec.Code != 200 {
			t.Fatalf("refresh expected 200, got %d: %s", refreshRec.Code, refreshRec.Body.String())
		}

		// Old refresh token should be revoked
		refreshReq2 := httptest.NewRequest("POST", "/api/auth/refresh", bytes.NewBuffer(refreshBody))
		refreshReq2.Header.Set("Content-Type", "application/json")
		refreshRec2 := httptest.NewRecorder()
		router.ServeHTTP(refreshRec2, refreshReq2)

		if refreshRec2.Code != 401 {
			t.Fatalf("reuse of old refresh token should return 401, got %d", refreshRec2.Code)
		}
	})

	t.Run("logout revokes refresh token", func(t *testing.T) {
		// Login
		loginBody := `{"username":"test-auth","password":"testpass123"}`
		loginReq := httptest.NewRequest("POST", "/api/auth/login", bytes.NewBufferString(loginBody))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		router.ServeHTTP(loginRec, loginReq)

		var loginResp struct {
			Data struct {
				RefreshToken string `json:"refresh_token"`
			} `json:"data"`
		}
		json.NewDecoder(loginRec.Body).Decode(&loginResp) //nolint:errcheck

		// Logout
		logoutBody, _ := json.Marshal(map[string]string{
			"refresh_token": loginResp.Data.RefreshToken,
		})
		logoutReq := httptest.NewRequest("POST", "/api/auth/logout", bytes.NewBuffer(logoutBody))
		logoutReq.Header.Set("Content-Type", "application/json")
		logoutRec := httptest.NewRecorder()
		router.ServeHTTP(logoutRec, logoutReq)

		if logoutRec.Code != 200 {
			t.Fatalf("logout expected 200, got %d", logoutRec.Code)
		}

		// Refresh should fail
		refreshReq := httptest.NewRequest("POST", "/api/auth/refresh", bytes.NewBuffer(logoutBody))
		refreshReq.Header.Set("Content-Type", "application/json")
		refreshRec := httptest.NewRecorder()
		router.ServeHTTP(refreshRec, refreshReq)

		if refreshRec.Code != 401 {
			t.Fatalf("refresh after logout should return 401, got %d", refreshRec.Code)
		}
	})
}

type models_stub struct {
	Email        string
	Username     string
	PasswordHash string
	Role         string
	DisplayName  string
	Status       string
}

// A suspended account answers like any other account until the password
// is right, so its status cannot be probed by username alone.
func TestAuthLogin_SuspendedAccountNeedsPassword_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() {
		_ = redis.Close()
		_ = db.Close()
	})
	userID, username := seedUser(t, db, "owner")
	if _, err := db.Exec(`UPDATE users SET status = 'suspended' WHERE id = $1`, userID); err != nil {
		t.Fatalf("suspend user: %v", err)
	}
	router := NewRouter(Deps{DB: db, Redis: redis, Config: config.Load()})
	const ip = "198.51.100.77"
	// A suspended sign-in never clears this shared Redis counter.
	t.Cleanup(func() {
		require.NoError(t, redis.ResetLoginFailures(context.Background(), ip, username))
	})
	require.NoError(t, redis.ResetLoginFailures(t.Context(), ip, username))
	assertFailures := func(want int64) {
		t.Helper()
		failures, err := redis.LoginFailures(t.Context(), ip)
		require.NoError(t, err)
		require.Equal(t, want, failures)
	}
	assertFailures(0)

	attempt := func(password string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]string{"username": username, "password": password})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":4000"
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := attempt("wrong-password"); rec.Code != 401 || !bytes.Contains(rec.Body.Bytes(), []byte("invalid_credentials")) {
		t.Fatalf("wrong password on a suspended account: %d %s, want 401 invalid_credentials", rec.Code, rec.Body.String())
	}
	assertFailures(1)
	// Correct passwords neither consume nor clear the remaining budget.
	for range loginMaxFailures + 1 {
		if rec := attempt("testpass123"); rec.Code != 403 || !bytes.Contains(rec.Body.Bytes(), []byte("account_suspended")) {
			t.Fatalf("right password on a suspended account: %d %s, want 403 account_suspended", rec.Code, rec.Body.String())
		}
		assertFailures(1)
	}
	for failures := 2; failures <= loginMaxFailures; failures++ {
		rec := attempt("wrong-password")
		require.Equal(t, http.StatusUnauthorized, rec.Code)
		require.Contains(t, rec.Body.String(), "invalid_credentials")
		assertFailures(int64(failures))
	}
	for _, password := range []string{"wrong-password", "testpass123"} {
		rec := attempt(password)
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		require.Contains(t, rec.Body.String(), "too many failed attempts")
		assertFailures(int64(loginMaxFailures))
	}
}
