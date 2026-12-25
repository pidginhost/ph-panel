package appsdk

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const maxBootstrapFormBytes = 64 << 10

// SessionCookieName returns the standard cookie name an app uses
// to carry its session id. Mirrors the existing webmail convention
// so all apps share the same naming scheme; the panel SPA can
// also recognise these cookies if it ever needs to pre-clear
// stale sessions on launch.
func SessionCookieName(appName string) string {
	return "phpanel_" + appName + "_session"
}

// BootstrapClaims contains the JWT claims sent by the core backend.
type BootstrapClaims struct {
	jwt.RegisteredClaims
	UserID      string         `json:"user_id"`
	AccountID   string         `json:"account_id"`
	App         string         `json:"app"`
	Credentials map[string]any `json:"credentials"`
}

// ValidateBootstrapToken parses and validates a bootstrap JWT.
func ValidateBootstrapToken(secret, tokenStr string) (*BootstrapClaims, error) {
	claims := &BootstrapClaims{}
	token, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
		return []byte(secret), nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer("phpanel"),
		jwt.WithAudience("bootstrap"),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return nil, fmt.Errorf("parse token: %w", err)
	}
	if !token.Valid {
		return nil, fmt.Errorf("invalid token")
	}
	return claims, nil
}

func validateBootstrapApp(claims *BootstrapClaims, expectedApp string) error {
	if claims.App != expectedApp {
		return fmt.Errorf("token app %q does not match %q", claims.App, expectedApp)
	}
	return nil
}

// AdapterFactory creates an app-specific adapter from bootstrap credentials.
type AdapterFactory[T any] func(creds map[string]any) (T, error)

// HandleBootstrapForm is the sole session entry point for an app.
// The panel launches an app by submitting a hidden HTML form with
// `method=POST action=<app-url>` and a `token` field — the JWT
// rides in the request *body* rather than the query string, so
// it never lands in browser history, server access logs, or
// `Referer` headers.
//
// On success the handler:
//   - Creates the session via the app's adapter factory.
//   - Sets an httpOnly + SameSite=Lax cookie carrying the session
//     id for the app's host. The SPA calls /api/session/me to verify
//     the cookie, then uses cookie-scoped API routes.
//   - Redirects 303 (See Other) to the app root (basePath + "/") so the
//     browser address bar ends up at the clean SPA root with no token
//     anywhere visible.
//
// On token failure the handler returns a brief HTML error page
// (rather than JSON) because the user is in the middle of a
// browser-driven launch, not a fetch() call — JSON would render
// as a wall of text in the browser viewport. The HTML includes
// a link back to the panel.
func HandleBootstrapForm[T any](store *Store[T], jwtSecret, panelURL, appName, basePath string, factory AdapterFactory[T]) http.HandlerFunc {
	return handleBootstrapForm(store, jwtSecret, panelURL, appName, basePath, factory, newCSRFToken)
}

func handleBootstrapForm[T any](store *Store[T], jwtSecret, panelURL, appName, basePath string, factory AdapterFactory[T], generateCSRF func() (string, error)) http.HandlerFunc {
	cookieName := SessionCookieName(appName)
	basePath = normalizeBasePath(basePath)
	path := cookiePath(basePath)
	used := &launchTokenLedger{seen: map[string]time.Time{}}
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxBootstrapFormBytes)
		if err := r.ParseForm(); err != nil {
			renderLaunchError(w, http.StatusUnauthorized, panelURL, "could not parse launch form")
			return
		}
		token := r.PostFormValue("token")
		if token == "" {
			renderLaunchError(w, http.StatusUnauthorized, panelURL, "missing launch token")
			return
		}
		claims, err := ValidateBootstrapToken(jwtSecret, token)
		if err != nil {
			slog.Warn("bootstrap form: token validation failed", "error", err)
			renderLaunchError(w, http.StatusUnauthorized, panelURL, "launch token is invalid or expired")
			return
		}
		if err := validateBootstrapApp(claims, appName); err != nil {
			slog.Warn("bootstrap form: token app mismatch", "error", err)
			renderLaunchError(w, http.StatusUnauthorized, panelURL, "launch token is not valid for this app")
			return
		}
		if claims.Credentials == nil {
			renderLaunchError(w, http.StatusUnauthorized, panelURL, "launch token missing credentials")
			return
		}
		// Only the panel's own launch form may sign a browser in. A page
		// on another site could otherwise post a token minted for the
		// attacker's account and log the victim into it.
		if !sameOrigin(r.Header.Get("Origin"), effectivePanelURL(panelURL, claims.Credentials)) {
			slog.Warn("bootstrap form: launch from a foreign origin", "origin", r.Header.Get("Origin"))
			renderLaunchError(w, http.StatusForbidden, panelURL, "launch must come from the panel")
			return
		}
		if !used.firstUse(claims.ID, claims.ExpiresAt.Time, time.Now) {
			slog.Warn("bootstrap form: launch token expired, replayed or without an id", "user_id", claims.UserID)
			renderLaunchError(w, http.StatusUnauthorized, panelURL, "launch token is expired or already used")
			return
		}
		preferences := parsePanelPreferences(r.PostFormValue("prefs"))
		// Generate request-independent security material before the adapter so a
		// failing entropy source cannot leak an already-open service connection.
		csrfToken, err := generateCSRF()
		if err != nil {
			slog.Error("bootstrap form: csrf token generation failed", "error", err)
			renderLaunchError(w, http.StatusUnauthorized, panelURL, "could not initialise session")
			return
		}
		adapter, err := factory(claims.Credentials)
		if err != nil {
			slog.Warn("bootstrap form: adapter creation failed", "error", err)
			renderLaunchError(w, http.StatusUnauthorized, panelURL, "could not initialise session")
			return
		}
		// Persist the launching panel origin (credentials.origin_panel_url) so
		// the SPA's later /session/me returns it; otherwise "Back to Panel"
		// falls back to the static per-node config URL (e.g. the bare node IP).
		sessionID := store.createWithSessionMetadata(
			adapter,
			effectivePanelURL(panelURL, claims.Credentials),
			csrfToken,
			claims.AccountID,
			preferences,
		)
		sess := store.Get(sessionID)

		// Secure flag mirrors the request: TLS-direct ⇒ Secure; a
		// reverse proxy fronting plain HTTP locally ⇒ trust the
		// X-Forwarded-Proto header. SameSite=Lax is the strictest
		// value compatible with form-POST handoff (Strict would
		// strip the cookie on the redirect because it's a
		// cross-site navigation in spec terms).
		secure := requestIsSecure(r)
		// #nosec G124 -- Secure follows the verified request scheme so local HTTP development remains supported.
		http.SetCookie(w, &http.Cookie{
			Name:     cookieName,
			Value:    sessionID,
			Path:     path,
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   secure,
			Expires:  sess.absoluteExpiresAt(),
		})
		// The CSRF cookie is deliberately not HttpOnly: the SPA reads it and
		// echoes the value in the X-CSRF-Token header on mutating requests
		// (double-submit). It carries no authority on its own.
		// #nosec G124 -- Secure follows the verified request scheme so local HTTP development remains supported.
		http.SetCookie(w, &http.Cookie{
			Name:     CSRFCookieName(appName),
			Value:    csrfToken,
			Path:     path,
			HttpOnly: false,
			SameSite: http.SameSiteLaxMode,
			Secure:   secure,
			Expires:  sess.absoluteExpiresAt(),
		})

		slog.Info("bootstrap form: session created",
			"session_fp", redactID(sessionID),
			"user_id", claims.UserID,
			"account_id", claims.AccountID,
			"app", appName,
		)

		// 303 forces a GET on the redirect target — no resubmit
		// prompts, and the browser address bar lands on the app root
		// with no token in the query string.
		http.Redirect(w, r, basePath+"/", http.StatusSeeOther)
	}
}

// launchTokenLedger remembers launch token ids until the tokens expire,
// so a captured launch form cannot be posted a second time.
// This is per-process memory, like Store; apps run one process per host.
// A replicated app would need a shared ledger and a shared session store.
type launchTokenLedger struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// firstUse records id and reports whether it was unused. A token without
// an id cannot be tracked and is refused.
func (l *launchTokenLedger) firstUse(id string, expires time.Time, now func() time.Time) bool {
	if id == "" {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// A request can wait past expiry after JWT validation. Check the clock
	// under the lock before pruning so that a forgotten id cannot be reused.
	consumedAt := now()
	if !expires.After(consumedAt) {
		return false
	}
	// Tokens live 30 seconds, so the map holds only a few entries.
	for seen, until := range l.seen {
		if !until.After(consumedAt) {
			delete(l.seen, seen)
		}
	}
	if _, ok := l.seen[id]; ok {
		return false
	}
	l.seen[id] = expires
	return true
}

// sameOrigin reports whether the request Origin is panelURL's origin. A
// missing or "null" Origin never matches.
func sameOrigin(origin, panelURL string) bool {
	want := normalizeOrigin(panelURL)
	return want != "" && normalizeOrigin(origin) == want
}

// SessionMeResponse is the non-sensitive session metadata returned to a SPA
// that booted from a cookie. The bearer session ID remains confined to the
// HttpOnly cookie.
type SessionMeResponse struct {
	ExpiresAt   string         `json:"expires_at"`
	PanelURL    string         `json:"panel_url"`
	AccountID   string         `json:"account_id,omitempty"`
	Preferences map[string]any `json:"preferences,omitempty"`
}

// HandleSessionMe validates the session stored in the app's cookie and restores
// its readable CSRF cookie. SPAs call this on mount before using cookie-scoped
// routes; the bearer session ID never leaves the HttpOnly cookie.
func HandleSessionMe[T any](store *Store[T], panelURL, appName, basePath string) http.HandlerFunc {
	cookieName := SessionCookieName(appName)
	path := cookiePath(normalizeBasePath(basePath))
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		c, err := r.Cookie(cookieName)
		if err != nil || c.Value == "" {
			WriteError(w, http.StatusUnauthorized, "no_session")
			return
		}
		sess := store.Get(c.Value)
		if sess == nil || sess.csrfToken == "" {
			WriteError(w, http.StatusUnauthorized, "session_expired")
			return
		}
		if accountChanged(r, sess.accountID) {
			WriteError(w, http.StatusConflict, "account_changed")
			return
		}
		setCSRFCookie(w, CSRFCookieName(appName), sess.csrfToken, path, requestIsSecure(r), sess.absoluteExpiresAt())
		// Prefer the per-session launching panel host; fall back to the static
		// config only for sessions created before it was recorded.
		resolvedPanelURL := panelURL
		if sess.PanelURL != "" {
			resolvedPanelURL = sess.PanelURL
		}
		WriteJSON(w, http.StatusOK, SessionMeResponse{
			ExpiresAt:   sess.ExpiresAt().UTC().Format(time.RFC3339),
			PanelURL:    resolvedPanelURL,
			AccountID:   sess.accountID,
			Preferences: clonePreferences(sess.panelPreferences),
		})
	}
}

func parsePanelPreferences(raw string) map[string]any {
	if raw == "" {
		return nil
	}
	var submitted map[string]any
	if err := json.Unmarshal([]byte(raw), &submitted); err != nil {
		slog.Warn("bootstrap form: invalid panel preferences", "error", err)
		return nil
	}
	preferences := make(map[string]any, 2)
	for _, key := range []string{"theme", "language"} {
		if value, ok := submitted[key].(string); ok {
			preferences[key] = value
		}
	}
	return preferences
}

// HandleLogout revokes the session in the store and clears the session and CSRF
// cookies. A live cookie session and its bound CSRF token are required so a
// cross-site request that omits SameSite cookies cannot still expire them via
// the response.
func HandleLogout[T any](store *Store[T], appName, basePath string) http.HandlerFunc {
	sessionCookie := SessionCookieName(appName)
	csrfCookie := CSRFCookieName(appName)
	path := cookiePath(normalizeBasePath(basePath))
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(sessionCookie)
		if err != nil || c.Value == "" {
			WriteError(w, http.StatusUnauthorized, "session_expired")
			return
		}
		sess, release := store.Acquire(c.Value)
		if sess == nil {
			WriteError(w, http.StatusUnauthorized, "session_expired")
			return
		}
		defer release()
		if accountChanged(r, sess.accountID) {
			WriteError(w, http.StatusConflict, "account_changed")
			return
		}
		if code := validateCSRFRequest(r, csrfCookie, sess.csrfToken); code != "" {
			WriteError(w, http.StatusForbidden, code)
			return
		}
		store.Remove(c.Value)
		secure := requestIsSecure(r)
		clearCookie(w, sessionCookie, path, secure, true)
		clearCookie(w, csrfCookie, path, secure, false)
		WriteJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
	}
}

func requestIsSecure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func setCSRFCookie(w http.ResponseWriter, name, value, path string, secure bool, expires time.Time) {
	// #nosec G124 -- Secure follows the verified request scheme so local HTTP development remains supported.
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
		Expires:  expires,
	})
}

// newCSRFToken returns a 256-bit URL-safe random token for double-submit CSRF.
func newCSRFToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// clearCookie emits a Set-Cookie that expires the named cookie immediately. The
// Path, Secure and HttpOnly attributes must mirror the original so the browser
// overwrites it rather than keeping a second copy.
func clearCookie(w http.ResponseWriter, name, path string, secure, httpOnly bool) {
	// #nosec G124 -- Secure follows the verified request scheme so local HTTP development remains supported.
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     path,
		HttpOnly: httpOnly,
		SameSite: http.SameSiteLaxMode,
		Secure:   secure,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
}

// effectivePanelURL resolves the "Back to Panel" URL for a session: the
// panel's configured account origin carried in credentials.origin_panel_url,
// falling back to the static configured panelURL when the launch token omits
// it.
func effectivePanelURL(panelURL string, creds map[string]any) string {
	if override, ok := creds["origin_panel_url"].(string); ok && override != "" {
		return override
	}
	return panelURL
}

// renderLaunchError emits a small self-contained HTML page when
// the form-POST handoff fails. Browsers display this directly,
// so the user gets a readable message and a way back to the
// panel rather than a raw JSON blob.
func renderLaunchError(w http.ResponseWriter, status int, panelURL, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	body := `<!doctype html><html><head><meta charset="utf-8"><title>Launch failed</title>
<style>body{font:14px system-ui;margin:3em auto;max-width:32em;color:#333}h1{font-size:1.2em}a{color:#06f}</style>
</head><body><h1>Launch failed</h1><p>` + htmlEscape(message) + `</p>`
	if panelURL != "" {
		body += `<p><a href="` + htmlEscape(panelURL) + `">Back to panel</a></p>`
	}
	body += `</body></html>`
	_, _ = w.Write([]byte(body))
}

// htmlEscape is a tiny escape helper so we don't pull in
// html/template for one error page. Just enough to neutralise
// any user-controllable string in the launch error path.
func htmlEscape(s string) string {
	r := []rune(s)
	out := make([]rune, 0, len(r))
	for _, c := range r {
		switch c {
		case '<':
			out = append(out, []rune("&lt;")...)
		case '>':
			out = append(out, []rune("&gt;")...)
		case '&':
			out = append(out, []rune("&amp;")...)
		case '"':
			out = append(out, []rune("&quot;")...)
		case '\'':
			out = append(out, []rune("&#39;")...)
		default:
			out = append(out, c)
		}
	}
	return string(out)
}
