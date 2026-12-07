package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
)

func listOwnSessions(t *testing.T, router http.Handler, token string) map[string]bool {
	t.Helper()
	rec := serveJSON(t, router, http.MethodGet, "/api/auth/me/sessions", token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data []sessionRow `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	current := make(map[string]bool, len(resp.Data))
	for _, row := range resp.Data {
		current[row.ID] = row.Current
	}
	return current
}

func ownPreferences(t *testing.T, router http.Handler, token, path string) map[string]any {
	t.Helper()
	rec := serveJSON(t, router, http.MethodGet, path, token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	return resp.Data
}

// Owners and resellers have no hosting account, so the /api/account routes
// refuse them. The /api/auth/me routes serve every role and act only on the
// signed-in user.
func TestOwnSessionRoutes_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	t.Cleanup(func() { require.NoError(t, redis.Close()) })

	cfg := config.Load()
	cfg.IPRateLimitPerMinute = 1000
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})

	for _, path := range []string{"/api/auth/me/sessions", "/api/auth/me/preferences/core"} {
		rec := serveJSON(t, router, http.MethodGet, path, "", nil)
		require.Equal(t, http.StatusUnauthorized, rec.Code, "GET %s without a session: %s", path, rec.Body.String())
	}
	rec := serveJSON(t, router, http.MethodDelete, "/api/auth/me/sessions/any", "", nil)
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	rec = serveJSON(t, router, http.MethodPut, "/api/auth/me/preferences/core", "", strings.NewReader(`{"theme":"dark"}`))
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())

	for _, role := range []string{"owner", "reseller", "account"} {
		t.Run(role, func(t *testing.T) {
			_, name := seedUser(t, db, role)
			_, otherName := seedUser(t, db, role)
			laptop := loginSession(t, router, cfg, name, "testpass123")
			phone := loginSession(t, router, cfg, name, "testpass123")
			other := loginSession(t, router, cfg, otherName, "testpass123")

			assert.Equal(t, map[string]bool{laptop.sid: true, phone.sid: false}, listOwnSessions(t, router, laptop.access),
				"the list is the caller's own sessions and nobody else's")
			assert.Equal(t, map[string]bool{other.sid: true}, listOwnSessions(t, router, other.access))

			// Another user naming this user's session ends nothing.
			rec := serveJSON(t, router, http.MethodDelete, "/api/auth/me/sessions/"+phone.sid, other.access, nil)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			rec = serveJSON(t, router, http.MethodGet, "/api/auth/me", phone.access, nil)
			require.Equal(t, http.StatusOK, rec.Code, "another user's revoke must not end the session: %s", rec.Body.String())
			require.Equal(t, http.StatusOK, refreshSession(t, router, phone.refresh).Code)
			assert.Contains(t, listOwnSessions(t, router, laptop.access), phone.sid)

			rec = serveJSON(t, router, http.MethodDelete, "/api/auth/me/sessions/"+phone.sid, laptop.access, nil)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			rec = serveJSON(t, router, http.MethodGet, "/api/auth/me", phone.access, nil)
			require.Equal(t, http.StatusUnauthorized, rec.Code, "a revoked session must be refused: %s", rec.Body.String())
			assert.Equal(t, map[string]bool{laptop.sid: true}, listOwnSessions(t, router, laptop.access))
			assert.Equal(t, map[string]bool{other.sid: true}, listOwnSessions(t, router, other.access),
				"revoking an own session must leave other users alone")
		})
	}
}

func TestOwnPreferenceRoutes_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	t.Cleanup(func() { require.NoError(t, redis.Close()) })

	cfg := config.Load()
	cfg.IPRateLimitPerMinute = 1000
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})
	const path = "/api/auth/me/preferences/core"

	for _, role := range []string{"owner", "reseller", "account"} {
		t.Run(role, func(t *testing.T) {
			_, name := seedUser(t, db, role)
			_, otherName := seedUser(t, db, role)
			mine := loginSession(t, router, cfg, name, "testpass123").access
			theirs := loginSession(t, router, cfg, otherName, "testpass123").access

			assert.Empty(t, ownPreferences(t, router, mine, path))
			rec := serveJSON(t, router, http.MethodPut, path, mine, strings.NewReader(`{"theme":"dark","language":"ro"}`))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, map[string]any{"theme": "dark", "language": "ro"}, ownPreferences(t, router, mine, path))

			assert.Empty(t, ownPreferences(t, router, theirs, path), "another user must not read these preferences")
			rec = serveJSON(t, router, http.MethodPut, path, theirs, strings.NewReader(`{"theme":"light"}`))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, map[string]any{"theme": "dark", "language": "ro"}, ownPreferences(t, router, mine, path),
				"another user's save must not change these preferences")
		})
	}

	t.Run("saves a batch as one change", func(t *testing.T) {
		id, name := seedUser(t, db, "owner")
		token := loginSession(t, router, cfg, name, "testpass123").access
		rec := serveJSON(t, router, http.MethodPut, path, token, strings.NewReader(`{"theme":"dark","language":"ro"}`))
		require.Equal(t, http.StatusOK, rec.Code)
		var transactions int
		require.NoError(t, db.QueryRow(`SELECT count(DISTINCT xmin::text) FROM preferences WHERE user_id=$1`, id).Scan(&transactions))
		require.Equal(t, 1, transactions)

		// Postgres cannot store a null character in JSONB.
		rec = serveJSON(t, router, http.MethodPut, path, token, strings.NewReader(`{"theme":"light","language":"\u0000"}`))
		require.NotEqual(t, http.StatusOK, rec.Code)
		require.Equal(t, map[string]any{"theme": "dark", "language": "ro"}, ownPreferences(t, router, token, path))
	})

	t.Run("account route reads the same preferences", func(t *testing.T) {
		ownerID, _ := seedUser(t, db, "owner")
		tenantID, tenantName := seedUser(t, db, "account")
		seedAccount(t, db, tenantID, ownerID)
		token := loginSession(t, router, cfg, tenantName, "testpass123").access

		rec := serveJSON(t, router, http.MethodPut, "/api/account/preferences/core", token, strings.NewReader(`{"theme":"dark"}`))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, map[string]any{"theme": "dark"}, ownPreferences(t, router, token, path))
		assert.Equal(t, map[string]any{"theme": "dark"}, ownPreferences(t, router, token, "/api/account/preferences/core"))
		assert.Len(t, listAccountSessions(t, router, token), 1, "the account session route must keep working")
	})
}
