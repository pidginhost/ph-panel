// Package apiref builds the API reference published in the book from the
// panel's chi router, so the reference lists exactly the routes the panel
// serves and the token scopes its gate enforces.
package apiref

import (
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

// Surface is a group of routes that share their caller and credential.
type Surface struct {
	Name   string
	Caller string
	Auth   string
	// Roles are the panel user roles that may call the surface; none
	// when the credential is not a user session.
	Roles []string
	// Scheme is the OpenAPI security scheme of the surface; empty for
	// public routes.
	Scheme string
	// TokenScopes marks the surface whose routes also take API tokens.
	TokenScopes bool
	// match holds route patterns; one ending in "/" matches every route
	// below it, and the longest match wins.
	match []string
}

// Surfaces lists every caller class, in the order the reference shows them.
var Surfaces = []*Surface{
	{
		Name: "Public", Caller: "Anyone", Auth: "None. The sign-in routes take credentials or a one-time code in the body.",
		match: []string{
			"/mail/config-v1.1.xml", "/.well-known/autoconfig/mail/config-v1.1.xml", "/autodiscover/autodiscover.xml",
			"/api/health", "/api/info", "/api/branding", "/api/branding/logo/", "/api/downloads/", "/api/auth/",
		},
	},
	{
		Name: "Signed-in user", Caller: "Any signed-in owner, reseller or account user", Auth: "Session JWT",
		Roles: []string{"owner", "reseller", "account"}, Scheme: "BearerJWT",
		match: []string{"/api/auth/2fa/", "/api/auth/me/", "/api/whitelabel/effective", "/api/apps/"},
	},
	{
		Name: "Whitelabel settings", Caller: "Owner or reseller", Auth: "Session JWT",
		Roles: []string{"owner", "reseller"}, Scheme: "BearerJWT",
		match: []string{"/api/whitelabel/"},
	},
	{
		Name: "Owner", Caller: "Owner", Auth: "Session JWT",
		Roles: []string{"owner"}, Scheme: "BearerJWT",
		match: []string{"/api/admin/"},
	},
	{
		Name: "Reseller", Caller: "Owner or reseller", Auth: "Session JWT",
		Roles: []string{"owner", "reseller"}, Scheme: "BearerJWT",
		match: []string{"/api/reseller/"},
	},
	{
		Name: "Account", Caller: "Account user", Auth: "Session JWT, or an API token with one of the listed scopes",
		Roles: []string{"account"}, Scheme: "BearerJWT", TokenScopes: true,
		match: []string{"/api/account/"},
	},
	{
		Name: "Billing", Caller: "Service client", Auth: "Service credential (phsv_) from an allowed address",
		Scheme: "ServiceCredential", match: []string{"/api/service/v1/"},
	}, {
		Name: "Static site deploy", Caller: "Holder of a deploy ticket", Auth: "Deploy ticket (phsd_) as a bearer token",
		Scheme: "DeployTicket",
		match:  []string{"/api/static-deploys/"},
	},
	{
		Name: "Agent install", Caller: "A node being enrolled", Auth: "Bootstrap token in the token query parameter. Bootstrap consumes the token. Downloading the script does not",
		Scheme: "BootstrapToken",
		match:  []string{"/api/install/agent.sh"},
	},
	{
		Name: "CSM", Caller: "The CSM security monitor on a node", Auth: "HMAC signature of the body in X-CSM-Signature",
		Scheme: "CSMSignature",
		match:  []string{"/api/csm/"},
	},
	{
		Name: "Internal", Caller: "Panel services such as webmail", Auth: "Shared service token as a bearer token",
		Scheme: "ServiceToken",
		match:  []string{"/api/internal/"},
	},
}

// Operation is one method on one route.
type Operation struct {
	Method  string
	Path    string
	Surface *Surface
	// Scopes lists the API token scopes that admit the operation, any one
	// of which is enough. Nil on the account surface means session only.
	Scopes  []string
	Summary string
}

var methodOrder = []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodTrace}

// Walk lists every operation on router, sorted by path and method. docs maps
// a handler's function name, as runtime.FuncForPC reports it, to its summary.
// A route that no surface claims is an error, so a new mount cannot reach
// the reference unlabelled.
func Walk(router chi.Routes, docs map[string]string) ([]Operation, error) {
	var ops []Operation
	var unclaimed []string
	err := chi.Walk(router, func(method, route string, h http.Handler, _ ...func(http.Handler) http.Handler) error {
		surface := surfaceOf(route)
		if surface == nil {
			unclaimed = append(unclaimed, method+" "+route)
			return nil
		}
		op := Operation{Method: method, Path: route, Surface: surface}
		if policy, inner, ok := mw.PolicyOf(h); ok {
			op.Scopes = policy.TokenScopes()
			h = inner
		}
		if !surface.TokenScopes {
			op.Scopes = nil
		}
		op.Summary = docs[funcName(h)]
		ops = append(ops, op)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walking routes: %w", err)
	}
	if len(unclaimed) > 0 {
		slices.Sort(unclaimed)
		return nil, fmt.Errorf("routes in no API surface: %s", strings.Join(unclaimed, ", "))
	}
	slices.SortFunc(ops, func(a, b Operation) int {
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return slices.Index(methodOrder, a.Method) - slices.Index(methodOrder, b.Method)
	})
	return ops, nil
}

func surfaceOf(route string) *Surface {
	var best *Surface
	bestLen := -1
	for _, s := range Surfaces {
		for _, m := range s.match {
			if (m == route || strings.HasSuffix(m, "/") && strings.HasPrefix(route, m)) && len(m) > bestLen {
				best, bestLen = s, len(m)
			}
		}
	}
	return best
}

func funcName(h http.Handler) string {
	v := reflect.ValueOf(h)
	if v.Kind() != reflect.Func {
		return ""
	}
	fn := runtime.FuncForPC(v.Pointer())
	if fn == nil {
		return ""
	}
	return strings.TrimSuffix(fn.Name(), "-fm")
}

// openAPIPath strips chi regexps, including nested braces in quantifiers
// such as {id:[0-9]{2,4}}. The router has already checked brace balance.
func openAPIPath(route string) string {
	var path strings.Builder
	depth := 0
	inRegexp := false
	for _, r := range route {
		switch r {
		case '{':
			depth++
		case ':':
			if depth > 0 {
				inRegexp = true
			}
		case '}':
			depth--
			if depth == 0 {
				inRegexp = false
			}
		}
		if !inRegexp {
			path.WriteRune(r)
		}
	}
	return path.String()
}

var pathParam = regexp.MustCompile(`\{([^}]+)\}`)

func pathParams(path string) []string {
	var names []string
	for _, m := range pathParam.FindAllStringSubmatch(path, -1) {
		names = append(names, m[1])
	}
	return names
}
