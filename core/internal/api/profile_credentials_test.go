package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type storedProfile struct {
	displayName  string
	email        string
	passwordHash string
}

func TestPasswordChangeRejectsLateSessions_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, sessions := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, sessions.Close()); require.NoError(t, db.Close()) })
	cfg := config.Load()
	// TOTP secrets are sealed at rest, so enrolment needs an encryption key.
	cfg.EncryptionKey = twoFactorTestKey
	cfg.EncryptionKeyPrevious = ""
	keyring, err := cfg.EncryptionKeyring()
	require.NoError(t, err)
	totpSecrets := repo.NewTOTPSecretRepo(db, keyring)
	router := NewRouter(Deps{DB: db, Redis: sessions, Config: cfg})
	userID, username := seedUser(t, db, "owner")
	current := loginSession(t, router, cfg, username, "testpass123")
	users := repo.NewUserRepo(db)
	before, err := users.FindByID(t.Context(), userID)
	require.NoError(t, err)
	key, err := auth.GenerateTOTPKey(username)
	require.NoError(t, err)
	require.NoError(t, totpSecrets.Set(t.Context(), userID, key.Secret()))
	require.NoError(t, users.EnableTOTP(t.Context(), userID, nil))
	challenge, err := auth.GenerateTwoFactorToken(cfg.JWTSecret, userID, before.SessionVersion)
	require.NoError(t, err)

	status, code := putProfile(t, router, "/api/auth/me", current.access,
		map[string]string{"password": "next-password", "current_password": "testpass123"})
	require.Equal(t, http.StatusOK, status, code)

	// An in-flight login/refresh already loaded and authenticated this old
	// snapshot, but finishes issuing its tokens after the revocation scan.
	audit := service.NewAuditLogger(db)
	t.Cleanup(audit.Flush)
	h := NewAuthHandler(users, totpSecrets, repo.NewAccountRepo(db), sessions, cfg, audit)
	rec := httptest.NewRecorder()
	h.issueTokens(rec, httptest.NewRequest(http.MethodPost, "/api/auth/login", nil), before)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var response struct {
		Data tokenResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	t.Run("late access token", func(t *testing.T) {
		require.Equal(t, http.StatusUnauthorized, serveJSON(t, router, http.MethodGet, "/api/auth/me", response.Data.AccessToken, nil).Code)
	})
	t.Run("late refresh token", func(t *testing.T) {
		body, err := json.Marshal(map[string]string{"refresh_token": response.Data.RefreshToken})
		require.NoError(t, err)
		require.Equal(t, http.StatusUnauthorized, serveJSON(t, router, http.MethodPost, "/api/auth/refresh", "", bytes.NewReader(body)).Code)
	})
	t.Run("pending second factor", func(t *testing.T) {
		code, err := totp.GenerateCode(key.Secret(), time.Now())
		require.NoError(t, err)
		body, err := json.Marshal(map[string]string{"challenge_token": challenge, "code": code})
		require.NoError(t, err)
		require.Equal(t, http.StatusUnauthorized, serveJSON(t, router, http.MethodPost, "/api/auth/verify-2fa", "", bytes.NewReader(body)).Code)
	})
	t.Run("fresh two factor login and refresh", func(t *testing.T) {
		body, err := json.Marshal(map[string]string{"username": username, "password": "next-password"})
		require.NoError(t, err)
		login := serveJSON(t, router, http.MethodPost, "/api/auth/login", "", bytes.NewReader(body))
		require.Equal(t, http.StatusOK, login.Code, login.Body.String())
		var challengeResponse struct {
			Data twoFactorChallengeResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(login.Body.Bytes(), &challengeResponse))
		require.True(t, challengeResponse.Data.Requires2FA)
		code, err := totp.GenerateCode(key.Secret(), time.Now())
		require.NoError(t, err)
		body, err = json.Marshal(map[string]string{"challenge_token": challengeResponse.Data.ChallengeToken, "code": code})
		require.NoError(t, err)
		verified := serveJSON(t, router, http.MethodPost, "/api/auth/verify-2fa", "", bytes.NewReader(body))
		require.Equal(t, http.StatusOK, verified.Code, verified.Body.String())
		var fresh struct {
			Data tokenResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(verified.Body.Bytes(), &fresh))
		body, err = json.Marshal(map[string]string{"refresh_token": fresh.Data.RefreshToken})
		require.NoError(t, err)
		refreshed := serveJSON(t, router, http.MethodPost, "/api/auth/refresh", "", bytes.NewReader(body))
		require.Equal(t, http.StatusOK, refreshed.Code, refreshed.Body.String())
		require.NoError(t, json.Unmarshal(refreshed.Body.Bytes(), &fresh))
		require.Equal(t, http.StatusOK, serveJSON(t, router, http.MethodGet, "/api/auth/me", fresh.Data.AccessToken, nil).Code)
	})
}

func TestPasswordChangeSurvivesRedisFailure_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, sessions := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	cfg := config.Load()
	router := NewRouter(Deps{DB: db, Redis: sessions, Config: cfg})
	_, username := seedUser(t, db, "owner")
	current := loginSession(t, router, cfg, username, "testpass123")
	status, code := putProfile(t, router, "/api/auth/me", current.access,
		map[string]string{"password": "next-password", "current_password": "testpass123"})
	require.Equal(t, http.StatusOK, status, code)
	require.NoError(t, sessions.Close())
	require.Equal(t, http.StatusUnauthorized, serveJSON(t, router, http.MethodGet, "/api/auth/me", current.access, nil).Code,
		"a committed password change must invalidate tokens even while Redis is unavailable")
}

func TestProfilePasswordAttemptsShareLimit_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, sessions := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, sessions.Close()); require.NoError(t, db.Close()) })
	cfg := config.Load()
	router := NewRouter(Deps{DB: db, Redis: sessions, Config: cfg})
	ownerID, _ := seedUser(t, db, "owner")
	userID, username := seedUser(t, db, "account")
	seedAccount(t, db, userID, ownerID)
	current := loginSession(t, router, cfg, username, "testpass123")
	before := loadStoredProfile(t, db, userID)
	paths := []string{"/api/auth/me", "/api/account/profile"}
	for i := 0; i < 5; i++ {
		status, code := putProfile(t, router, paths[i%2], current.access,
			map[string]string{"email": "other@example.test", "current_password": "guess"})
		require.Equal(t, http.StatusForbidden, status, code)
	}
	for _, path := range paths {
		status, code := putProfile(t, router, path, current.access,
			map[string]string{"password": "next-password", "current_password": "testpass123"})
		require.Equal(t, http.StatusTooManyRequests, status, code)
	}
	require.Equal(t, before, loadStoredProfile(t, db, userID))
	status, code := putProfile(t, router, paths[0], current.access, map[string]string{"display_name": "Still editable"})
	require.Equal(t, http.StatusOK, status, code)
}

func loadStoredProfile(t *testing.T, db *sql.DB, id uuid.UUID) storedProfile {
	t.Helper()
	var p storedProfile
	if err := db.QueryRow(`SELECT display_name, email, password_hash FROM users WHERE id = $1`, id).
		Scan(&p.displayName, &p.email, &p.passwordHash); err != nil {
		t.Fatalf("load user %s: %v", id, err)
	}
	return p
}

func putProfile(t *testing.T, router http.Handler, path, token string, body map[string]string) (int, string) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}
	rec := serveJSON(t, router, http.MethodPut, path, token, bytes.NewReader(raw))
	var resp struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %s response %q: %v", path, rec.Body.String(), err)
	}
	return rec.Code, resp.Error
}

func appPanelToken(t *testing.T, router http.Handler, cfg *config.Config, session, app string) string {
	t.Helper()
	rec := serveJSON(t, router, http.MethodGet, "/api/account/apps/"+app+"/session", session, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var response struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	claims := &auth.BootstrapClaims{}
	_, err := jwt.ParseWithClaims(response.Data.Token, claims, func(*jwt.Token) (any, error) {
		return []byte(cfg.JWTSecret), nil
	}, jwt.WithAudience("bootstrap"))
	require.NoError(t, err)
	credentials, ok := claims.Credentials.(map[string]any)
	require.True(t, ok)
	panelToken, ok := credentials["api_token"].(string)
	require.True(t, ok)
	return panelToken
}

// A stolen browser session must not be enough to take an account over:
// changing the login email or password needs the current password, a
// refused change leaves every field as it was, an email change ends every
// other session, and a password change ends every session the user holds.
// Both self-service profile routes are
// covered: /api/account/profile for tenants and /api/auth/me for every
// role.
func TestProfileCredentialChanges_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	defer db.Close()    //nolint:errcheck
	defer redis.Close() //nolint:errcheck

	// App launches read the account SPA origin from configuration.
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", "https://account.example.test")
	cfg := config.Load()
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})

	routes := []struct {
		name string
		path string
		role string
	}{
		{name: "account profile", path: "/api/account/profile", role: "account"},
		{name: "auth me", path: "/api/auth/me", role: "owner"},
	}

	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {
			userID, username := seedUser(t, db, route.role)
			if route.role == "account" {
				resellerID, _ := seedUser(t, db, "owner")
				seedAccount(t, db, userID, resellerID)
			}
			before := loadStoredProfile(t, db, userID)
			laptop := loginSession(t, router, cfg, username, "testpass123")
			phone := loginSession(t, router, cfg, username, "testpass123")
			var appTokens []string
			if route.role == "account" {
				for _, app := range []string{"dns-manager", "file-manager"} {
					token := appPanelToken(t, router, cfg, laptop.access, app)
					require.Equal(t, http.StatusOK, serveJSON(t, router, http.MethodGet, route.path, token, nil).Code)
					appTokens = append(appTokens, token)
				}
			}

			refused := []struct {
				name string
				body map[string]string
				code int
				err  string
			}{
				{
					name: "password without current password",
					body: map[string]string{"display_name": "Mallory", "email": before.email, "password": "new-secret-1"},
					code: http.StatusUnprocessableEntity, err: "current_password_required",
				},
				{
					name: "password with wrong current password",
					body: map[string]string{"display_name": "Mallory", "email": before.email, "password": "new-secret-1", "current_password": "wrong-pass"},
					code: http.StatusForbidden, err: "invalid_current_password",
				},
				{
					name: "email without current password",
					body: map[string]string{"display_name": "Mallory", "email": "mallory@example.test"},
					code: http.StatusUnprocessableEntity, err: "current_password_required",
				},
				{
					name: "email with wrong current password",
					body: map[string]string{"display_name": "Mallory", "email": "mallory@example.test", "current_password": "wrong-pass"},
					code: http.StatusForbidden, err: "invalid_current_password",
				},
			}
			for _, tc := range refused {
				t.Run(tc.name, func(t *testing.T) {
					code, errCode := putProfile(t, router, route.path, laptop.access, tc.body)
					if code != tc.code || errCode != tc.err {
						t.Fatalf("status %d error %q, want %d %q", code, errCode, tc.code, tc.err)
					}
					if after := loadStoredProfile(t, db, userID); after != before {
						t.Fatalf("refused change modified the user: before %+v after %+v", before, after)
					}
					if rec := serveJSON(t, router, http.MethodGet, route.path, phone.access, nil); rec.Code != http.StatusOK {
						t.Fatalf("other session after refused change: status %d, want 200", rec.Code)
					}
				})
			}

			t.Run("display name alone needs no password", func(t *testing.T) {
				code, errCode := putProfile(t, router, route.path, laptop.access,
					map[string]string{"display_name": "Renamed", "email": before.email})
				if code != http.StatusOK {
					t.Fatalf("status %d error %q, want 200", code, errCode)
				}
				after := loadStoredProfile(t, db, userID)
				if after.displayName != "Renamed" || after.email != before.email || after.passwordHash != before.passwordHash {
					t.Fatalf("display-name change: got %+v", after)
				}
			})

			t.Run("email with current password", func(t *testing.T) {
				var phoneApp string
				if route.role == "account" {
					phoneApp = appPanelToken(t, router, cfg, phone.access, "file-manager")
				}
				newEmail := uuid.NewString()[:8] + "@example.test"
				code, errCode := putProfile(t, router, route.path, laptop.access,
					map[string]string{"email": newEmail, "current_password": "testpass123"})
				if code != http.StatusOK {
					t.Fatalf("status %d error %q, want 200", code, errCode)
				}
				if after := loadStoredProfile(t, db, userID); after.email != newEmail {
					t.Fatalf("email = %q, want %q", after.email, newEmail)
				}
				if rec := serveJSON(t, router, http.MethodGet, route.path, laptop.access, nil); rec.Code != http.StatusOK {
					t.Fatalf("an email change must keep the session that made it: status %d", rec.Code)
				}
				if rec := serveJSON(t, router, http.MethodGet, route.path, phone.access, nil); rec.Code != http.StatusUnauthorized {
					t.Fatalf("other session access token after email change: status %d, want 401", rec.Code)
				}
				if rec := refreshSession(t, router, phone.refresh); rec.Code != http.StatusUnauthorized {
					t.Fatalf("other session refresh after email change: status %d, want 401", rec.Code)
				}
				if phoneApp != "" {
					require.Equal(t, http.StatusUnauthorized, serveJSON(t, router, http.MethodGet, route.path, phoneApp, nil).Code,
						"an app token of another session must stop working")
				}
				for _, token := range appTokens {
					require.Equal(t, http.StatusOK, serveJSON(t, router, http.MethodGet, route.path, token, nil).Code,
						"an app token of the session that made the change must keep working")
				}
			})

			t.Run("password with current password ends every session", func(t *testing.T) {
				code, errCode := putProfile(t, router, route.path, laptop.access,
					map[string]string{"password": "new-secret-1", "current_password": "testpass123"})
				if code != http.StatusOK {
					t.Fatalf("status %d error %q, want 200", code, errCode)
				}
				after := loadStoredProfile(t, db, userID)
				if !auth.CheckPassword(after.passwordHash, "new-secret-1") {
					t.Fatal("new password does not verify against the stored hash")
				}
				if auth.CheckPassword(after.passwordHash, "testpass123") {
					t.Fatal("old password still verifies")
				}
				for name, s := range map[string]issuedSession{"other": phone, "current": laptop} {
					if rec := serveJSON(t, router, http.MethodGet, route.path, s.access, nil); rec.Code != http.StatusUnauthorized {
						t.Fatalf("%s session access token after password change: status %d, want 401", name, rec.Code)
					}
					body, err := json.Marshal(map[string]string{"refresh_token": s.refresh})
					if err != nil {
						t.Fatal(err)
					}
					if rec := serveJSON(t, router, http.MethodPost, "/api/auth/refresh", "", bytes.NewReader(body)); rec.Code != http.StatusUnauthorized {
						t.Fatalf("%s session refresh after password change: status %d, want 401", name, rec.Code)
					}
				}
				fresh := loginSession(t, router, cfg, username, "new-secret-1")
				if rec := serveJSON(t, router, http.MethodGet, route.path, fresh.access, nil); rec.Code != http.StatusOK {
					t.Fatalf("login with the new password: status %d, want 200", rec.Code)
				}
				for _, token := range appTokens {
					require.Equal(t, http.StatusUnauthorized, serveJSON(t, router, http.MethodGet, route.path, token, nil).Code)
				}
				if route.role == "account" {
					for _, app := range []string{"dns-manager", "file-manager"} {
						token := appPanelToken(t, router, cfg, fresh.access, app)
						require.Equal(t, http.StatusOK, serveJSON(t, router, http.MethodGet, route.path, token, nil).Code)
					}
				}
			})
		})
	}
}
