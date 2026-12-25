package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestImpersonationChain_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, redis.Close()); require.NoError(t, db.Close()) })
	cfg := config.Load()
	cfg.JWTSecret = uuid.NewString()
	cfg.AdminPublicURL = "https://admin.example"
	cfg.AccountPublicURL = "https://account.example"
	hooks := NewShutdownHooks()
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg, OnShutdown: hooks})
	t.Cleanup(hooks.Run)
	owner, _ := seedUser(t, db, models.RoleOwner)
	reseller, _ := seedUser(t, db, models.RoleReseller)
	tenant, _ := seedUser(t, db, models.RoleAccount)
	account := seedAccount(t, db, tenant, reseller)
	for _, id := range []uuid.UUID{tenant, reseller} {
		t.Cleanup(func() { require.NoError(t, redis.RevokeAllSessions(context.Background(), id)) })
	}
	const ip = "198.51.100.86"
	issue := func(path, bearer string) string {
		t.Helper()
		rec := postJSON(t, router, path, ip, bearer, nil)
		require.Equal(t, http.StatusOK, rec.Code)
		var resp struct {
			Data struct {
				Code string `json:"handoff_code"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.NotEmpty(t, resp.Data.Code)
		return resp.Data.Code
	}
	exchange := func(t *testing.T, code string, want int) tokenResponse {
		t.Helper()
		rec := postJSON(t, router, "/api/auth/impersonation-handoff", ip, "", impersonationHandoffRequest{Code: code})
		require.Equal(t, want, rec.Code)
		var resp struct {
			Data tokenResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		return resp.Data
	}
	get := func(path, bearer string) *httptest.ResponseRecorder {
		return serveJSON(t, router, http.MethodGet, path, bearer, nil)
	}
	_, err := db.Exec("UPDATE users SET session_version=3 WHERE id=$1", owner)
	require.NoError(t, err)
	ownerToken, err := auth.GenerateAccessToken(cfg.JWTSecret, time.Minute, owner, "", "", models.RoleOwner, 3)
	require.NoError(t, err)
	ownerPath := "/api/admin/impersonate/" + reseller.String()
	resellerSession := exchange(t, issue(ownerPath, ownerToken), http.StatusOK)
	resellerPath := "/api/reseller/accounts/" + account.String() + "/impersonate"
	tenantSession := exchange(t, issue(resellerPath, resellerSession.AccessToken), http.StatusOK)
	refresh := func(token string) *httptest.ResponseRecorder {
		return postJSON(t, router, "/api/auth/refresh", ip, "", refreshRequest{RefreshToken: token})
	}
	rec := refresh(tenantSession.RefreshToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var rotated struct {
		Data tokenResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rotated))
	access := rotated.Data.AccessToken
	require.Equal(t, http.StatusOK, get("/api/auth/me", access).Code)
	registry := repo.NewAppRegistryRepo(db)
	require.NoError(t, registry.SetEnabled(t.Context(), account, "file-manager", false))
	t.Cleanup(func() {
		_, err := db.Exec("DELETE FROM app_registry WHERE account_id=$1", account)
		require.NoError(t, err)
	})
	conns := repo.NewAppConnectionRepo(db)
	connection := &models.AppConnection{
		AccountID: account, App: "file-manager", Protocol: "ftp",
		Host: "files.example.test", Port: 21, ExtraConfig: json.RawMessage(`{"tls":"invalid"}`),
	}
	require.NoError(t, conns.Upsert(t.Context(), connection))
	t.Cleanup(func() { require.NoError(t, conns.Delete(context.Background(), account, "file-manager")) })
	t.Run("disabled before connection processing", func(t *testing.T) {
		rec := get("/api/account/apps/file-manager/session", access)
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Contains(t, rec.Body.String(), "app_disabled")
	})
	require.NoError(t, registry.SetEnabled(t.Context(), account, "file-manager", true))
	t.Run("refused before reading direct connection settings", func(t *testing.T) {
		require.Equal(t, http.StatusForbidden, get("/api/account/apps/file-manager/session", access).Code)
	})
	self, err := auth.GenerateAccessToken(cfg.JWTSecret, time.Minute, tenant, "", "", models.RoleAccount, 0)
	require.NoError(t, err)
	for app, protocol := range map[string]string{"file-manager": "ftp", "db-manager": "mysql", "webmail": "imap"} {
		t.Run("direct "+app, func(t *testing.T) {
			conn := &models.AppConnection{
				AccountID: account, App: app, Protocol: protocol,
				Host: "service.example.test", Port: 1234, ExtraConfig: json.RawMessage(`{}`),
			}
			require.NoError(t, conns.Upsert(t.Context(), conn))
			t.Cleanup(func() { require.NoError(t, conns.Delete(context.Background(), account, app)) })
			path := "/api/account/apps/" + app + "/session"
			require.Equal(t, http.StatusOK, get(path, self).Code)
			rec := get(path, access)
			require.Equal(t, http.StatusForbidden, rec.Code)
			require.NotContains(t, rec.Body.String(), `"token"`)
		})
	}
	var panelTokens []string
	for _, app := range []string{"dns-manager", "db-manager", "file-manager", "webmail"} {
		t.Run(app, func(t *testing.T) {
			rec := get("/api/account/apps/"+app+"/session", access)
			require.Equal(t, http.StatusOK, rec.Code)
			var resp struct {
				Data struct {
					Token string `json:"token"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			var claims struct {
				Actor       *auth.Actor `json:"act"`
				Credentials struct {
					Token string `json:"api_token"`
				} `json:"credentials"`
				jwt.RegisteredClaims
			}
			_, err := jwt.ParseWithClaims(resp.Data.Token, &claims, func(*jwt.Token) (any, error) { return []byte(cfg.JWTSecret), nil }, jwt.WithAudience("bootstrap"))
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, get("/api/auth/me", claims.Credentials.Token).Code)
			panelTokens = append(panelTokens, claims.Credentials.Token)
			require.NotNil(t, claims.Actor)
			require.Equal(t, reseller, claims.Actor.UserID)
			require.NotNil(t, claims.Actor.Parent)
			require.Equal(t, owner, claims.Actor.Parent.UserID)
			require.EqualValues(t, 3, claims.Actor.Parent.SessionVersion)
		})
	}
	pending := issue(ownerPath, ownerToken)
	nested := issue(resellerPath, resellerSession.AccessToken)
	_, err = db.Exec("UPDATE users SET session_version=session_version+1 WHERE id=$1", owner)
	require.NoError(t, err)
	t.Run("pending handoff", func(t *testing.T) { exchange(t, pending, http.StatusUnauthorized) })
	t.Run("pending nested handoff", func(t *testing.T) { exchange(t, nested, http.StatusUnauthorized) })
	for _, token := range append(panelTokens, access) {
		require.Equal(t, http.StatusUnauthorized, get("/api/auth/me", token).Code)
	}
	require.Equal(t, http.StatusUnauthorized, refresh(rotated.Data.RefreshToken).Code)
}
