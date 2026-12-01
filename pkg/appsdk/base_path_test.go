package appsdk

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
)

// mountLikeCombinedDeploy mounts an app router under prefix the way
// deploy/combined does: chi Mount plus http.StripPrefix, so the app sees
// paths without the prefix.
func mountLikeCombinedDeploy(t *testing.T, prefix, basePath string) http.Handler {
	t.Helper()
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("spa-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	store := NewStore[stubAdapter]()
	t.Cleanup(store.Close)
	app := NewRouter(AppConfig{
		Name:      "file-manager",
		Version:   "test",
		StaticDir: staticDir,
		JWTSecret: "secret",
		PanelURL:  "http://panel.test",
		BasePath:  basePath,
	}, store, func(map[string]any) (stubAdapter, error) { return stubAdapter{}, nil }, func(chi.Router) {})

	mux := chi.NewRouter()
	if prefix == "" {
		mux.Mount("/", app)
	} else {
		mux.Mount(prefix, http.StripPrefix(prefix, app))
	}
	return mux
}

func cookieNamed(t *testing.T, rec *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("response set no %s cookie; Set-Cookie=%v", name, rec.Header().Values("Set-Cookie"))
	return nil
}

// An app mounted under a prefix must send the browser back to its own root
// after launch and scope its cookies to that prefix. A redirect to "/" lands
// on the account panel, and cookies at "/" are sent to every other app on
// the origin.
func TestRouterScopesLaunchRedirectAndCookiesToBasePath(t *testing.T) {
	for _, tc := range []struct {
		name, prefix, basePath, wantRoot, wantCookiePath string
	}{
		{"root mount", "", "", "/", "/"},
		{"prefix mount", "/file-manager", "/file-manager", "/file-manager/", "/file-manager"},
		{"prefix with trailing slash", "/file-manager", "/file-manager/", "/file-manager/", "/file-manager"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := mountLikeCombinedDeploy(t, tc.prefix, tc.basePath)
			sessionName, csrfName := SessionCookieName("file-manager"), CSRFCookieName("file-manager")

			token := signBootstrapTokenForApp(t, "secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"}, "file-manager")
			launch := httptest.NewRequest(http.MethodPost, tc.wantRoot, strings.NewReader(url.Values{"token": {token}}.Encode()))
			launch.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			launch.Header.Set("Origin", "http://panel.test")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, launch)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("launch -> %d, want 303: %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Location"); got != tc.wantRoot {
				t.Fatalf("launch Location = %q, want %q", got, tc.wantRoot)
			}
			session := cookieNamed(t, rec, sessionName)
			csrf := cookieNamed(t, rec, csrfName)
			for _, c := range []*http.Cookie{session, csrf} {
				if c.Path != tc.wantCookiePath {
					t.Fatalf("launch cookie %s Path = %q, want %q", c.Name, c.Path, tc.wantCookiePath)
				}
			}

			me := httptest.NewRequest(http.MethodGet, tc.wantRoot+"api/session/me", nil)
			me.AddCookie(&http.Cookie{Name: sessionName, Value: session.Value})
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, me)
			if rec.Code != http.StatusOK {
				t.Fatalf("session me -> %d, want 200: %s", rec.Code, rec.Body.String())
			}
			if got := cookieNamed(t, rec, csrfName).Path; got != tc.wantCookiePath {
				t.Fatalf("session me csrf cookie Path = %q, want %q", got, tc.wantCookiePath)
			}

			logout := httptest.NewRequest(http.MethodPost, tc.wantRoot+"api/session/logout", nil)
			logout.AddCookie(&http.Cookie{Name: sessionName, Value: session.Value})
			logout.AddCookie(&http.Cookie{Name: csrfName, Value: csrf.Value})
			logout.Header.Set(HeaderCSRF, csrf.Value)
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, logout)
			if rec.Code != http.StatusOK {
				t.Fatalf("logout -> %d, want 200: %s", rec.Code, rec.Body.String())
			}
			for _, name := range []string{sessionName, csrfName} {
				c := cookieNamed(t, rec, name)
				if c.MaxAge >= 0 || c.Path != tc.wantCookiePath {
					t.Fatalf("logout cookie %s MaxAge=%d Path=%q, want cleared at %q", name, c.MaxAge, c.Path, tc.wantCookiePath)
				}
			}

			legacy := httptest.NewRequest(http.MethodGet, tc.wantRoot+"?keep=1&token=jwt-secret", nil)
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, legacy)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("legacy launch URL -> %d, want 303", rec.Code)
			}
			if got := rec.Header().Get("Location"); got != tc.wantRoot+"?keep=1" {
				t.Fatalf("legacy strip Location = %q, want %q", got, tc.wantRoot+"?keep=1")
			}
		})
	}
}

// A reverse proxy strips the mount prefix before forwarding these requests.
// Redirects and cookie paths must use the same escaped spelling of that prefix.
func TestRouterEscapesBasePathOnce(t *testing.T) {
	for _, tc := range []struct{ name, basePath, escaped string }{
		{"space", "/file manager", "/file%20manager"},
		{"percent", "/files%20literal", "/files%2520literal"},
		{"unicode", "/fișiere", "/fi%C8%99iere"},
		{"semicolon", "/files;v2", "/files%3Bv2"},
		{"backslash", `/files\v2`, "/files%5Cv2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore[stubAdapter]()
			t.Cleanup(store.Close)
			h := NewRouter(AppConfig{
				Name: "file-manager", JWTSecret: "secret", PanelURL: "http://panel.test", BasePath: tc.basePath,
			}, store, func(map[string]any) (stubAdapter, error) { return stubAdapter{}, nil }, func(chi.Router) {})
			token := signBootstrapTokenForApp(t, "secret", time.Now().Add(30*time.Second), jwt.ClaimStrings{"bootstrap"}, "file-manager")
			launch := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(url.Values{"token": {token}}.Encode()))
			launch.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			launch.Header.Set("Origin", "http://panel.test")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, launch)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("launch -> %d, want 303: %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Location"); got != tc.escaped+"/" {
				t.Errorf("launch Location = %q, want %q", got, tc.escaped+"/")
			}
			session := cookieNamed(t, rec, SessionCookieName("file-manager"))
			csrf := cookieNamed(t, rec, CSRFCookieName("file-manager"))
			for _, c := range []*http.Cookie{session, csrf} {
				if c.Path != tc.escaped {
					t.Errorf("launch cookie %s Path = %q, want %q", c.Name, c.Path, tc.escaped)
				}
			}

			me := httptest.NewRequest(http.MethodGet, "/api/session/me", nil)
			me.AddCookie(session)
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, me)
			if rec.Code != http.StatusOK {
				t.Fatalf("session me -> %d, want 200", rec.Code)
			}
			if got := cookieNamed(t, rec, csrf.Name).Path; got != tc.escaped {
				t.Errorf("restored CSRF Path = %q, want %q", got, tc.escaped)
			}

			logout := httptest.NewRequest(http.MethodPost, "/api/session/logout", nil)
			logout.AddCookie(session)
			logout.AddCookie(csrf)
			logout.Header.Set(HeaderCSRF, csrf.Value)
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, logout)
			if rec.Code != http.StatusOK || store.Get(session.Value) != nil {
				t.Fatalf("logout -> %d or session survived", rec.Code)
			}
			for _, name := range []string{session.Name, csrf.Name} {
				c := cookieNamed(t, rec, name)
				if c.MaxAge >= 0 || c.Path != tc.escaped {
					t.Errorf("logout cookie %s MaxAge=%d Path=%q, want cleared at %q", name, c.MaxAge, c.Path, tc.escaped)
				}
			}

			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/folder?keep=1&token=secret", nil))
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != tc.escaped+"/folder?keep=1" {
				t.Errorf("legacy redirect -> %d %q, want 303 %q", rec.Code, rec.Header().Get("Location"), tc.escaped+"/folder?keep=1")
			}
		})
	}
}

// The legacy-parameter redirect prepends the base path to a root-relative
// target, so the normalised prefix must never let the result start with "//"
// or a backslash that browsers read as an authority.
func TestNormalizeBasePath(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"/", ""},
		{"  ", ""},
		{"/file-manager", "/file-manager"},
		{"/file-manager/", "/file-manager"},
		{"file-manager", "/file-manager"},
		{"//evil.example", "/evil.example"},
		{`/\evil.example`, "/%5Cevil.example"},
	} {
		if got := normalizeBasePath(tc.in); got != tc.want {
			t.Errorf("normalizeBasePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
