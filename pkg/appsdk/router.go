package appsdk

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// AppConfig holds common configuration for all PH Panel apps.
type AppConfig struct {
	Name      string
	Version   string
	StaticDir string
	JWTSecret string
	PanelURL  string
	// BasePath is the decoded URL prefix the app is mounted under with the prefix
	// stripped before the router sees the request (e.g. "/dns-manager" in
	// deploy/combined). Launch redirects and session cookies are scoped to
	// it. Empty means the app owns the origin root.
	BasePath string
	// AllowedOrigins is the CORS allowlist for genuine cross-origin callers
	// (e.g. a developer running the SPA on a separate host). Empty means
	// same-origin only, which is the production and default-dev topology. Only
	// HTTP(S) origins are accepted; malformed entries are ignored.
	AllowedOrigins []string
}

// NewRouter creates a fully configured chi router with bootstrap, session management,
// preferences, health/info endpoints, and CORS. The app mounts its specific endpoints
// via the mountRoutes callback, which receives a sub-router already scoped to the session.
func NewRouter[T any](
	cfg AppConfig,
	store *Store[T],
	factory AdapterFactory[T],
	mountRoutes func(r chi.Router),
) *chi.Mux {
	r := chi.NewRouter()

	r.Use(stripLegacyLaunchParameters(normalizeBasePath(cfg.BasePath)))
	r.Use(middleware.RequestID)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(CORSMiddleware(cfg.AllowedOrigins))

	r.Route("/api", func(r chi.Router) {
		r.Use(limitRequestBody)
		r.Get("/health", HealthHandler)
		r.Get("/info", InfoHandler(cfg.Name, cfg.Version))
		r.Get("/session/me", HandleSessionMe(store, cfg.PanelURL, cfg.Name, cfg.BasePath))
		r.Post("/session/logout", HandleLogout(store, cfg.Name, cfg.BasePath))

		// Cookie-scoped session: the id lives only in the HttpOnly session
		// cookie, never in the URL. CSRF double-submit guards mutating requests.
		// The only way in is the form-POST launch at "/" (below); the
		// pre-cookie JSON bootstrap and /s/{sessionId} URL-scoped routes
		// are gone — a session id must never appear in a URL.
		r.Group(func(r chi.Router) {
			r.Use(CookieSessionMiddleware(store, cfg.Name))
			r.Use(CSRFMiddleware(cfg.Name))
			r.Get("/preferences", HandleGetPrefs)
			r.Put("/preferences", HandleSetPrefs)
			mountRoutes(r)
		})
	})

	// Form-POST launch: panel submits a hidden form to "/" with
	// the bootstrap token in the body. The handler validates,
	// sets a session cookie, and 303-redirects to the app root — the
	// SPA then boots from the cookie instead of a URL token.
	// This is what keeps the JWT out of access logs and history.
	r.Post("/", HandleBootstrapForm(store, cfg.JWTSecret, cfg.PanelURL, cfg.Name, cfg.BasePath, factory))

	if cfg.StaticDir != "" {
		// Explicit GET "/" handler is required: chi treats a method
		// mismatch on a registered path as 405 Method Not Allowed and
		// short-circuits before NotFound fires. Without this the
		// 303-See-Other redirect issued by HandleBootstrapForm —
		// which the browser follows as GET / — bounces with 405 and
		// the SPA never loads. NotFound covers every other path
		// (deep-linked SPA routes like /folders/<id>) by serving the
		// static index.html bundled in StaticDir.
		spa := SPAHandler(cfg.StaticDir).ServeHTTP
		r.Get("/", spa)
		r.NotFound(spa)
	}

	return r
}

// MaxRequestBodyBytes caps every /api request body. One app process serves
// every tenant, so an unbounded body lets one of them exhaust its memory.
// File-manager editor saves use base64 so JSON escaping cannot exceed this
// budget for a file that fits the preview limit.
const MaxRequestBodyBytes = 32 << 20

// limitRequestBody refuses a declared oversized body at once and stops
// reading an undeclared one at the cap.
func limitRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > MaxRequestBodyBytes {
			WriteError(w, http.StatusRequestEntityTooLarge, "request_too_large")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// stripLegacyLaunchParameters discards old token-bearing query parameters
// before the request reaches access logging or the SPA. The removed launch
// flow is not accepted, but stale links must not leave credentials visible in
// browser history or same-origin Referer headers. basePath is the normalised
// mount prefix; the redirect puts it back in front of the stripped path.
func stripLegacyLaunchParameters(basePath string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				next.ServeHTTP(w, r)
				return
			}
			if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
				next.ServeHTTP(w, r)
				return
			}
			cleanQuery, removed := removeLegacyLaunchParameters(r.URL.RawQuery)
			if !removed {
				next.ServeHTTP(w, r)
				return
			}

			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			// #nosec G710 -- sameOriginTarget returns a path on this origin by
			// construction (no scheme, host or opaque part can survive it), and
			// normalizeBasePath yields "" or an escaped single-slash path; the
			// taint analyser cannot see through the sanitisers. Covered by
			// TestStripLegacyLaunchParametersRedirectsRootRelative and
			// TestNormalizeBasePath.
			http.Redirect(w, r, basePath+sameOriginTarget(r.URL, cleanQuery), http.StatusSeeOther)
		})
	}
}

// normalizeBasePath turns AppConfig.BasePath into "" for a root mount or an
// escaped "/prefix" with exactly one leading slash and no trailing slash, so
// prepending it to a root-relative path can never form "//host".
func normalizeBasePath(basePath string) string {
	trimmed := strings.Trim(strings.TrimSpace(basePath), "/")
	if trimmed == "" {
		return ""
	}
	// Semicolons are legal in URL paths, but net/http drops them from cookie
	// paths. Escape them in both so the browser sends cookies to the app root.
	return strings.ReplaceAll((&url.URL{Path: "/" + trimmed}).EscapedPath(), ";", "%3B")
}

// cookiePath is the Path attribute for the app's session and CSRF cookies.
func cookiePath(basePath string) string {
	if basePath == "" {
		return "/"
	}
	return basePath
}

// sameOriginTarget builds the redirect target for the legacy-parameter strip
// as a path on this origin. It deliberately does not use URL.RequestURI():
// that returns a fully qualified URL when the parsed request target is
// opaque, which would turn this strip into an open redirect. A leading "//"
// is collapsed for the same reason — a browser reads it as scheme-relative.
func sameOriginTarget(u *url.URL, rawQuery string) string {
	target := u.EscapedPath()
	if !strings.HasPrefix(target, "/") {
		target = "/" + target
	}
	if strings.HasPrefix(target, "//") {
		target = "/" + strings.TrimLeft(target, "/")
	}
	if rawQuery != "" {
		target += "?" + escapeRedirectControls(rawQuery)
	}
	return target
}

// escapeRedirectControls preserves the raw query spelling while preventing a
// retained parameter from placing control bytes in the Location header.
func escapeRedirectControls(s string) string {
	const hex = "0123456789ABCDEF"
	first := -1
	for i := range len(s) {
		if s[i] < ' ' || s[i] == 0x7f {
			first = i
			break
		}
	}
	if first == -1 {
		return s
	}

	var escaped strings.Builder
	escaped.Grow(len(s) + 2)
	escaped.WriteString(s[:first])
	for i := first; i < len(s); i++ {
		if c := s[i]; c < ' ' || c == 0x7f {
			escaped.WriteByte('%')
			escaped.WriteByte(hex[c>>4])
			escaped.WriteByte(hex[c&0x0f])
		} else {
			escaped.WriteByte(c)
		}
	}
	return escaped.String()
}

func removeLegacyLaunchParameters(rawQuery string) (string, bool) {
	parts := strings.Split(rawQuery, "&")
	kept := make([]string, 0, len(parts))
	removed := false
	for _, part := range parts {
		rawKey, _, _ := strings.Cut(part, "=")
		key, err := url.QueryUnescape(rawKey)
		if err == nil && (key == "token" || key == "prefs") {
			removed = true
			continue
		}
		kept = append(kept, part)
	}
	if !removed {
		return rawQuery, false
	}
	return strings.Join(kept, "&"), true
}
