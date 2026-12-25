package appsdk

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// HeaderCSRF is the request header the SPA echoes the CSRF cookie value in on
// every state-changing request.
const HeaderCSRF = "X-CSRF-Token"

// HeaderAccount carries the account a page was opened for, as /api/session/me
// reported it.
const HeaderAccount = "X-Account-ID"

// CSRFCookieName returns the double-submit CSRF cookie name for an app. Unlike
// the session cookie this one is not HttpOnly: the SPA reads it and mirrors it
// in HeaderCSRF so the server can confirm the request came from the SPA and not
// a cross-site form.
func CSRFCookieName(appName string) string {
	return "phpanel_" + appName + "_csrf"
}

type contextKey int

const (
	adapterKey contextKey = iota
	sessionIDKey
	csrfTokenKey
	appPrefsKey
)

func withCSRFToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, csrfTokenKey, token)
}

// CookieSessionMiddleware authenticates a request from the app's session cookie
// rather than a URL path segment, so the session id never appears in URLs,
// access logs, browser history, or Referer headers. It acquires the session for
// the duration of the request so a concurrent expiry cannot close the adapter
// mid-handler.
func CookieSessionMiddleware[T any](store *Store[T], appName string) func(http.Handler) http.Handler {
	cookieName := SessionCookieName(appName)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A cache hit would bypass the account check after a new launch.
			w.Header().Set("Cache-Control", "no-store")
			c, err := r.Cookie(cookieName)
			if err != nil || c.Value == "" {
				WriteError(w, http.StatusUnauthorized, "session_expired")
				return
			}
			sess, release := store.Acquire(c.Value)
			if sess == nil || sess.csrfToken == "" {
				if release != nil {
					release()
				}
				WriteError(w, http.StatusUnauthorized, "session_expired")
				return
			}
			defer release()
			if accountChanged(r, sess.accountID) {
				WriteError(w, http.StatusConflict, "account_changed")
				return
			}
			ctx := context.WithValue(r.Context(), adapterKey, sess.Adapter)
			ctx = context.WithValue(ctx, sessionIDKey, c.Value)
			ctx = withCSRFToken(ctx, sess.csrfToken)
			ctx = withAppPreferences(ctx, sess.appPrefs)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// accountChanged reports whether the page was opened for another account than
// the session its cookie now names. All tabs of an app share one cookie, so
// opening the app for a second account replaces the session of the first. The
// header is optional: pages loaded before an upgrade do not send it.
func accountChanged(r *http.Request, sessionAccount string) bool {
	account := r.Header.Get(HeaderAccount)
	return account != "" && account != sessionAccount
}

// CSRFMiddleware enforces the double-submit CSRF token on state-changing
// methods. Safe methods (GET, HEAD, OPTIONS) pass through. Both the cookie and
// the header must be present and non-empty, match each other, and match the
// token bound to the server-side session.
func CSRFMiddleware(appName string) func(http.Handler) http.Handler {
	cookieName := CSRFCookieName(appName)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			if code := validateCSRFRequest(r, cookieName, csrfTokenFromCtx(r.Context())); code != "" {
				WriteError(w, http.StatusForbidden, code)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func csrfTokenFromCtx(ctx context.Context) string {
	token, _ := ctx.Value(csrfTokenKey).(string)
	return token
}

func validateCSRFRequest(r *http.Request, cookieName, expected string) string {
	cookie, err := r.Cookie(cookieName)
	if err != nil || cookie.Value == "" {
		return "csrf_required"
	}
	header := r.Header.Get(HeaderCSRF)
	if header == "" || expected == "" {
		return "csrf_required"
	}
	if subtle.ConstantTimeCompare([]byte(header), []byte(cookie.Value)) != 1 ||
		subtle.ConstantTimeCompare([]byte(header), []byte(expected)) != 1 {
		return "csrf_mismatch"
	}
	return ""
}

// AdapterFromCtx retrieves the adapter stored in the request context.
func AdapterFromCtx[T any](ctx context.Context) T {
	v, _ := ctx.Value(adapterKey).(T)
	return v
}

// SessionIDFromCtx retrieves the session ID from the request context.
func SessionIDFromCtx(ctx context.Context) string {
	s, _ := ctx.Value(sessionIDKey).(string)
	return s
}

// CORSMiddleware restricts cross-origin access to an explicit allowlist. With an
// empty allowlist (the default) no CORS headers are emitted, so browsers enforce
// same-origin: this is how the apps are served in production (behind the panel's
// nginx at a shared origin) and in development (the Vite dev server proxies /api
// to the backend, so requests are same-origin). Reflecting an arbitrary Origin
// with Access-Control-Allow-Credentials, as the previous middleware did, let any
// website issue credentialed requests against a logged-in user's session.
func CORSMiddleware(allowedOrigins []string) func(http.Handler) http.Handler {
	set := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		if norm := normalizeOrigin(o); norm != "" {
			set[norm] = struct{}{}
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(set) != 0 {
				// Every response varies by Origin, including responses to missing or
				// rejected origins. Without this, a shared cache can reuse a response
				// without CORS headers for a later allowlisted request.
				w.Header().Add("Vary", "Origin")
			}
			origin := r.Header.Get("Origin")
			if origin != "" {
				norm := normalizeOrigin(origin)
				if _, ok := set[norm]; norm != "" && ok {
					h := w.Header()
					h.Set("Access-Control-Allow-Origin", origin)
					h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
					h.Set("Access-Control-Allow-Headers", "Content-Type, X-CSRF-Token, X-Account-ID")
					h.Set("Access-Control-Allow-Credentials", "true")
				}
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// normalizeOrigin validates and canonicalizes an HTTP(S) origin. Invalid
// entries fail closed instead of making opaque origins such as "null" or URL
// values with credentials eligible for credentialed CORS responses.
func normalizeOrigin(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Opaque != "" || parsed.User != nil || parsed.Hostname() == "" {
		return ""
	}
	if parsed.Path != "" && parsed.Path != "/" {
		return ""
	}
	if parsed.ForceQuery || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ""
	}

	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}

	host := strings.ToLower(parsed.Hostname())
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.String()
	}
	port := parsed.Port()
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return ""
		}
		port = strconv.FormatUint(n, 10)
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host
}
