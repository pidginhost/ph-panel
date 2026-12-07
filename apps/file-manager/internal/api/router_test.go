package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

func TestNewRouterServesSPAWhenStaticDirExists(t *testing.T) {
	staticDir := t.TempDir()
	writeTestFile(t, staticDir, "index.html", "<html>file-manager</html>")

	router := NewRouter(appsdk.AppConfig{
		Name:      "file-manager",
		Version:   "test",
		StaticDir: staticDir,
		JWTSecret: "test-secret",
		PanelURL:  "http://localhost:5173",
	})

	req := httptest.NewRequest(http.MethodGet, "/files/home", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "file-manager") {
		t.Fatalf("expected SPA response, got %q", rec.Body.String())
	}
}

func TestNewRouterKeepsAPIRequestsOnAPIHandlers(t *testing.T) {
	staticDir := t.TempDir()
	writeTestFile(t, staticDir, "index.html", "<html>file-manager</html>")

	router := NewRouter(appsdk.AppConfig{
		Name:      "file-manager",
		Version:   "test",
		StaticDir: staticDir,
		JWTSecret: "test-secret",
		PanelURL:  "http://localhost:5173",
	})

	req := httptest.NewRequest(http.MethodGet, "/api/info", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "\"name\":\"file-manager\"") {
		t.Fatalf("expected info response, got %q", rec.Body.String())
	}
}

// The web server runs on the panel VM. A LocalAdapter there would serve the
// panel's own filesystem to whoever holds a launch token, so the web factory
// must never build one, whatever root_path the token carries.
func TestAdapterFromCredentialsRejectsLocalProtocol(t *testing.T) {
	for name, creds := range map[string]map[string]any{
		"empty root":    {"protocol": "local"},
		"explicit root": {"protocol": "local", "root_path": t.TempDir()},
		"system root":   {"protocol": "local", "root_path": "/etc"},
	} {
		t.Run(name, func(t *testing.T) {
			a, err := adapterFromCredentials(creds)
			require.Error(t, err)
			assert.Nil(t, a)
			assert.Contains(t, err.Error(), "unsupported protocol")
		})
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
