package appsdk

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func corsChain(allowed []string) http.Handler {
	return CORSMiddleware(allowed)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
}

// TestCORSDoesNotReflectArbitraryOrigin is the core regression: an origin that
// is not explicitly allowlisted must never be echoed back, and never with
// Access-Control-Allow-Credentials, or any website could make credentialed
// requests against a logged-in user's session.
func TestCORSDoesNotReflectArbitraryOrigin(t *testing.T) {
	h := corsChain(nil) // same-origin only
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("ACAO leaked for arbitrary origin: %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("credentials allowed for arbitrary origin: %q", got)
	}
}

// TestCORSAllowsConfiguredOrigin confirms an explicitly allowlisted origin is
// echoed with credentials so genuine cross-origin dev setups keep working.
func TestCORSAllowsConfiguredOrigin(t *testing.T) {
	h := corsChain([]string{"https://panel.example"})
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "https://panel.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://panel.example" {
		t.Fatalf("ACAO = %q, want the allowlisted origin", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("ACA-Credentials = %q, want true", got)
	}
}

// TestCORSRejectsUnlistedOriginWhenAllowlistSet ensures a non-allowlisted
// origin gets no CORS headers even when an allowlist is configured.
func TestCORSRejectsUnlistedOriginWhenAllowlistSet(t *testing.T) {
	h := corsChain([]string{"https://panel.example"})
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("ACAO leaked for unlisted origin: %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("credentials allowed for unlisted origin: %q", got)
	}
	if got := rec.Header().Get("Vary"); got != "Origin" {
		t.Fatalf("Vary = %q, want Origin for cache-safe allowlist handling", got)
	}
}

// TestCORSAllowlistNormalizesTrailingSlashAndCase tolerates config that adds a
// trailing slash or uppercase, matching the browser-sent Origin.
func TestCORSAllowlistNormalizesTrailingSlashAndCase(t *testing.T) {
	h := corsChain([]string{"HTTPS://Panel.Example/"})
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "https://panel.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://panel.example" {
		t.Fatalf("ACAO = %q, want normalized match", got)
	}
}

// TestCORSAllowlistNormalizesDefaultPort treats the default HTTPS port as the
// same origin instead of silently disabling a correctly configured caller.
func TestCORSAllowlistNormalizesDefaultPort(t *testing.T) {
	h := corsChain([]string{"https://panel.example:443"})
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "https://panel.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://panel.example" {
		t.Fatalf("ACAO = %q, want default-port origin match", got)
	}
}

func TestCORSAllowlistNormalizesHostAndPortSpelling(t *testing.T) {
	for _, tc := range []struct{ configured, origin string }{
		{"https://panel.example:08443", "https://panel.example:8443"},
		{"https://[2001:0db8:0:0:0:0:0:1]:0443", "https://[2001:db8::1]"},
	} {
		t.Run(tc.configured, func(t *testing.T) {
			h := corsChain([]string{tc.configured})
			req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
			req.Header.Set("Origin", tc.origin)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != tc.origin {
				t.Fatalf("ACAO = %q, want the configured origin", got)
			}
		})
	}
}

// TestCORSRejectsInvalidAllowlistEntries keeps non-origin URL values and opaque
// browser origins out of a credentialed CORS policy.
func TestCORSRejectsInvalidAllowlistEntries(t *testing.T) {
	tests := []string{
		"null",
		"ftp://panel.example",
		"https://user@panel.example",
		"https://panel.example/path",
		"https://panel.example?query=value",
		"https://panel.example#fragment",
		"https://panel.example:65536",
	}
	for _, origin := range tests {
		t.Run(origin, func(t *testing.T) {
			h := corsChain([]string{origin})
			req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
			req.Header.Set("Origin", origin)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
				t.Fatalf("ACAO leaked for invalid origin: %q", got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
				t.Fatalf("credentials allowed for invalid origin: %q", got)
			}
		})
	}
}

// TestCORSPreflightAllowlisted returns 204 with headers for an allowlisted
// preflight.
func TestCORSPreflightAllowlisted(t *testing.T) {
	h := corsChain([]string{"https://panel.example"})
	req := httptest.NewRequest(http.MethodOptions, "/api/health", nil)
	req.Header.Set("Origin", "https://panel.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://panel.example" {
		t.Fatalf("preflight ACAO = %q", got)
	}
}

// TestCORSNoOriginNoHeaders confirms same-origin requests (no Origin header)
// are served with no CORS headers.
func TestCORSNoOriginNoHeaders(t *testing.T) {
	h := corsChain([]string{"https://panel.example"})
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("ACAO set with no Origin: %q", got)
	}
	if got := rec.Header().Get("Vary"); got != "Origin" {
		t.Fatalf("Vary = %q, want Origin for cache-safe allowlist handling", got)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}
