package appsdk

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func launchTokenWithCreds(t *testing.T, secret string, creds map[string]any) string {
	t.Helper()
	claims := BootstrapClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "phpanel",
			Subject:   "user-1",
			Audience:  jwt.ClaimStrings{"bootstrap"},
			ID:        rand.Text(),
		},
		UserID:      "user-1",
		AccountID:   "account-1",
		App:         "file-manager",
		Credentials: creds,
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return token
}

// formLaunch drives the real panel launch path (form POST to "/") from the
// launching panel's origin and returns the session cookies it set.
func formLaunch(t *testing.T, store *Store[stubAdapter], secret, staticCfg, origin, token string) []*http.Cookie {
	t.Helper()
	factory := func(map[string]any) (stubAdapter, error) { return stubAdapter{}, nil }
	form := url.Values{"token": {token}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	HandleBootstrapForm(store, secret, staticCfg, "file-manager", "", factory)(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("form launch: got %d, want 303", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("form launch set no session cookie")
	}
	return cookies
}

func sessionMePanelURL(t *testing.T, store *Store[stubAdapter], staticCfg string, cookies []*http.Cookie) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/session/me", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	HandleSessionMe(store, staticCfg, "file-manager", "")(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("session/me: got %d, want 200", rec.Code)
	}
	var resp SessionMeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode session/me: %v", err)
	}
	return resp.PanelURL
}

// TestSessionMe_ReturnsLaunchingPanelURL is the regression guard for the
// "Back to Panel goes to the node IP" bug: /session/me (called by every app
// SPA on mount) must report the panel host that LAUNCHED the session —
// credentials.origin_panel_url — not the static per-node config URL.
func TestSessionMe_ReturnsLaunchingPanelURL(t *testing.T) {
	const (
		secret    = "test-secret"
		staticCfg = "http://10.0.0.5:7979"      // static per-node config (the "IP host")
		origin    = "https://panel.[redacted].ro" // host that actually launched us
	)
	store := NewStore[stubAdapter]()
	token := launchTokenWithCreds(t, secret, map[string]any{"origin_panel_url": origin})
	cookies := formLaunch(t, store, secret, staticCfg, origin, token)

	if got := sessionMePanelURL(t, store, staticCfg, cookies); got != origin {
		t.Fatalf("session/me panel_url = %q, want launching host %q (not static %q)", got, origin, staticCfg)
	}
}

// TestSessionMe_FallsBackToConfig verifies a launch token WITHOUT
// origin_panel_url still yields the static config URL (back-compat).
func TestSessionMe_FallsBackToConfig(t *testing.T) {
	const (
		secret    = "test-secret"
		staticCfg = "https://panel.[redacted].ro"
	)
	store := NewStore[stubAdapter]()
	token := launchTokenWithCreds(t, secret, map[string]any{"host": "example.test"})
	cookies := formLaunch(t, store, secret, staticCfg, staticCfg, token)

	if got := sessionMePanelURL(t, store, staticCfg, cookies); got != staticCfg {
		t.Fatalf("session/me fallback panel_url = %q, want static %q", got, staticCfg)
	}
}
