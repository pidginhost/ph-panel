package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSPAFallbackServesHistoryRoutes(t *testing.T) {
	root := newSPATestRoot(t)
	handler := spaFallback(root)

	for _, route := range []string{"/login", "/inbox", "/inbox/m~SU5CT1g", "/settings/display"} {
		t.Run(route, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))

			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if got := rec.Body.String(); !strings.Contains(got, "webmail-shell") {
				t.Fatalf("body=%q, want SPA shell", got)
			}
		})
	}
}

func TestSPAFallbackRejectsUnknownAPIPaths(t *testing.T) {
	root := newSPATestRoot(t)
	handler := spaFallback(root)

	for _, route := range []string{"/api", "/api/", "/api/not-found"} {
		t.Run(route, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))

			if rec.Code != http.StatusNotFound {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "webmail-shell") {
				t.Fatalf("API miss served SPA shell: %q", rec.Body.String())
			}
		})
	}
}

func TestSPAFallbackDoesNotServeShellForMissingStaticAssets(t *testing.T) {
	root := newSPATestRoot(t)
	handler := spaFallback(root)

	for _, route := range []string{"/assets/missing.js", "/assets/missing", "/sw.js", "/favicon.ico"} {
		t.Run(route, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))

			if rec.Code != http.StatusNotFound {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "webmail-shell") {
				t.Fatalf("missing asset served SPA shell: %q", rec.Body.String())
			}
		})
	}
}

func TestSPAFallbackServesExistingStaticAssets(t *testing.T) {
	root := newSPATestRoot(t)
	handler := spaFallback(root)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `console.log("webmail");` {
		t.Fatalf("asset body=%q", got)
	}
}

func TestSPAFallbackServesFaviconFromRoot(t *testing.T) {
	root := newSPATestRoot(t)
	writeSPATestFile(t, root, "favicon.svg", `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"></svg>`)
	handler := spaFallback(root)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/favicon.svg", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"></svg>` {
		t.Fatalf("favicon body=%q", got)
	}
	if contentType := rec.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "image/svg+xml") {
		t.Fatalf("Content-Type=%q, want image/svg+xml", contentType)
	}
}

func newSPATestRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeSPATestFile(t, root, "index.html", `<html><body>webmail-shell</body></html>`)
	writeSPATestFile(t, root, "assets/app.js", `console.log("webmail");`)
	return root
}

func writeSPATestFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
