package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

func TestNewRouterServesSPAWhenStaticDirExists(t *testing.T) {
	staticDir := t.TempDir()
	writeTestFile(t, staticDir, "index.html", "<html>dns-manager</html>")

	router := NewRouter(appsdk.AppConfig{
		Name:      "dns-manager",
		Version:   "test",
		StaticDir: staticDir,
		JWTSecret: "test-secret",
		PanelURL:  "http://localhost",
	})

	req := httptest.NewRequest(http.MethodGet, "/zones", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "dns-manager") {
		t.Fatalf("expected SPA response, got %q", rec.Body.String())
	}
}

func TestNewRouterKeepsAPIRequestsOnAPIHandlers(t *testing.T) {
	staticDir := t.TempDir()
	writeTestFile(t, staticDir, "index.html", "<html>dns-manager</html>")

	router := NewRouter(appsdk.AppConfig{
		Name:      "dns-manager",
		Version:   "test",
		StaticDir: staticDir,
		JWTSecret: "test-secret",
		PanelURL:  "http://localhost",
	})

	req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "\"name\":\"dns-manager\"") {
		t.Fatalf("expected info response, got %q", rec.Body.String())
	}
}

func writeTestFile(t *testing.T, dir, name, content string) {
	t.Helper()

	target := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		t.Fatalf("write failed: %v", err)
	}
}
