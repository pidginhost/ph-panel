package appsdk

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
)

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

func TestCookieSessionMiddlewareRejectsMissingCookie(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	h := CookieSessionMiddleware(store, "db-manager")(okHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/databases", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie -> %d, want 401", rec.Code)
	}
}

func TestCookieSessionMiddlewareAcceptsValidCookie(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	id := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "bound-token")
	var injected string
	h := CookieSessionMiddleware(store, "db-manager")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		injected = SessionIDFromCtx(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/databases", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName("db-manager"), Value: id})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid cookie -> %d, want 200", rec.Code)
	}
	if injected != id {
		t.Fatalf("session id in ctx = %q, want %q", injected, id)
	}
}

func TestCookieSessionMiddlewareRejectsSessionWithoutCSRFBinding(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	id := store.Create(stubAdapter{})
	h := CookieSessionMiddleware(store, "db-manager")(okHandler())
	req := httptest.NewRequest(http.MethodGet, "/api/databases", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName("db-manager"), Value: id})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unbound cookie session -> %d, want 401", rec.Code)
	}
}

func TestCookieSessionMiddlewareRejectsUnknownSession(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	h := CookieSessionMiddleware(store, "db-manager")(okHandler())
	req := httptest.NewRequest(http.MethodGet, "/api/databases", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName("db-manager"), Value: "00000000-0000-0000-0000-000000000000"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unknown session -> %d, want 401", rec.Code)
	}
}

func TestCSRFMiddlewareAllowsSafeMethods(t *testing.T) {
	h := CSRFMiddleware("db-manager")(okHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/databases", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET -> %d, want 200", rec.Code)
	}
}

func TestCSRFMiddlewareBlocksMutatingWithoutToken(t *testing.T) {
	h := CSRFMiddleware("db-manager")(okHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/databases", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST w/o token -> %d, want 403", rec.Code)
	}
}

// TestCSRFMiddlewareRejectsEmptyPair guards against a no-token request slipping
// through on ConstantTimeCompare("", "") == 1.
func TestCSRFMiddlewareRejectsEmptyPair(t *testing.T) {
	h := CSRFMiddleware("db-manager")(okHandler())
	req := httptest.NewRequest(http.MethodPost, "/api/databases", nil)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName("db-manager"), Value: ""})
	req.Header.Set(HeaderCSRF, "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("empty token pair -> %d, want 403", rec.Code)
	}
}

func TestCSRFMiddlewareAllowsMatchingToken(t *testing.T) {
	h := CSRFMiddleware("db-manager")(okHandler())
	req := httptest.NewRequest(http.MethodPost, "/api/databases", nil)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName("db-manager"), Value: "tok-123"})
	req.Header.Set(HeaderCSRF, "tok-123")
	req = req.WithContext(withCSRFToken(req.Context(), "tok-123"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("matching token -> %d, want 200", rec.Code)
	}
}

func TestCSRFMiddlewareRejectsTokenNotBoundToSession(t *testing.T) {
	h := CSRFMiddleware("db-manager")(okHandler())
	req := httptest.NewRequest(http.MethodPost, "/api/databases", nil)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName("db-manager"), Value: "attacker-token"})
	req.Header.Set(HeaderCSRF, "attacker-token")
	req = req.WithContext(withCSRFToken(req.Context(), "bound-token"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("unbound matching pair -> %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "csrf_mismatch") {
		t.Fatalf("unbound matching pair body = %q, want csrf_mismatch", rec.Body.String())
	}
}

func TestCSRFMiddlewareRejectsMismatch(t *testing.T) {
	h := CSRFMiddleware("db-manager")(okHandler())
	req := httptest.NewRequest(http.MethodPost, "/api/databases", nil)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName("db-manager"), Value: "tok-123"})
	req.Header.Set(HeaderCSRF, "tok-different")
	req = req.WithContext(withCSRFToken(req.Context(), "tok-123"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("mismatch -> %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "csrf_mismatch") {
		t.Fatalf("mismatch body = %q, want csrf_mismatch", rec.Body.String())
	}
}

func TestRouterServesCookieScopedRoutesWithBoundCSRF(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	id := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "bound-token")
	router := NewRouter(AppConfig{Name: "db-manager"}, store, func(map[string]any) (stubAdapter, error) {
		return stubAdapter{}, nil
	}, func(r chi.Router) {
		r.Post("/mutate", func(w http.ResponseWriter, r *http.Request) {
			if SessionIDFromCtx(r.Context()) != id {
				t.Fatal("cookie-scoped route did not receive its session context")
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})
	req := httptest.NewRequest(http.MethodPost, "/api/mutate", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName("db-manager"), Value: id})
	req.AddCookie(&http.Cookie{Name: CSRFCookieName("db-manager"), Value: "bound-token"})
	req.Header.Set(HeaderCSRF, "bound-token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("cookie-scoped mutation -> %d, want 204; body=%q", rec.Code, rec.Body.String())
	}
}

// TestBootstrapFormSetsSessionAndCSRFCookies confirms the form-POST launch sets
// an HttpOnly session cookie and a JS-readable CSRF cookie carrying a token.
func TestBootstrapFormSetsSessionAndCSRFCookies(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	token := signBootstrapTokenForApp(t, "secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"}, "db-manager")
	h := HandleBootstrapForm(store, "secret", "http://panel.test", "db-manager", "", func(map[string]any) (stubAdapter, error) {
		return stubAdapter{}, nil
	})
	form := url.Values{"token": {token}}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://panel.test")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("bootstrap form -> %d, want 303", rec.Code)
	}
	var haveSession, haveCSRF, csrfHTTPOnly bool
	var sessionID, csrfToken string
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case SessionCookieName("db-manager"):
			haveSession = true
			sessionID = c.Value
			if !c.HttpOnly {
				t.Error("session cookie must be HttpOnly")
			}
			if c.Expires.Before(time.Now().Add(DefaultMaxLifetime - time.Minute)) {
				t.Errorf("session cookie expires at %s, want absolute session lifetime", c.Expires)
			}
		case CSRFCookieName("db-manager"):
			haveCSRF = true
			csrfToken = c.Value
			csrfHTTPOnly = c.HttpOnly
			if c.Value == "" {
				t.Error("csrf cookie must carry a token")
			}
		}
	}
	if !haveSession || !haveCSRF {
		t.Fatalf("cookies set: session=%v csrf=%v", haveSession, haveCSRF)
	}
	if csrfHTTPOnly {
		t.Error("csrf cookie must be readable by JS (not HttpOnly) for the double-submit echo")
	}
	sess := store.Get(sessionID)
	if sess == nil || sess.csrfToken != csrfToken {
		t.Fatal("csrf cookie is not bound to the created server session")
	}
}

func TestBootstrapFormReturnsPanelPreferencesFromSessionMe(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	token := signBootstrapTokenForApp(t, "secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"}, "file-manager")
	h := HandleBootstrapForm(store, "secret", "http://panel.test", "file-manager", "", func(map[string]any) (stubAdapter, error) {
		return stubAdapter{}, nil
	})
	form := url.Values{
		"token": {token},
		"prefs": {`{"theme":"dark","language":"ro","display_name":"Română"}`},
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://panel.test")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("bootstrap form -> %d, want 303", rec.Code)
	}

	var sessionCookie *http.Cookie
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == SessionCookieName("file-manager") {
			sessionCookie = cookie
			break
		}
	}
	if sessionCookie == nil {
		t.Fatal("bootstrap form did not set the session cookie")
	}

	meReq := httptest.NewRequest(http.MethodGet, "/api/session/me", nil)
	meReq.AddCookie(sessionCookie)
	meRec := httptest.NewRecorder()
	HandleSessionMe(store, "http://panel.test", "file-manager", "").ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Fatalf("session me -> %d, want 200", meRec.Code)
	}
	var response struct {
		Preferences map[string]any `json:"preferences"`
	}
	if err := json.NewDecoder(meRec.Body).Decode(&response); err != nil {
		t.Fatalf("decode session me: %v", err)
	}
	if got := response.Preferences["theme"]; got != "dark" {
		t.Fatalf("theme preference = %#v, want dark", got)
	}
	if got := response.Preferences["language"]; got != "ro" {
		t.Fatalf("language preference = %#v, want ro", got)
	}
	if _, ok := response.Preferences["display_name"]; ok {
		t.Fatal("session me exposed a panel preference outside the app contract")
	}
}

func TestBootstrapFormRejectsOversizedBody(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	called := false
	h := HandleBootstrapForm(store, "secret", "http://panel.test", "file-manager", "", func(map[string]any) (stubAdapter, error) {
		called = true
		return stubAdapter{}, nil
	})
	req := httptest.NewRequest(
		http.MethodPost,
		"/",
		strings.NewReader("token="+strings.Repeat("x", maxBootstrapFormBytes)),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("oversized bootstrap form -> %d, want 401", rec.Code)
	}
	if called {
		t.Fatal("adapter factory called for oversized bootstrap form")
	}
}

func TestBootstrapFormTokenFailureDoesNotCreateAdapter(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	token := signBootstrapTokenForApp(t, "secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"}, "db-manager")
	called := false
	h := handleBootstrapForm(store, "secret", "http://panel.test", "db-manager", "", func(map[string]any) (stubAdapter, error) {
		called = true
		return stubAdapter{}, nil
	}, func() (string, error) {
		return "", errors.New("entropy unavailable")
	})
	form := url.Values{"token": {token}}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://panel.test")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if called {
		t.Fatal("adapter factory called before CSRF token generation succeeded")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("token generation failure -> %d, want 401", rec.Code)
	}
}

func TestBootstrapFormRejectsTokenForDifferentApp(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	token := signBootstrapTokenForApp(t, "secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"}, "file-manager")
	called := false
	h := HandleBootstrapForm(store, "secret", "http://panel.test", "db-manager", "", func(map[string]any) (stubAdapter, error) {
		called = true
		return stubAdapter{}, nil
	})
	form := url.Values{"token": {token}}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("cross-app bootstrap -> %d, want 401", rec.Code)
	}
	if called {
		t.Fatal("adapter factory called for a token issued to another app")
	}
}

func TestSessionMeRestoresBoundCSRFCookie(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	id := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "http://panel.test", "bound-token")
	h := HandleSessionMe(store, "http://fallback.test", "db-manager", "")
	req := httptest.NewRequest(http.MethodGet, "/api/session/me", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName("db-manager"), Value: id})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("session me -> %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), id) {
		t.Fatal("session me exposed the bearer session id")
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("session me Cache-Control = %q, want no-store", got)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == CSRFCookieName("db-manager") {
			if c.Value != "bound-token" {
				t.Fatalf("csrf cookie = %q, want bound token", c.Value)
			}
			return
		}
	}
	t.Fatal("session me did not restore csrf cookie")
}

func TestHandleLogoutRejectsMissingCSRF(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	id := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "bound-token")
	h := HandleLogout(store, "db-manager", "")
	req := httptest.NewRequest(http.MethodPost, "/api/session/logout", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName("db-manager"), Value: id})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("logout without csrf -> %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "csrf_required") {
		t.Fatalf("logout without csrf body = %q, want csrf_required", rec.Body.String())
	}
	if store.Get(id) == nil {
		t.Fatal("logout without csrf removed session")
	}
}

func TestHandleLogoutWithoutSessionDoesNotClearCookies(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	h := HandleLogout(store, "db-manager", "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/session/logout", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("logout without session -> %d, want 401", rec.Code)
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("logout without session set cookies: %v", cookies)
	}
}

func TestHandleLogoutClearsCookiesAndSession(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	id := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "bound-token")
	h := HandleLogout(store, "db-manager", "")
	req := httptest.NewRequest(http.MethodPost, "/api/session/logout", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName("db-manager"), Value: id})
	req.AddCookie(&http.Cookie{Name: CSRFCookieName("db-manager"), Value: "bound-token"})
	req.Header.Set(HeaderCSRF, "bound-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("logout -> %d, want 200", rec.Code)
	}
	if store.Get(id) != nil {
		t.Fatal("session not removed on logout")
	}
	var clearedSession, clearedCSRF bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName("db-manager") && c.MaxAge < 0 {
			clearedSession = true
		}
		if c.Name == CSRFCookieName("db-manager") && c.MaxAge < 0 {
			clearedCSRF = true
		}
	}
	if !clearedSession || !clearedCSRF {
		t.Fatalf("cookies cleared: session=%v csrf=%v", clearedSession, clearedCSRF)
	}
}

// launchRequest is a panel launch form post carrying token, from origin.
func launchRequest(token, origin string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(url.Values{"token": {token}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return req
}

// A page on another site must not be able to post a launch token, even a
// valid one minted for the attacker's own account (login CSRF).
func TestBootstrapFormRejectsForeignOrigin(t *testing.T) {
	for _, origin := range []string{"https://evil.example", "null", ""} {
		store := NewStore[stubAdapter]()
		called := false
		h := HandleBootstrapForm(store, "secret", "http://panel.test", "db-manager", "", func(map[string]any) (stubAdapter, error) {
			called = true
			return stubAdapter{}, nil
		})
		token := signBootstrapTokenForApp(t, "secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"}, "db-manager")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, launchRequest(token, origin))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("launch from Origin %q -> %d, want 403", origin, rec.Code)
		}
		if called || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("launch from Origin %q created a session", origin)
		}
		store.Close()
	}
}

// A launch token is good for one session. A captured form post replayed
// inside the token's 30 seconds is refused.
func TestBootstrapFormRejectsReplayedToken(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	h := HandleBootstrapForm(store, "secret", "http://panel.test", "db-manager", "", func(map[string]any) (stubAdapter, error) {
		return stubAdapter{}, nil
	})
	token := signBootstrapTokenForApp(t, "secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"}, "db-manager")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, launchRequest(token, "http://panel.test"))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("first launch -> %d, want 303", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, launchRequest(token, "http://panel.test"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed launch -> %d, want 401", rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("replayed launch set cookies")
	}
}

// Without an id a token cannot be held to one use, so it is refused.
func TestBootstrapFormRejectsTokenWithoutID(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	h := HandleBootstrapForm(store, "secret", "http://panel.test", "db-manager", "", func(map[string]any) (stubAdapter, error) {
		return stubAdapter{}, nil
	})
	claims := BootstrapClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(30 * time.Second)),
			Issuer:    "phpanel",
			Audience:  jwt.ClaimStrings{"bootstrap"},
		},
		App:         "db-manager",
		Credentials: map[string]any{"host": "example.test"},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, launchRequest(token, "http://panel.test"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("launch without a token id -> %d, want 401", rec.Code)
	}
}
