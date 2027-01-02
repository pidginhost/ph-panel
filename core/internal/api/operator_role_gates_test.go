package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
)

// The owner routes answer with fleet-wide data (every user's email in the
// audit log, node versions, any account's migration) and the reseller routes
// with a reseller's customers. A lower role must be refused by the mount,
// before a handler reads anything.
func TestOperatorRoutesRefuseLowerRoles_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, redis.Close()); require.NoError(t, db.Close()) })

	cfg := config.Load()
	cfg.IPRateLimitPerMinute = 1000
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})

	_, resellerName := seedUser(t, db, "reseller")
	reseller := loginSession(t, router, cfg, resellerName, "testpass123").access
	_, accountName := seedUser(t, db, "account")
	account := loginSession(t, router, cfg, accountName, "testpass123").access

	id := uuid.NewString()
	type route struct{ method, path, body string }
	ownerOnly := []route{
		{http.MethodGet, "/api/admin/updates?channel=beta", ""},
		{http.MethodGet, "/api/admin/audit-logs", ""},
		{http.MethodDelete, "/api/admin/plans/" + id, ""},
		{http.MethodPost, "/api/admin/accounts/" + id + "/migrate", `{"to_node_id":"` + id + `"}`},
		{http.MethodPost, "/api/admin/runtimes/" + id + "/migrate", `{}`},
		{http.MethodPost, "/api/admin/cpanel-migrations/probe", `{}`},
		{http.MethodPost, "/api/admin/cpanel-migrations", `{}`},
		{http.MethodPost, "/api/admin/domains/" + id + "/ownership/verify", ""},
		{http.MethodPost, "/api/admin/domains/" + id + "/dns/enable", ""},
	}
	operatorOnly := []route{
		{http.MethodGet, "/api/reseller/accounts", ""},
		{http.MethodGet, "/api/reseller/audit-logs", ""},
		{http.MethodDelete, "/api/reseller/plans/" + id, ""},
		{http.MethodPost, "/api/reseller/cpanel-migrations/probe", `{}`},
		{http.MethodPost, "/api/reseller/cpanel-migrations", `{}`},
	}

	refused := func(t *testing.T, r route, token string) {
		t.Helper()
		rec := serveJSON(t, router, r.method, r.path, token, strings.NewReader(r.body))
		require.Equal(t, http.StatusForbidden, rec.Code, "%s %s: %s", r.method, r.path, rec.Body.String())
		require.JSONEq(t, `{"error":"forbidden"}`, rec.Body.String())
	}
	for _, r := range ownerOnly {
		t.Run("reseller "+r.method+" "+r.path, func(t *testing.T) { refused(t, r, reseller) })
		t.Run("account "+r.method+" "+r.path, func(t *testing.T) { refused(t, r, account) })
	}
	for _, r := range operatorOnly {
		t.Run("account "+r.method+" "+r.path, func(t *testing.T) { refused(t, r, account) })
	}
}
