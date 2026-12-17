package middleware

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

const (
	scopeDeniedBody = `{"error":"insufficient token scope"}`
	routeDeniedBody = `{"error":"endpoint not available to api tokens"}`
)

type scopePolicyKind int

const (
	scopePolicyUnset scopePolicyKind = iota
	scopePolicyAny
	scopePolicySessionOnly
	scopePolicyDNSDomain
	scopePolicyAnyDNS
	scopePolicyStaticSite
)

// ScopePolicy states which API tokens may call one route. It never
// restricts a browser (JWT) session. The zero value is not a policy:
// registering a route with it panics, so a route cannot be declared
// without deciding its scope.
type ScopePolicy struct {
	hosting, static bool
	kind            scopePolicyKind
	scopes          []string
	param           string
	write           bool
}

// ServesKinds applies to sessions and tokens alike. Every account route
// declares its kinds next to its credential policy.
func ServesKinds(p ScopePolicy, kinds ...string) ScopePolicy {
	for _, k := range kinds {
		switch k {
		case models.KindHosting:
			p.hosting = true
		case models.KindStatic:
			p.static = true
		default:
			panic("invalid account kind")
		}
	}
	if !p.hosting {
		panic("account routes require hosting policy")
	}
	return p
}

func (s *ScopedRouter) MissingKinds() []string {
	var missing []string
	for key, rt := range s.routes {
		if !rt.policy.hosting {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	return missing
}

// AnyScope admits a token that holds "*" or at least one of scopes.
func AnyScope(scopes ...string) ScopePolicy {
	return ScopePolicy{kind: scopePolicyAny, scopes: scopes}
}

// SessionOnly admits no API token, whatever its scopes. It is for
// routes that manage credentials or identity, where a token acting on
// its own behalf could outlive its revocation or widen its own access.
func SessionOnly() ScopePolicy {
	return ScopePolicy{kind: scopePolicySessionOnly}
}

// DNSDomainScope admits a token that may read (or, with write, change)
// DNS for the domain whose id is in the chi URL parameter param. The
// rules are HasDomainScope's: "*", dns:write, dns:read for reads, or
// dns:domain:<id> for that one domain.
func DNSDomainScope(param string, write bool) ScopePolicy {
	return ScopePolicy{kind: scopePolicyDNSDomain, param: param, write: write}
}

// StaticSiteScope admits a token that may read (or, with deploy, deploy
// to) the static site of the domain whose id is in the chi URL parameter
// param: "*", sites:deploy, or sites:domain:<id> for that one domain;
// reads also take sites:read and account:read.
func StaticSiteScope(param string, deploy bool) ScopePolicy {
	return ScopePolicy{kind: scopePolicyStaticSite, param: param, write: deploy}
}

// AnyDNSScope admits a token that holds any DNS scope, including a
// single dns:domain:<id>. The handler must filter what it returns per
// domain with HasDomainScope.
func AnyDNSScope() ScopePolicy {
	return ScopePolicy{kind: scopePolicyAnyDNS}
}

// TokenScopes lists the token scopes the policy admits, any one of which
// is enough; nil means no API token is admitted. A scope bound to the
// domain in the URL is written with its parameter, as in
// dns:domain:{domainID}; dns:domain:<id> stands for any domain.
func (p ScopePolicy) TokenScopes() []string {
	switch p.kind {
	case scopePolicyAny:
		scopes := []string{"*"}
		for _, s := range p.scopes {
			if s != "*" {
				scopes = append(scopes, s)
			}
		}
		return scopes
	case scopePolicyDNSDomain:
		if p.write {
			return []string{"*", "dns:write", "dns:domain:{" + p.param + "}"}
		}
		return []string{"*", "dns:read", "dns:write", "dns:domain:{" + p.param + "}"}
	case scopePolicyAnyDNS:
		return []string{"*", "dns:read", "dns:write", "dns:domain:<id>"}
	case scopePolicyStaticSite:
		if p.write {
			return []string{"*", "sites:deploy", "sites:domain:{" + p.param + "}"}
		}
		return []string{"*", "sites:read", "sites:deploy", "account:read", "sites:domain:{" + p.param + "}"}
	default:
		return nil
	}
}

// PolicyOf returns the policy and handler of a route registered through a
// ScopedRouter, as chi.Walk reports it. ok is false for any other handler.
func PolicyOf(h http.Handler) (policy ScopePolicy, handler http.HandlerFunc, ok bool) {
	rt, ok := h.(*scopedRoute)
	if !ok {
		return ScopePolicy{}, nil, false
	}
	return rt.policy, rt.declared, true
}

func (p ScopePolicy) validate(pattern string) error {
	switch p.kind {
	case scopePolicyAny:
		if len(p.scopes) == 0 {
			return fmt.Errorf("no scopes")
		}
		for _, s := range p.scopes {
			if strings.TrimSpace(s) == "" {
				return fmt.Errorf("blank scope")
			}
		}
	case scopePolicySessionOnly, scopePolicyAnyDNS:
	case scopePolicyDNSDomain, scopePolicyStaticSite:
		if p.param == "" {
			return fmt.Errorf("no domain parameter")
		}
		if !strings.Contains(pattern, "{"+p.param+"}") && !strings.Contains(pattern, "{"+p.param+":") {
			return fmt.Errorf("pattern has no {%s} parameter", p.param)
		}
	default:
		return fmt.Errorf("no policy")
	}
	return nil
}

// allows reports whether the API token on ctx satisfies the policy.
// params holds the URL parameters of the matched route.
func (p ScopePolicy) allows(ctx context.Context, params *chi.Context) bool {
	scopes := APITokenScopesFromCtx(ctx)
	switch p.kind {
	case scopePolicyAny:
		return hasScope(scopes, p.scopes)
	case scopePolicyDNSDomain:
		domainID, err := uuid.Parse(params.URLParam(p.param))
		if err != nil {
			// No domain to match a dns:domain:<id> scope against. A
			// token with DNS access to every domain still gets through
			// so the handler can answer the malformed id itself.
			if p.write {
				return hasScope(scopes, []string{"dns:write"})
			}
			return hasScope(scopes, []string{"dns:read", "dns:write"})
		}
		return HasDomainScope(ctx, domainID, p.write)
	case scopePolicyStaticSite:
		// Account-wide site scopes first, so a malformed id still
		// reaches the handler for its own answer.
		areaWide := []string{"sites:deploy"}
		if !p.write {
			areaWide = append(areaWide, "sites:read", "account:read")
		}
		if hasScope(scopes, areaWide) {
			return true
		}
		domainID, err := uuid.Parse(params.URLParam(p.param))
		return err == nil && hasDomainIDScope(scopes, "sites:domain:", domainID)
	case scopePolicyAnyDNS:
		for _, s := range scopes {
			if s == "*" || s == "dns:read" || s == "dns:write" || strings.HasPrefix(s, "dns:domain:") {
				return true
			}
		}
		return false
	default:
		return false
	}
}

// ScopedRouter registers routes on a chi router together with the
// API-token policy each one requires, and installs a gate on that
// router that enforces the policies. The gate is default-deny: an API
// token is refused on any route that was not registered here, which
// includes routes added to the underlying chi router directly, nested
// sub-routers, and paths that match no route at all.
//
// Registration happens at startup and must finish before Allowed is
// called or the router serves requests. The policy table is then read-only.
type ScopedRouter struct {
	router      chi.Router
	routes      map[string]*scopedRoute
	policies    func() map[string]ScopePolicy
	staticGuard func(http.ResponseWriter, *http.Request) bool
}

// The handler identity binds a policy to its declaration. A raw chi
// registration replacing the same method and pattern must not inherit it.
type scopedRoute struct {
	policy  ScopePolicy
	handler http.HandlerFunc
	// declared is the handler as registered, before any static-site guard.
	declared http.HandlerFunc
}

func (rt *scopedRoute) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	kind := AccountKindFromCtx(r.Context())
	if kind == models.KindStatic && !rt.policy.static {
		httputil.RespondError(w, http.StatusConflict, "not_available_on_static")
		return
	}
	rt.handler(w, r)
}

// NewScopedRouter installs the scope gate on r. It must be called
// before any route is registered on r, as chi requires of middleware.
func NewScopedRouter(r chi.Router) *ScopedRouter {
	s := &ScopedRouter{router: r, routes: make(map[string]*scopedRoute)}
	s.policies = sync.OnceValue(func() map[string]ScopePolicy {
		policies, _, err := s.registeredPolicies()
		if err != nil {
			panic(err)
		}
		return policies
	})
	r.Use(s.gate)
	return s
}

func (s *ScopedRouter) Get(pattern string, p ScopePolicy, h http.HandlerFunc) {
	s.handle(http.MethodGet, pattern, p, h)
}

func (s *ScopedRouter) Post(pattern string, p ScopePolicy, h http.HandlerFunc) {
	s.handle(http.MethodPost, pattern, p, h)
}

func (s *ScopedRouter) Put(pattern string, p ScopePolicy, h http.HandlerFunc) {
	s.handle(http.MethodPut, pattern, p, h)
}

func (s *ScopedRouter) Patch(pattern string, p ScopePolicy, h http.HandlerFunc) {
	s.handle(http.MethodPatch, pattern, p, h)
}

func (s *ScopedRouter) Delete(pattern string, p ScopePolicy, h http.HandlerFunc) {
	s.handle(http.MethodDelete, pattern, p, h)
}

// handle panics on an invalid or duplicate declaration. Both are
// programming errors in static route wiring, and chi itself panics on
// malformed patterns at the same point.
// GuardStatic runs after the route has matched and its scope and kind
// checks have passed. Only static accounts need the extra site check.
func (s *ScopedRouter) GuardStatic(guard func(http.ResponseWriter, *http.Request) bool) {
	s.staticGuard = guard
}

func (s *ScopedRouter) handle(method, pattern string, p ScopePolicy, h http.HandlerFunc) {
	key := routeKey(method, pattern)
	if err := p.validate(pattern); err != nil {
		panic(fmt.Sprintf("scoped router: %s: invalid token policy: %v", key, err))
	}
	if _, dup := s.routes[key]; dup {
		panic(fmt.Sprintf("scoped router: %s: declared twice", key))
	}
	rt := &scopedRoute{policy: p, handler: h, declared: h}
	if p.static && s.staticGuard != nil {
		rt.handler = func(w http.ResponseWriter, r *http.Request) {
			if AccountKindFromCtx(r.Context()) != models.KindStatic || s.staticGuard(w, r) {
				h(w, r)
			}
		}
	}
	s.routes[key] = rt
	s.router.Method(method, pattern, rt)
}

// Allowed reports whether the router lets r through to its handler.
// Requests that are not API-token requests are always allowed.
func (s *ScopedRouter) Allowed(r *http.Request) bool {
	return s.denial(r) == ""
}

// Undeclared lists every route on the underlying router, as
// "METHOD pattern", that was not registered through the ScopedRouter.
// API tokens are refused on all of them.
func (s *ScopedRouter) Undeclared() ([]string, error) {
	_, missing, err := s.registeredPolicies()
	return missing, err
}

func (s *ScopedRouter) registeredPolicies() (map[string]ScopePolicy, []string, error) {
	policies := make(map[string]ScopePolicy)
	var missing []string
	err := chi.Walk(s.router, func(method, route string, h http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := routeKey(method, route)
		rt, ok := h.(*scopedRoute)
		if !ok || s.routes[key] != rt {
			missing = append(missing, key)
		} else {
			policies[key] = rt.policy
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("walking routes: %w", err)
	}
	sort.Strings(missing)
	return policies, missing, nil
}

func (s *ScopedRouter) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body := s.denial(r); body != "" {
			http.Error(w, body, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// denial returns the error body to refuse r with, or "" when r may
// proceed.
func (s *ScopedRouter) denial(r *http.Request) string {
	if AuthMethodFromCtx(r.Context()) != AuthMethodAPIToken {
		return ""
	}
	method, path := routeTarget(r)
	params := chi.NewRouteContext()
	pattern := s.router.Find(params, method, path)
	p, ok := s.policies()[routeKey(method, pattern)]
	if !ok || p.kind == scopePolicySessionOnly {
		return routeDeniedBody
	}
	if !p.allows(r.Context(), params) {
		return scopeDeniedBody
	}
	return ""
}

// routeTarget returns the method and path the router will route r on,
// using the same inputs as chi's Mux.routeHTTP: a parent router that
// mounted this one has already trimmed its own prefix into RoutePath,
// and an escaped path is matched on its raw form.
func routeTarget(r *http.Request) (method, path string) {
	method = r.Method
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		if rctx.RouteMethod != "" {
			method = rctx.RouteMethod
		}
		path = rctx.RoutePath
	}
	if path == "" {
		path = r.URL.Path
		if r.URL.RawPath != "" {
			path = r.URL.RawPath
		}
		if path == "" {
			path = "/"
		}
	}
	return method, path
}

func routeKey(method, pattern string) string {
	return method + " " + pattern
}
