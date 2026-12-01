package appsdk

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// stubAdapter is a noop value the per-app factory returns; the test
// only exercises the routing skeleton, never a real adapter.
type stubAdapter struct{}

func newTestRouter(t *testing.T, staticDir string) http.Handler {
	t.Helper()
	cfg := AppConfig{
		Name:      "file-manager",
		Version:   "test",
		StaticDir: staticDir,
		JWTSecret: "test-secret",
		PanelURL:  "http://panel.test",
	}
	store := NewStore[stubAdapter]()
	t.Cleanup(store.Close)
	return NewRouter(cfg, store, func(map[string]any) (stubAdapter, error) {
		return stubAdapter{}, nil
	}, func(_ chi.Router) {})
}

// TestRouter_GETRootServesSPA pins the regression that put the apps
// in a redirect loop / 405 state on form-POST launch: chi treats a
// method mismatch on a registered route as 405 and short-circuits
// before r.NotFound fires, so the 303-See-Other redirect from
// HandleBootstrapForm landed on GET "/" → 405.
func TestRouter_GETRootServesSPA(t *testing.T) {
	staticDir := t.TempDir()
	body := []byte("<html><body>spa-index</body></html>")
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), body, 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}

	r := newTestRouter(t, staticDir)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / → %d, want 200; body=%q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "spa-index") {
		t.Errorf("GET / body = %q, want SPA index.html contents", rec.Body.String())
	}
}

// TestRouter_GETSPADeepLinkServesIndex covers the typical refresh-on-
// deep-link case (e.g. user reloads /folders/abc inside the SPA).
// chi's NotFound handler must fire on unknown GETs and serve
// index.html so client-side routing takes over.
func TestRouter_GETSPADeepLinkServesIndex(t *testing.T) {
	staticDir := t.TempDir()
	body := []byte("<html>spa-deeplink</html>")
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), body, 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}

	r := newTestRouter(t, staticDir)

	req := httptest.NewRequest(http.MethodGet, "/folders/abc/file.txt", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("deep link GET → %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "spa-deeplink") {
		t.Errorf("deep link body = %q, want index.html", rec.Body.String())
	}
}

// TestRouter_PostRootStillReachesBootstrap guards against a regression
// where a future SPA wiring change accidentally captures POST / before
// HandleBootstrapForm runs. We don't want to validate the full token
// dance here (that's covered in bootstrap_test.go); we just confirm
// the registered POST handler fires by inspecting the failure path
// for a missing-token form.
func TestRouter_PostRootStillReachesBootstrap(t *testing.T) {
	r := newTestRouter(t, t.TempDir())

	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	// What we care about is that the response matches the bootstrap-form
	// error path rather than the router's 405 response.
	if rec.Code == http.StatusMethodNotAllowed {
		t.Fatalf("POST / returned 405 — bootstrap-form handler not wired")
	}
}

// TestRouter_LegacySessionSurfaceRemoved pins the removal of the two
// pre-cookie session entry points: the JSON bootstrap that read the
// JWT from a URL token, and the /api/s/{sessionId} group that carried
// the session id in the path (and therefore into access logs and
// history). Both must be plain 404s — the only session surface is the
// form-POST launch plus the cookie-scoped routes.
func TestRouter_LegacySessionSurfaceRemoved(t *testing.T) {
	r := newTestRouter(t, "")

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/session/bootstrap"},
		{http.MethodGet, "/api/s/some-session-id/preferences"},
		{http.MethodPut, "/api/s/some-session-id/preferences"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s → %d, want 404 (legacy session surface must be gone)", tc.method, tc.path, rec.Code)
		}
	}
}

func TestRouter_StripsLegacyLaunchParametersBeforeServingSPA(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("spa-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	r := newTestRouter(t, staticDir)

	req := httptest.NewRequest(http.MethodGet, "/?keep=1&token=jwt-secret&prefs=panel-preferences", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("legacy launch URL -> %d, want 303", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/?keep=1" {
		t.Fatalf("redirect Location = %q, want /?keep=1", got)
	}
	if strings.Contains(rec.Body.String(), "jwt-secret") || strings.Contains(rec.Body.String(), "panel-preferences") {
		t.Fatalf("redirect body retained legacy launch data: %q", rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestRouter_StripsLegacyLaunchParametersWithMalformedValues(t *testing.T) {
	staticDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "index.html"), []byte("spa-index"), 0o644); err != nil {
		t.Fatalf("write index: %v", err)
	}
	r := newTestRouter(t, staticDir)

	req := httptest.NewRequest(http.MethodGet, "/?keep=a%2Fb&token=%zz&after=%zz", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("malformed legacy launch URL -> %d, want 303", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/?keep=a%2Fb&after=%zz" {
		t.Fatalf("redirect Location = %q, want preserved non-secret parameters", got)
	}
	if strings.Contains(rec.Header().Get("Location"), "token") {
		t.Fatalf("redirect retained token parameter: %q", rec.Header().Get("Location"))
	}
}

func TestRouter_PreservesAPIQueryParameters(t *testing.T) {
	r := newTestRouter(t, "")
	req := httptest.NewRequest(http.MethodGet, "/api/info?token=page-token&prefs=compact", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("API query parameters -> %d, want 200", rec.Code)
	}
}

// endless yields an unbounded stream of one byte without allocating it.
type endless byte

func (e endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(e)
	}
	return len(p), nil
}

// TestRouter_APIRefusesOversizedBodies pins the /api body cap: a declared
// body over the cap is refused with 413 before any handler runs, and one
// whose size was not declared stops being read at the cap.
func TestRouter_APIRefusesOversizedBodies(t *testing.T) {
	r := newTestRouter(t, "")

	req := httptest.NewRequest(http.MethodPost, "/api/session/logout", strings.NewReader("{}"))
	req.ContentLength = MaxRequestBodyBytes + 1
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared cap+1 body: got %d, want 413; body=%q", rec.Code, rec.Body.String())
	}

	var readErr error
	var read int64
	h := limitRequestBody(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		read, readErr = io.Copy(io.Discard, r.Body)
	}))
	req = httptest.NewRequest(http.MethodPost, "/api/files/write", io.LimitReader(endless('x'), MaxRequestBodyBytes+1))
	req.ContentLength = -1
	h.ServeHTTP(httptest.NewRecorder(), req)
	var tooLarge *http.MaxBytesError
	if !errors.As(readErr, &tooLarge) || read != MaxRequestBodyBytes {
		t.Fatalf("undeclared cap+1 body: read %d bytes, err %v; want %d bytes and a MaxBytesError", read, readErr, MaxRequestBodyBytes)
	}
}

func TestRouter_JSONBodyLimitBeforeMutation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   func() io.Reader
		status int
	}{
		{"exact limit", func() io.Reader {
			return io.MultiReader(strings.NewReader(`{"value":"saved"}`), io.LimitReader(endless(' '), MaxRequestBodyBytes-17))
		}, http.StatusOK},
		{"oversized value", func() io.Reader {
			return io.MultiReader(strings.NewReader(`{"value":"`), io.LimitReader(endless('x'), MaxRequestBodyBytes))
		}, http.StatusRequestEntityTooLarge},
		{"oversized trailing space", func() io.Reader {
			return io.MultiReader(strings.NewReader(`{"value":"changed"}`), io.LimitReader(endless(' '), MaxRequestBodyBytes))
		}, http.StatusRequestEntityTooLarge},
		{"second JSON value", func() io.Reader {
			return strings.NewReader(`{"value":"changed"} {}`)
		}, http.StatusBadRequest},
		{"invalid JSON", func() io.Reader { return strings.NewReader(`{"value":`) }, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore[stubAdapter]()
			t.Cleanup(store.Close)
			sid := store.CreateWithPanelURLAndCSRF(stubAdapter{}, "", "csrf-token")
			store.Get(sid).appPrefs.set(map[string]any{"value": "before"})
			router := NewRouter(AppConfig{Name: "test"}, store, nil, func(chi.Router) {})
			req := httptest.NewRequest(http.MethodPut, "/api/preferences", tc.body())
			req.ContentLength = -1
			req.AddCookie(&http.Cookie{Name: SessionCookieName("test"), Value: sid})
			req.AddCookie(&http.Cookie{Name: CSRFCookieName("test"), Value: "csrf-token"})
			req.Header.Set(HeaderCSRF, "csrf-token")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if tc.status == http.StatusRequestEntityTooLarge {
				var response map[string]string
				if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
					t.Fatalf("decode error response: %v", err)
				}
				if response["error"] != "request_too_large" {
					t.Fatalf("error = %q, want request_too_large", response["error"])
				}
			}

			req = httptest.NewRequest(http.MethodGet, "/api/preferences", nil)
			req.AddCookie(&http.Cookie{Name: SessionCookieName("test"), Value: sid})
			rec = httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			var values map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &values); err != nil {
				t.Fatalf("decode preferences: %v", err)
			}
			wantValue := "before"
			if tc.status == http.StatusOK {
				wantValue = "saved"
			}
			if values["value"] != wantValue {
				t.Fatalf("stored value = %v, want %s", values["value"], wantValue)
			}
		})
	}
}
