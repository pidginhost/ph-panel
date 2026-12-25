package http

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

// Cookie names for the webmail SPA. CookieSession is the opaque session
// id (HttpOnly, Secure, SameSite=Lax in production). CookieCSRF is the
// double-submit token that the SPA mirrors in the X-CSRF-Token header
// on every state-changing request.
const (
	CookieSession = "phpanel_webmail_session"
	CookieCSRF    = "phpanel_webmail_csrf"
)

// HeaderCSRF is the header the SPA echoes the CookieCSRF value back in.
const HeaderCSRF = "X-CSRF-Token"

// ctxKey is the package-private context key type so other packages can
// only access values via the typed accessors below.
type ctxKey string

const (
	ctxSession     ctxKey = "webmail.session"
	ctxClient      ctxKey = "webmail.clientIP"
	ctxTrustedPeer ctxKey = "webmail.trustedPeer"
)

// SessionMiddleware authenticates the request by reading CookieSession,
// loading the session row via the domain service, and stuffing the
// loaded Session into the request context for downstream handlers.
//
// Failure modes:
//   - missing session cookie
//   - cookie value is not a parseable UUID
//   - session.ErrNotFound returns 401 (covers expired sessions: the
//     service treats expires_at <= now as not-found)
//   - other service.Get errors return 500 because the session store is
//     unavailable or failed unexpectedly
func SessionMiddleware(svc *session.Service) func(http.Handler) http.Handler {
	if svc == nil {
		panic("webmail/http: SessionMiddleware requires a non-nil session.Service")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(CookieSession)
			if err != nil || c.Value == "" {
				writeProblem(w, http.StatusUnauthorized, "urn:phpanel:webmail:problem:unauthenticated", "unauthorized", "missing session cookie")
				return
			}
			id, err := uuid.Parse(c.Value)
			if err != nil {
				writeProblem(w, http.StatusUnauthorized, "urn:phpanel:webmail:problem:unauthenticated", "unauthorized", "malformed session cookie")
				return
			}
			sess, err := svc.Get(r.Context(), id)
			if err != nil {
				if errors.Is(err, session.ErrNotFound) {
					writeProblem(w, http.StatusUnauthorized, "urn:phpanel:webmail:problem:unauthenticated", "unauthorized", "session not found or expired")
					return
				}
				writeProblem(w, http.StatusInternalServerError, "urn:phpanel:webmail:problem:session-store", "session store error", "session store unavailable")
				return
			}
			ctx := context.WithValue(r.Context(), ctxSession, sess)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// SessionFromContext returns the authenticated session.Session a prior
// SessionMiddleware stamped into the context, plus an ok flag that is
// false when no session is present (e.g. on an unauthenticated route
// like Session/login).
func SessionFromContext(ctx context.Context) (session.Session, bool) {
	s, ok := ctx.Value(ctxSession).(session.Session)
	return s, ok
}

// ClientIPFromContext returns the originating client IP recorded by
// RealIP.Middleware. Handlers should prefer this over re-parsing
// req.RemoteAddr so trusted-proxy unwinding stays consistent.
func ClientIPFromContext(ctx context.Context) (net.IP, bool) {
	ip, ok := ctx.Value(ctxClient).(net.IP)
	return ip, ok
}

// CSRFMiddleware enforces the double-submit CSRF token on every method
// that mutates state. Safe methods (GET, HEAD, OPTIONS) are passed
// through unchanged because they are required by definition to be
// side-effect-free.
//
// Both the cookie value and the X-CSRF-Token header must be non-empty
// before the constant-time compare runs. Without that pre-check, a
// request that omits both would land on ConstantTimeCompare("", "")
// which returns 1 -- i.e. a successful match against an empty token.
// That would let an attacker bypass CSRF entirely by sending no token
// at all.
func CSRFMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			cookie, err := r.Cookie(CookieCSRF)
			if err != nil || cookie.Value == "" {
				writeProblem(w, http.StatusForbidden, "urn:phpanel:webmail:problem:csrf", "csrf", "missing csrf cookie")
				return
			}
			header := r.Header.Get(HeaderCSRF)
			if header == "" {
				writeProblem(w, http.StatusForbidden, "urn:phpanel:webmail:problem:csrf", "csrf", "missing csrf header")
				return
			}
			if subtle.ConstantTimeCompare([]byte(header), []byte(cookie.Value)) != 1 {
				writeProblem(w, http.StatusForbidden, "urn:phpanel:webmail:problem:csrf", "csrf", "csrf token mismatch")
				return
			}
			// A delayed Session/me can refresh the readable cookie after
			// another tab changes the HttpOnly session. Only a fresh
			// Session/me can reconcile that pair.
			if sess, ok := SessionFromContext(r.Context()); ok && subtle.ConstantTimeCompare([]byte(header), []byte(sess.CSRFToken)) != 1 {
				if r.URL.Path != "/api/rpc" || !isCSRFPrimingRequest(r) {
					writeProblem(w, http.StatusForbidden, "urn:phpanel:webmail:problem:csrf", "csrf", "csrf session mismatch")
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// OriginCheck verifies the request's Origin header against an allowlist
// of permitted origins (typically the webmail SPA origin plus the
// embedding panel origin).
//
// Origins are compared lowercased and with trailing slashes stripped so
// configuration mistakes like "https://panel.example.com/" still match
// the browser-sent "https://panel.example.com". Safe HTTP methods skip
// the check entirely because they cannot mutate state. A request with
// no Origin header is allowed through: server-to-server callers and
// some user-agents legitimately omit it on simple requests, and
// CookieSession + CSRFMiddleware already block cross-site forgeries
// on state-changing routes.
//
// On rejection the response is 403 with an RFC 7807 problem+json body.
func OriginCheck(allowed []string) func(http.Handler) http.Handler {
	set := make(map[string]struct{}, len(allowed))
	for _, a := range allowed {
		norm := strings.ToLower(strings.TrimRight(strings.TrimSpace(a), "/"))
		if norm == "" {
			continue
		}
		set[norm] = struct{}{}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			origin := strings.ToLower(strings.TrimRight(r.Header.Get("Origin"), "/"))
			if origin == "" {
				next.ServeHTTP(w, r)
				return
			}
			if _, ok := set[origin]; !ok {
				writeProblem(w, http.StatusForbidden, "urn:phpanel:webmail:problem:origin", "origin not allowed", "request Origin is not in the allowlist")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// SecurityHeaders applies the response-wide hardening headers listed
// in the Phase 1 design doc. panelOrigin is interpolated into the CSP
// frame-ancestors directive so the panel can embed the webmail SPA in
// an iframe; when empty, frame-ancestors falls back to 'self' alone so
// no second source is offered. X-Frame-Options: SAMEORIGIN ships
// alongside CSP frame-ancestors as defence-in-depth for browsers that
// honour the older header more strictly than the CSP one.
func SecurityHeaders(panelOrigin string) func(http.Handler) http.Handler {
	frameAncestors := "frame-ancestors 'self'"
	if origin, ok := cspSourceOrigin(panelOrigin); ok {
		frameAncestors = "frame-ancestors 'self' " + origin
	}
	csp := strings.Join([]string{
		"default-src 'self'",
		"script-src 'self'",
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob:",
		"connect-src 'self'",
		// data: is required because the FullCalendar bundle ships its
		// prev/next chevrons as a base64 data: icon font; without it the
		// calendar navigation renders as empty tofu boxes. No remote
		// font origins are allowed.
		"font-src 'self' data:",
		frameAncestors,
		"form-action 'self'",
		"base-uri 'none'",
		"object-src 'none'",
	}, "; ")
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", csp)
			h.Set("Strict-Transport-Security", "max-age=63072000; includeSubDomains; preload")
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "SAMEORIGIN")
			h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			next.ServeHTTP(w, r)
		})
	}
}

func cspSourceOrigin(raw string) (string, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", false
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	if strings.ContainsAny(u.Host, " \t\r\n;,'\"") {
		return "", false
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	return u.Scheme + "://" + u.Host, true
}

// writeProblem serialises an RFC 7807 problem+json document. We do not
// reuse the Problem struct from rpc.go because that one omits Status
// from the JSON when zero and we want it to always appear on these
// transport-level errors so the SPA can branch on it without sniffing
// the HTTP status separately.
func writeProblem(w http.ResponseWriter, status int, ptype, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	body := struct {
		Type   string `json:"type"`
		Title  string `json:"title"`
		Status int    `json:"status"`
		Detail string `json:"detail,omitempty"`
	}{
		Type:   ptype,
		Title:  title,
		Status: status,
		Detail: detail,
	}
	if err := json.NewEncoder(w).Encode(body); err != nil {
		return
	}
}
