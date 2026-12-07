package account

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

const (
	routeScopeDomainA = "7484e4c2-7c10-4e79-94fa-f0cc04870c18"
	routeScopeDomainB = "1f6b9f7e-35c1-4c55-8d0b-7b8f2a4d5e61"
	routeScopeObject  = "2d0c3a77-9a4e-4d7b-9d55-3f1f3b6a0c42"

	insufficientScopeBody = `{"error":"insufficient token scope"}`
	tokenRouteDeniedBody  = `{"error":"endpoint not available to api tokens"}`
)

// A zero Handler has no repositories, so a request that gets past the
// scope gate into a handler that touches one panics. Recovering into a
// 500 keeps a regression that lets a token through reported per case
// instead of aborting the package.
func recoverAsServerError(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func zeroHandlerAccountRouter() *chi.Mux {
	router := chi.NewRouter()
	router.Use(recoverAsServerError)
	(&Handler{}).Routes(router)
	return router
}

func accountRequest(method, path, body, authMethod string, scopes ...string) *http.Request {
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	ctx := context.WithValue(req.Context(), mw.CtxUserID, uuid.MustParse(routeScopeObject))
	ctx = context.WithValue(ctx, mw.CtxAccountID, uuid.MustParse(routeScopeObject))
	if authMethod != "" {
		ctx = context.WithValue(ctx, mw.CtxAuthMethod, authMethod)
	}
	if authMethod == mw.AuthMethodAPIToken {
		ctx = context.WithValue(ctx, mw.CtxAPITokenScopes, scopes)
	}
	return req.WithContext(ctx)
}

func tokenRequest(method, path string, scopes ...string) *http.Request {
	return accountRequest(method, path, "", mw.AuthMethodAPIToken, scopes...)
}

func serveAccount(router http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// A narrow or leaked token must not reach any handler outside its
// scope. Each refusal comes from the scope gate, before any handler or
// repository runs.
func TestAccountRoutesRefuseTokensOutsideTheirScope(t *testing.T) {
	router := zeroHandlerAccountRouter()

	tests := []struct {
		name   string
		method string
		path   string
		scopes []string
		body   string
	}{
		{"dns read adds domain", http.MethodPost, "/domains", []string{"dns:read"}, insufficientScopeBody},
		{"dns read mints api token", http.MethodPost, "/api-tokens", []string{"dns:read"}, tokenRouteDeniedBody},
		{"dns read creates database", http.MethodPost, "/databases", []string{"dns:read"}, insufficientScopeBody},
		{"dns read creates database user", http.MethodPost, "/database-users", []string{"dns:read"}, insufficientScopeBody},
		{"dns read restores backup", http.MethodPost, "/backups/" + routeScopeObject + "/restore", []string{"dns:read"}, insufficientScopeBody},
		{"db read creates database", http.MethodPost, "/databases", []string{"db:read"}, insufficientScopeBody},
		{"db read runs sql", http.MethodPost, "/agent-databases/execute", []string{"db:read"}, insufficientScopeBody},
		{"db write adds domain", http.MethodPost, "/domains", []string{"db:write"}, insufficientScopeBody},
		{"files read writes file", http.MethodPost, "/agent-files/write", []string{"files:read"}, insufficientScopeBody},
		{"files write runs sql", http.MethodPost, "/agent-databases/execute", []string{"files:write"}, insufficientScopeBody},
		{"account read changes runtime", http.MethodPut, "/runtime", []string{"account:read"}, insufficientScopeBody},
		{"account read creates cron job", http.MethodPost, "/cron-jobs", []string{"account:read"}, insufficientScopeBody},
		{"account read downloads backup", http.MethodGet, "/backups/" + routeScopeObject + "/download", []string{"account:read"}, insufficientScopeBody},
		{"account read exports mailbox", http.MethodGet, "/email-accounts/" + routeScopeObject + "/export", []string{"account:read"}, insufficientScopeBody},
		{"account read reads files", http.MethodGet, "/agent-files/read", []string{"account:read"}, insufficientScopeBody},
		{"account read lists dns records", http.MethodGet, "/domains/" + routeScopeDomainA + "/dns/records", []string{"account:read"}, insufficientScopeBody},
		{"domain scope reads other domain", http.MethodGet, "/domains/" + routeScopeDomainB + "/dns/records", []string{"dns:domain:" + routeScopeDomainA}, insufficientScopeBody},
		{"domain scope edits redirects", http.MethodPost, "/domains/" + routeScopeDomainA + "/redirects", []string{"dns:domain:" + routeScopeDomainA}, insufficientScopeBody},
		{"dns write removes domain", http.MethodDelete, "/domains/" + routeScopeDomainA, []string{"dns:write"}, insufficientScopeBody},
		{"dns write sets php version", http.MethodPut, "/domains/" + routeScopeDomainA + "/php-version", []string{"dns:write"}, insufficientScopeBody},
		{"no scopes reads profile", http.MethodGet, "/profile", nil, insufficientScopeBody},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serveAccount(router, tokenRequest(tt.method, tt.path, tt.scopes...))

			assert.Equal(t, http.StatusForbidden, rec.Code)
			assert.JSONEq(t, tt.body, rec.Body.String())
		})
	}
}

// Credential and identity management needs a browser session. A
// full-access token is refused too, so no token can mint another token,
// a session JWT, or take over the login.
func TestAccountSessionOnlyRoutesRefuseFullAccessTokens(t *testing.T) {
	router := zeroHandlerAccountRouter()

	for _, tc := range []struct{ method, path string }{
		{http.MethodPut, "/profile"},
		{http.MethodGet, "/sessions"},
		{http.MethodDelete, "/sessions/some-jti"},
		{http.MethodGet, "/api-tokens"},
		{http.MethodPost, "/api-tokens"},
		{http.MethodPost, "/api-tokens/" + routeScopeObject + "/rotate"},
		{http.MethodDelete, "/api-tokens/" + routeScopeObject},
		{http.MethodGet, "/apps/dns-manager/session"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := serveAccount(router, tokenRequest(tc.method, tc.path, "*"))

			assert.Equal(t, http.StatusForbidden, rec.Code)
			assert.JSONEq(t, tokenRouteDeniedBody, rec.Body.String())
		})
	}
}

// Tokens inside their scope reach the handler. The requests carry
// input the handler rejects before touching a repository, so the
// handler's own answer shows the gate let them through.
func TestAccountRoutesAdmitTokensWithinScope(t *testing.T) {
	router := zeroHandlerAccountRouter()

	tests := []struct {
		name     string
		req      *http.Request
		wantCode int
		wantBody string
	}{
		{
			name:     "db write rotates database password",
			req:      tokenRequest(http.MethodPatch, "/databases/not-a-uuid/password", "db:write"),
			wantCode: http.StatusBadRequest,
			wantBody: `{"error":"invalid_database_id"}`,
		},
		{
			name:     "full access rotates database password",
			req:      tokenRequest(http.MethodPatch, "/databases/not-a-uuid/password", "*"),
			wantCode: http.StatusBadRequest,
			wantBody: `{"error":"invalid_database_id"}`,
		},
		{
			name:     "dns read lists records",
			req:      tokenRequest(http.MethodGet, "/domains/not-a-uuid/dns/records", "dns:read"),
			wantCode: http.StatusBadRequest,
			wantBody: `{"error":"invalid_domain_id"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serveAccount(router, tt.req)

			assert.Equal(t, tt.wantCode, rec.Code)
			assert.JSONEq(t, tt.wantBody, rec.Body.String())
		})
	}
}

// Browser sessions keep full access, including the session-only routes.
func TestAccountRoutesKeepJWTSessionsUnchanged(t *testing.T) {
	router := zeroHandlerAccountRouter()

	for _, authMethod := range []string{mw.AuthMethodJWT, ""} {
		name := authMethod
		if name == "" {
			name = "untagged"
		}
		t.Run(name, func(t *testing.T) {
			rec := serveAccount(router, accountRequest(http.MethodGet, "/sessions", "", authMethod))
			assert.Equal(t, http.StatusOK, rec.Code)
			assert.JSONEq(t, `{"data":[]}`, rec.Body.String())

			rec = serveAccount(router, accountRequest(http.MethodPost, "/api-tokens", "{", authMethod))
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.JSONEq(t, `{"error":"invalid_request_body"}`, rec.Body.String())

			rec = serveAccount(router, accountRequest(http.MethodPatch, "/databases/not-a-uuid/password", "", authMethod))
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.JSONEq(t, `{"error":"invalid_database_id"}`, rec.Body.String())
		})
	}
}

// Every account route must carry a token policy. A route registered on
// the chi router directly would be refused to all tokens at runtime;
// this catches it at test time instead.
func TestAccountRoutesDeclareTokenPolicy(t *testing.T) {
	s := (&Handler{}).Routes(chi.NewRouter())

	undeclared, err := s.Undeclared()
	require.NoError(t, err)
	assert.Empty(t, undeclared, "account routes without an API-token policy")
}

type accountRoute struct{ method, pattern string }

func (r accountRoute) String() string { return r.method + " " + r.pattern }

// path fills the pattern's parameters: domainID with domain A, every
// other parameter with a fixed id.
func (r accountRoute) path() string {
	out := strings.ReplaceAll(r.pattern, "{domainID}", routeScopeDomainA)
	for {
		start := strings.Index(out, "{")
		if start < 0 {
			return out
		}
		end := strings.Index(out[start:], "}")
		out = out[:start] + routeScopeObject + out[start+end+1:]
	}
}

func allAccountRoutes(t *testing.T) (*mw.ScopedRouter, []accountRoute) {
	t.Helper()
	router := chi.NewRouter()
	s := (&Handler{}).Routes(router)
	var routes []accountRoute
	err := chi.Walk(router, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes = append(routes, accountRoute{method, pattern})
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, routes)
	return s, routes
}

var (
	sessionOnlyAccountRoutes = map[string]bool{
		"PUT /profile":                      true,
		"GET /sessions":                     true,
		"DELETE /sessions/{id}":             true,
		"GET /api-tokens":                   true,
		"POST /api-tokens":                  true,
		"POST /api-tokens/{tokenID}/rotate": true,
		"DELETE /api-tokens/{tokenID}":      true,
		"GET /apps/{app}/session":           true,
	}
	bulkExportAccountRoutes = map[string]bool{
		"GET /backups/{id}/download":           true,
		"GET /email-accounts/{emailID}/export": true,
	}
	fileReadAccountRoutes = map[string]bool{
		"GET /agent-files/list":            true,
		"GET /agent-files/directory-usage": true,
		"GET /agent-files/stat":            true,
		"GET /agent-files/read":            true,
		"POST /agent-files/search":         true,
	}
	dbReadAccountRoutes = map[string]bool{
		"GET /agent-databases/list":          true,
		"POST /agent-databases/tables":       true,
		"POST /agent-databases/columns":      true,
		"POST /agent-databases/table-data":   true,
		"POST /agent-databases/slow-queries": true,
		"GET /databases":                     true,
		"GET /databases/naming":              true,
		"GET /databases/{databaseID}/export": true,
		"GET /database-users":                true,
	}
)

func isFilesRoute(p string) bool { return strings.HasPrefix(p, "/agent-files/") }

func isDBRoute(p string) bool {
	return strings.HasPrefix(p, "/agent-databases/") ||
		p == "/databases" || strings.HasPrefix(p, "/databases/") ||
		p == "/database-users" || strings.HasPrefix(p, "/database-users/")
}

func isDNSRoute(p string) bool {
	return isDNSListRoute(p) || p == "/domains/{domainID}/dns" ||
		strings.HasPrefix(p, "/domains/{domainID}/dns/") ||
		p == "/domains/{domainID}/deliverability" ||
		p == "/domains/{domainID}/delegation" || strings.HasPrefix(p, "/domains/{domainID}/delegation/")
}

// isDNSListRoute reports the account-wide DNS lists, which admit any DNS
// scope and filter their entries per domain themselves.
func isDNSListRoute(p string) bool {
	return p == "/dns/zones" || p == "/dns/nameservers"
}

// Browser sessions reach every route, and a "*" token reaches every
// route except the session-only ones. That set is pinned exactly, so a
// new credential route has to be added here on purpose.
func TestAccountFullAccessTokenMatchesSessionExceptSessionOnlyRoutes(t *testing.T) {
	s, routes := allAccountRoutes(t)

	seenSessionOnly := map[string]bool{}
	for _, rt := range routes {
		jwt := accountRequest(rt.method, rt.path(), "", mw.AuthMethodJWT)
		assert.True(t, s.Allowed(jwt), "JWT refused on %s", rt)

		allowed := s.Allowed(tokenRequest(rt.method, rt.path(), "*"))
		if sessionOnlyAccountRoutes[rt.String()] {
			seenSessionOnly[rt.String()] = true
			assert.False(t, allowed, "full-access token admitted on session-only %s", rt)
			continue
		}
		assert.True(t, allowed, "full-access token refused on %s", rt)
	}
	for route := range sessionOnlyAccountRoutes {
		assert.True(t, seenSessionOnly[route], "session-only route %s is not registered", route)
	}
}

// Pins the area mapping for every route: DNS, file and database routes
// take their own scopes (write covering read), other reads take
// account:read, and every other change needs "*".
func TestAccountRouteTokenPolicyTable(t *testing.T) {
	s, routes := allAccountRoutes(t)

	allowed := func(rt accountRoute, scopes ...string) bool {
		return s.Allowed(tokenRequest(rt.method, rt.path(), scopes...))
	}
	domainA := "dns:domain:" + routeScopeDomainA
	domainB := "dns:domain:" + routeScopeDomainB
	nonFull := []string{"account:read", "dns:read", "dns:write", "files:read", "files:write", "db:read", "db:write", domainA}

	for _, rt := range routes {
		t.Run(rt.String(), func(t *testing.T) {
			key := rt.String()
			switch {
			case sessionOnlyAccountRoutes[key]:
				assert.False(t, allowed(rt, nonFull...), "session-only route admitted a token")

			case isFilesRoute(rt.pattern):
				assert.True(t, allowed(rt, "files:write"))
				assert.Equal(t, fileReadAccountRoutes[key], allowed(rt, "files:read"))
				assert.False(t, allowed(rt, "account:read", "dns:write", "db:write", domainA))

			case isDBRoute(rt.pattern):
				assert.True(t, allowed(rt, "db:write"))
				assert.Equal(t, dbReadAccountRoutes[key], allowed(rt, "db:read"))
				assert.False(t, allowed(rt, "account:read", "dns:write", "files:write", domainA))

			case isDNSRoute(rt.pattern):
				read := rt.method == http.MethodGet
				assert.True(t, allowed(rt, "dns:write"))
				assert.Equal(t, read, allowed(rt, "dns:read"))
				assert.True(t, allowed(rt, domainA), "per-domain scope refused on its own domain")
				// Only the account-wide lists admit a scope for another
				// domain; they filter their entries themselves.
				assert.Equal(t, isDNSListRoute(rt.pattern), allowed(rt, domainB))
				assert.False(t, allowed(rt, "account:read", "files:write", "db:write"))

			case bulkExportAccountRoutes[key]:
				assert.False(t, allowed(rt, nonFull...), "bulk export admitted a narrow token")

			case rt.method == http.MethodGet:
				assert.True(t, allowed(rt, "account:read"))
				assert.False(t, allowed(rt, "dns:write", "files:write", "db:write", domainA))

			default:
				assert.False(t, allowed(rt, nonFull...), "change outside the scoped areas admitted a narrow token")
			}
		})
	}
}
