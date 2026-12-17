package middleware_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

const (
	scopeDomainA = "7484e4c2-7c10-4e79-94fa-f0cc04870c18"
	scopeDomainB = "1f6b9f7e-35c1-4c55-8d0b-7b8f2a4d5e61"

	insufficientScopeBody = `{"error":"insufficient token scope"}`
	tokenRouteDeniedBody  = `{"error":"endpoint not available to api tokens"}`
)

func noContent(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }

func withToken(r *http.Request, scopes ...string) *http.Request {
	ctx := context.WithValue(r.Context(), mw.CtxAuthMethod, mw.AuthMethodAPIToken)
	ctx = context.WithValue(ctx, mw.CtxAPITokenScopes, scopes)
	return r.WithContext(ctx)
}

func withJWT(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), mw.CtxAuthMethod, mw.AuthMethodJWT))
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func scopedTestRouter() (*chi.Mux, *mw.ScopedRouter) {
	router := chi.NewRouter()
	s := mw.NewScopedRouter(router)
	s.Get("/databases", mw.AnyScope("db:read", "db:write"), noContent)
	s.Post("/databases", mw.AnyScope("db:write"), noContent)
	s.Put("/settings", mw.AnyScope("*"), noContent)
	s.Patch("/settings", mw.AnyScope("*"), noContent)
	s.Delete("/settings", mw.AnyScope("*"), noContent)
	s.Post("/api-tokens", mw.SessionOnly(), noContent)
	s.Get("/dns/zones", mw.AnyDNSScope(), noContent)
	s.Get("/domains/{domainID}/dns/records", mw.DNSDomainScope("domainID", false), noContent)
	s.Post("/domains/{domainID}/dns/records", mw.DNSDomainScope("domainID", true), noContent)
	s.Get("/files/{name}", mw.AnyScope("files:read"), noContent)
	s.Get("/domains/{domainID}/static-site", mw.StaticSiteScope("domainID", false), noContent)
	s.Post("/domains/{domainID}/static-site/deploys", mw.StaticSiteScope("domainID", true), noContent)
	return router, s
}

// Every declared policy is applied to API-token requests only; the
// table pins each policy kind to the scopes it admits and refuses.
func TestScopedRouterEnforcesDeclaredPolicies(t *testing.T) {
	router, _ := scopedTestRouter()

	tests := []struct {
		name     string
		method   string
		path     string
		scopes   []string
		wantCode int
		wantBody string
	}{
		{"write scope admitted", http.MethodPost, "/databases", []string{"db:write"}, http.StatusNoContent, ""},
		{"read scope refused on write", http.MethodPost, "/databases", []string{"db:read"}, http.StatusForbidden, insufficientScopeBody},
		{"other area refused", http.MethodPost, "/databases", []string{"dns:write"}, http.StatusForbidden, insufficientScopeBody},
		{"wildcard admitted", http.MethodPost, "/databases", []string{"*"}, http.StatusNoContent, ""},
		{"no scopes refused", http.MethodPost, "/databases", nil, http.StatusForbidden, insufficientScopeBody},
		{"any listed scope admitted", http.MethodGet, "/databases", []string{"db:write"}, http.StatusNoContent, ""},
		{"full access put refuses read", http.MethodPut, "/settings", []string{"account:read"}, http.StatusForbidden, insufficientScopeBody},
		{"full access patch admits wildcard", http.MethodPatch, "/settings", []string{"*"}, http.StatusNoContent, ""},
		{"full access delete refuses write scopes", http.MethodDelete, "/settings", []string{"db:write", "files:write", "dns:write"}, http.StatusForbidden, insufficientScopeBody},
		{"session only refuses wildcard", http.MethodPost, "/api-tokens", []string{"*"}, http.StatusForbidden, tokenRouteDeniedBody},
		{"dns list admits domain scope", http.MethodGet, "/dns/zones", []string{"dns:domain:" + scopeDomainA}, http.StatusNoContent, ""},
		{"dns list admits dns read", http.MethodGet, "/dns/zones", []string{"dns:read"}, http.StatusNoContent, ""},
		{"dns list refuses other areas", http.MethodGet, "/dns/zones", []string{"account:read", "db:write"}, http.StatusForbidden, insufficientScopeBody},
		{"domain scope reads own domain", http.MethodGet, "/domains/" + scopeDomainA + "/dns/records", []string{"dns:domain:" + scopeDomainA}, http.StatusNoContent, ""},
		{"domain scope writes own domain", http.MethodPost, "/domains/" + scopeDomainA + "/dns/records", []string{"dns:domain:" + scopeDomainA}, http.StatusNoContent, ""},
		{"domain scope refused on other domain", http.MethodGet, "/domains/" + scopeDomainB + "/dns/records", []string{"dns:domain:" + scopeDomainA}, http.StatusForbidden, insufficientScopeBody},
		{"domain scope refused on malformed id", http.MethodGet, "/domains/not-a-uuid/dns/records", []string{"dns:domain:" + scopeDomainA}, http.StatusForbidden, insufficientScopeBody},
		{"area read scope admitted on malformed id", http.MethodGet, "/domains/not-a-uuid/dns/records", []string{"dns:read"}, http.StatusNoContent, ""},
		{"dns read refused on write", http.MethodPost, "/domains/" + scopeDomainA + "/dns/records", []string{"dns:read"}, http.StatusForbidden, insufficientScopeBody},
		{"dns write implies read", http.MethodGet, "/domains/" + scopeDomainB + "/dns/records", []string{"dns:write"}, http.StatusNoContent, ""},
		{"account read refused on dns", http.MethodGet, "/domains/" + scopeDomainA + "/dns/records", []string{"account:read"}, http.StatusForbidden, insufficientScopeBody},
		{"site scope refused on dns", http.MethodGet, "/domains/" + scopeDomainA + "/dns/records", []string{"sites:deploy", "sites:domain:" + scopeDomainA}, http.StatusForbidden, insufficientScopeBody},
		{"account read reads site", http.MethodGet, "/domains/" + scopeDomainA + "/static-site", []string{"account:read"}, http.StatusNoContent, ""},
		{"sites read reads site", http.MethodGet, "/domains/" + scopeDomainA + "/static-site", []string{"sites:read"}, http.StatusNoContent, ""},
		{"sites deploy reads site", http.MethodGet, "/domains/" + scopeDomainA + "/static-site", []string{"sites:deploy"}, http.StatusNoContent, ""},
		{"site domain scope reads own site", http.MethodGet, "/domains/" + scopeDomainA + "/static-site", []string{"sites:domain:" + scopeDomainA}, http.StatusNoContent, ""},
		{"site domain scope refused on other site", http.MethodGet, "/domains/" + scopeDomainB + "/static-site", []string{"sites:domain:" + scopeDomainA}, http.StatusForbidden, insufficientScopeBody},
		{"dns domain scope refused on site", http.MethodGet, "/domains/" + scopeDomainA + "/static-site", []string{"dns:domain:" + scopeDomainA, "dns:write"}, http.StatusForbidden, insufficientScopeBody},
		{"files write refused on site", http.MethodGet, "/domains/" + scopeDomainA + "/static-site", []string{"files:write"}, http.StatusForbidden, insufficientScopeBody},
		{"sites deploy deploys", http.MethodPost, "/domains/" + scopeDomainA + "/static-site/deploys", []string{"sites:deploy"}, http.StatusNoContent, ""},
		{"site domain scope deploys own site", http.MethodPost, "/domains/" + scopeDomainA + "/static-site/deploys", []string{"sites:domain:" + scopeDomainA}, http.StatusNoContent, ""},
		{"site domain scope compares ids not spelling", http.MethodPost, "/domains/" + scopeDomainA + "/static-site/deploys", []string{"sites:domain:" + strings.ToUpper(scopeDomainA)}, http.StatusNoContent, ""},
		{"site domain scope refused deploy on other site", http.MethodPost, "/domains/" + scopeDomainB + "/static-site/deploys", []string{"sites:domain:" + scopeDomainA}, http.StatusForbidden, insufficientScopeBody},
		{"sites read refused on deploy", http.MethodPost, "/domains/" + scopeDomainA + "/static-site/deploys", []string{"sites:read"}, http.StatusForbidden, insufficientScopeBody},
		{"account read refused on deploy", http.MethodPost, "/domains/" + scopeDomainA + "/static-site/deploys", []string{"account:read"}, http.StatusForbidden, insufficientScopeBody},
		{"wildcard deploys", http.MethodPost, "/domains/" + scopeDomainA + "/static-site/deploys", []string{"*"}, http.StatusNoContent, ""},
		{"site domain scope refused on malformed id", http.MethodPost, "/domains/not-a-uuid/static-site/deploys", []string{"sites:domain:" + scopeDomainA}, http.StatusForbidden, insufficientScopeBody},
		{"sites deploy admitted on malformed id", http.MethodPost, "/domains/not-a-uuid/static-site/deploys", []string{"sites:deploy"}, http.StatusNoContent, ""},
		{"sites read admitted on malformed id read", http.MethodGet, "/domains/not-a-uuid/static-site", []string{"sites:read"}, http.StatusNoContent, ""},
		// chi routes on RawPath when the path carries an escaped slash;
		// the gate has to resolve the same route or it would deny (or
		// judge) a request against the wrong pattern.
		{"escaped path resolves like the router", http.MethodGet, "/files/a%2Fb", []string{"files:read"}, http.StatusNoContent, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := serve(router, withToken(httptest.NewRequest(tt.method, tt.path, nil), tt.scopes...))

			assert.Equal(t, tt.wantCode, rec.Code, "body: %s", rec.Body.String())
			if tt.wantBody != "" {
				assert.JSONEq(t, tt.wantBody, rec.Body.String())
			}
		})
	}
}

// Browser sessions are not restricted by token policies, including
// session-only routes and routes nobody declared.
func TestScopedRouterPassesJWTRequests(t *testing.T) {
	router, _ := scopedTestRouter()
	router.Get("/undeclared", noContent)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api-tokens"},
		{http.MethodPost, "/databases"},
		{http.MethodPut, "/settings"},
		{http.MethodPost, "/domains/" + scopeDomainB + "/dns/records"},
		{http.MethodPost, "/domains/" + scopeDomainB + "/static-site/deploys"},
		{http.MethodGet, "/undeclared"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := serve(router, withJWT(httptest.NewRequest(tc.method, tc.path, nil)))
			assert.Equal(t, http.StatusNoContent, rec.Code)
		})
	}

	// The account router's JWT authenticator path does not tag every
	// request; an untagged request is a session, never a token.
	rec := serve(router, httptest.NewRequest(http.MethodPost, "/api-tokens", nil))
	assert.Equal(t, http.StatusNoContent, rec.Code)
}

// A route registered on the underlying chi router, bypassing the
// scoped registration, is refused to every API token. Unknown paths and
// methods are refused too, so no lookup gap turns into an allow.
func TestScopedRouterDeniesUndeclaredRoutesToAPITokens(t *testing.T) {
	router, _ := scopedTestRouter()
	router.Get("/raw", noContent)
	router.Route("/nested", func(r chi.Router) {
		r.Post("/child", noContent)
	})

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/raw"},
		{http.MethodPost, "/nested/child"},
		{http.MethodGet, "/does-not-exist"},
		{http.MethodDelete, "/databases"},
		{"PROPFIND", "/databases"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			rec := serve(router, withToken(httptest.NewRequest(tc.method, tc.path, nil), "*"))
			assert.Equal(t, http.StatusForbidden, rec.Code)
			assert.JSONEq(t, tokenRouteDeniedBody, rec.Body.String())
		})
	}

	// Browser sessions keep the router's normal behaviour on the same paths.
	assert.Equal(t, http.StatusNoContent, serve(router, withJWT(httptest.NewRequest(http.MethodGet, "/raw", nil))).Code)
	assert.Equal(t, http.StatusNoContent, serve(router, withJWT(httptest.NewRequest(http.MethodPost, "/nested/child", nil))).Code)
	assert.Equal(t, http.StatusNotFound, serve(router, withJWT(httptest.NewRequest(http.MethodGet, "/does-not-exist", nil))).Code)
	assert.Equal(t, http.StatusMethodNotAllowed, serve(router, withJWT(httptest.NewRequest(http.MethodDelete, "/databases", nil))).Code)
}

// The production account router is a sub-router mounted under /api/account.
// The gate must resolve routes relative to its own mux, not the full URL.
func TestScopedRouterResolvesRoutesWhenMounted(t *testing.T) {
	parent := chi.NewRouter()
	parent.Route("/api", func(r chi.Router) {
		r.Route("/account", func(r chi.Router) {
			s := mw.NewScopedRouter(r)
			s.Post("/databases", mw.AnyScope("db:write"), noContent)
			s.Get("/domains/{domainID}/dns/records", mw.DNSDomainScope("domainID", false), noContent)
		})
	})

	rec := serve(parent, withToken(httptest.NewRequest(http.MethodPost, "/api/account/databases", nil), "db:write"))
	assert.Equal(t, http.StatusNoContent, rec.Code)

	rec = serve(parent, withToken(httptest.NewRequest(http.MethodPost, "/api/account/databases", nil), "dns:read"))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.JSONEq(t, insufficientScopeBody, rec.Body.String())

	rec = serve(parent, withToken(httptest.NewRequest(http.MethodGet, "/api/account/domains/"+scopeDomainA+"/dns/records", nil), "dns:domain:"+scopeDomainA))
	assert.Equal(t, http.StatusNoContent, rec.Code)

	rec = serve(parent, withToken(httptest.NewRequest(http.MethodGet, "/api/account/domains/"+scopeDomainB+"/dns/records", nil), "dns:domain:"+scopeDomainA))
	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// Allowed answers with the same decision the gate enforces, so callers
// can audit the policy table without dispatching to handlers.
func TestScopedRouterAllowedMatchesGate(t *testing.T) {
	router, s := scopedTestRouter()

	cases := []struct {
		req  *http.Request
		want bool
	}{
		{withToken(httptest.NewRequest(http.MethodPost, "/databases", nil), "db:write"), true},
		{withToken(httptest.NewRequest(http.MethodPost, "/databases", nil), "db:read"), false},
		{withToken(httptest.NewRequest(http.MethodPost, "/api-tokens", nil), "*"), false},
		{withToken(httptest.NewRequest(http.MethodGet, "/unknown", nil), "*"), false},
		{withJWT(httptest.NewRequest(http.MethodPost, "/api-tokens", nil)), true},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, s.Allowed(tc.req), "%s %s", tc.req.Method, tc.req.URL.Path)
		gateAllowed := serve(router, tc.req).Code != http.StatusForbidden
		assert.Equal(t, tc.want, gateAllowed, "gate disagrees for %s %s", tc.req.Method, tc.req.URL.Path)
	}
}

func TestScopedRouterUndeclaredReportsBypassingRoutes(t *testing.T) {
	router, s := scopedTestRouter()

	undeclared, err := s.Undeclared()
	require.NoError(t, err)
	assert.Empty(t, undeclared, "every route registered through the scoped router is declared")

	router.Get("/raw", noContent)
	router.With(func(next http.Handler) http.Handler { return next }).Delete("/inline", noContent)
	router.Route("/nested", func(r chi.Router) {
		r.Post("/child", noContent)
	})

	undeclared, err = s.Undeclared()
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"GET /raw", "DELETE /inline", "POST /nested/child"}, undeclared)
}

func TestScopedRouterDeniesReplacedHandlers(t *testing.T) {
	for _, inline := range []bool{false, true} {
		name := "direct"
		if inline {
			name = "inline"
		}
		t.Run(name, func(t *testing.T) {
			router := chi.NewRouter()
			s := mw.NewScopedRouter(router)
			s.Get("/settings", mw.AnyScope("account:read"), noContent)
			called := false
			var raw chi.Router = router
			if inline {
				raw = router.With(func(next http.Handler) http.Handler { return next })
			}
			raw.Get("/settings", func(w http.ResponseWriter, _ *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			})

			undeclared, err := s.Undeclared()
			require.NoError(t, err)
			assert.Equal(t, []string{"GET /settings"}, undeclared)
			for _, scope := range []string{"account:read", "*"} {
				req := withToken(httptest.NewRequest(http.MethodGet, "/settings", nil), scope)
				assert.False(t, s.Allowed(req))
				rec := serve(router, req)
				assert.Equal(t, http.StatusForbidden, rec.Code)
				assert.JSONEq(t, tokenRouteDeniedBody, rec.Body.String())
				assert.False(t, called, "undeclared handler ran")
			}

			rec := serve(router, withJWT(httptest.NewRequest(http.MethodGet, "/settings", nil)))
			assert.Equal(t, http.StatusNoContent, rec.Code)
			assert.True(t, called, "JWT did not reach replacement handler")
		})
	}
}

func TestScopedRouterConcurrentPolicyReads(t *testing.T) {
	router, s := scopedTestRouter()
	for range 16 {
		t.Run("request", func(t *testing.T) {
			t.Parallel()
			req := withToken(httptest.NewRequest(http.MethodPost, "/databases", nil), "db:write")
			assert.True(t, s.Allowed(req))
			assert.Equal(t, http.StatusNoContent, serve(router, req).Code)
			req = withToken(httptest.NewRequest(http.MethodPost, "/api-tokens", nil), "*")
			assert.False(t, s.Allowed(req))
			assert.Equal(t, http.StatusForbidden, serve(router, req).Code)
		})
	}
}

func TestScopedRouterRejectsInvalidDeclarations(t *testing.T) {
	tests := []struct {
		name     string
		register func(s *mw.ScopedRouter)
	}{
		{"zero policy", func(s *mw.ScopedRouter) { s.Get("/x", mw.ScopePolicy{}, noContent) }},
		{"any scope without scopes", func(s *mw.ScopedRouter) { s.Get("/x", mw.AnyScope(), noContent) }},
		{"any scope with blank scope", func(s *mw.ScopedRouter) { s.Get("/x", mw.AnyScope(""), noContent) }},
		{"dns domain without parameter", func(s *mw.ScopedRouter) { s.Get("/x", mw.DNSDomainScope("", false), noContent) }},
		{"dns domain parameter missing from pattern", func(s *mw.ScopedRouter) {
			s.Get("/domains/{id}", mw.DNSDomainScope("domainID", false), noContent)
		}},
		{"static site without parameter", func(s *mw.ScopedRouter) { s.Get("/x", mw.StaticSiteScope("", false), noContent) }},
		{"static site parameter missing from pattern", func(s *mw.ScopedRouter) {
			s.Post("/domains/{id}/static-site/deploys", mw.StaticSiteScope("domainID", true), noContent)
		}},
		{"duplicate declaration", func(s *mw.ScopedRouter) {
			s.Get("/x", mw.AnyScope("account:read"), noContent)
			s.Get("/x", mw.AnyScope("*"), noContent)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := mw.NewScopedRouter(chi.NewRouter())
			assert.Panics(t, func() { tt.register(s) })
		})
	}
}

// TokenScopes is what the API reference publishes for each route, so it
// must name exactly the scopes the gate admits: every listed scope alone
// passes, and a token without any of them is refused.
func TestScopePolicyTokenScopesMatchGate(t *testing.T) {
	router, _ := scopedTestRouter()
	want := map[string][]string{
		"GET /databases":                               {"*", "db:read", "db:write"},
		"POST /databases":                              {"*", "db:write"},
		"PUT /settings":                                {"*"},
		"PATCH /settings":                              {"*"},
		"DELETE /settings":                             {"*"},
		"POST /api-tokens":                             nil,
		"GET /dns/zones":                               {"*", "dns:read", "dns:write", "dns:domain:<id>"},
		"GET /files/{name}":                            {"*", "files:read"},
		"GET /domains/{domainID}/dns/records":          {"*", "dns:read", "dns:write", "dns:domain:{domainID}"},
		"POST /domains/{domainID}/dns/records":         {"*", "dns:write", "dns:domain:{domainID}"},
		"GET /domains/{domainID}/static-site":          {"*", "sites:read", "sites:deploy", "account:read", "sites:domain:{domainID}"},
		"POST /domains/{domainID}/static-site/deploys": {"*", "sites:deploy", "sites:domain:{domainID}"},
	}
	concrete := strings.NewReplacer("{domainID}", scopeDomainA, "{name}", "a.txt")
	scopeIDs := strings.NewReplacer("{domainID}", scopeDomainA, "<id>", scopeDomainA)

	seen := 0
	err := chi.Walk(router, func(method, route string, h http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := method + " " + route
		p, handler, ok := mw.PolicyOf(h)
		require.True(t, ok, key)
		require.NotNil(t, handler, key)
		expected, known := want[key]
		require.True(t, known, key)
		assert.Equal(t, expected, p.TokenScopes(), key)
		seen++

		path := concrete.Replace(route)
		for _, scope := range p.TokenScopes() {
			req := withToken(httptest.NewRequest(method, path, nil), scopeIDs.Replace(scope))
			assert.Equal(t, http.StatusNoContent, serve(router, req).Code, "%s with %s", key, scope)
		}
		// A scope bound to the URL's domain must not admit another domain.
		others := []string{"mail:read"}
		for _, scope := range p.TokenScopes() {
			if strings.Contains(scope, "{domainID}") {
				others = append(others, strings.ReplaceAll(scope, "{domainID}", scopeDomainB))
			}
		}
		req := withToken(httptest.NewRequest(method, path, nil), others...)
		assert.Equal(t, http.StatusForbidden, serve(router, req).Code, "%s without a listed scope", key)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, len(want), seen)
}

// PolicyOf names the handler a route was declared with, also when the
// static-site guard wraps it for serving: the API reference reads its doc
// comment through that name.
func TestPolicyOfReturnsTheDeclaredHandler(t *testing.T) {
	router := chi.NewRouter()
	s := mw.NewScopedRouter(router)
	s.GuardStatic(func(http.ResponseWriter, *http.Request) bool { return true })
	s.Get("/both", mw.ServesKinds(mw.AnyScope("*"), models.KindHosting, models.KindStatic), noContent)
	err := chi.Walk(router, func(_, _ string, h http.Handler, _ ...func(http.Handler) http.Handler) error {
		_, handler, ok := mw.PolicyOf(h)
		require.True(t, ok)
		assert.Equal(t, reflect.ValueOf(noContent).Pointer(), reflect.ValueOf(handler).Pointer())
		return nil
	})
	require.NoError(t, err)
}

func TestPolicyOfIgnoresPlainHandlers(t *testing.T) {
	_, _, ok := mw.PolicyOf(http.HandlerFunc(noContent))
	assert.False(t, ok)
}
