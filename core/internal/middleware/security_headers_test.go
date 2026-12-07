package middleware_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/pidginhost/ph-panel/core/internal/middleware"
)

func TestSecurityHeadersSetsCSPAndBrowserHardeningHeaders(t *testing.T) {
	h := middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	headers := rec.Result().Header
	csp := headers.Get("Content-Security-Policy")
	assert.Contains(t, csp, "default-src 'self'")
	assert.Contains(t, csp, "script-src 'self'")
	assert.Contains(t, csp, "frame-ancestors 'none'")
	assert.NotContains(t, csp, "script-src 'self' 'unsafe-inline'", "scripts must not permit inline execution")
	assert.Equal(t, "DENY", headers.Get("X-Frame-Options"))
	assert.Equal(t, "nosniff", headers.Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin-when-cross-origin", headers.Get("Referrer-Policy"))
	assert.True(t, strings.Contains(headers.Get("Permissions-Policy"), "camera=()"))
	assert.Equal(t, "max-age=31536000; includeSubDomains", headers.Get("Strict-Transport-Security"))
}

func TestSecurityHeadersKeepsHSTSOffPlainHTTP(t *testing.T) {
	h := middleware.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	assert.Empty(t, rec.Result().Header.Get("Strict-Transport-Security"))
	assert.NotEmpty(t, rec.Result().Header.Get("Content-Security-Policy"))
}

func TestSecurityHeadersAllowsConfiguredAppFormActions(t *testing.T) {
	h := middleware.SecurityHeadersWithFormActions(map[string]string{
		"file-manager": "https://files.example.com/launch",
		"db-manager":   "https://db.example.com/app",
		"duplicate":    "https://files.example.com/other",
		"bad":          "not a url",
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, req)

	csp := rec.Result().Header.Get("Content-Security-Policy")
	assert.Contains(t, csp, "form-action 'self'")
	assert.Contains(t, csp, "https://files.example.com")
	assert.Contains(t, csp, "https://db.example.com")
	assert.NotContains(t, csp, "not a url")
	assert.Equal(t, 1, strings.Count(csp, "https://files.example.com"))
}
