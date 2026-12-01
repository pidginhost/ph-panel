package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serviceTokenNext() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func TestServiceTokenAuthPassesWithMatchingToken(t *testing.T) {
	h := ServiceTokenAuth("s3cret-token")(serviceTokenNext())
	r := httptest.NewRequest(http.MethodGet, "/api/internal/x", nil)
	r.Header.Set("Authorization", "Bearer s3cret-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("matching token must pass, got %d", w.Code)
	}
}

func TestServiceTokenAuthRejectsWrongToken(t *testing.T) {
	h := ServiceTokenAuth("s3cret-token")(serviceTokenNext())
	r := httptest.NewRequest(http.MethodGet, "/api/internal/x", nil)
	r.Header.Set("Authorization", "Bearer nope")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token must be 401, got %d", w.Code)
	}
}

func TestServiceTokenAuthRejectsLengthMismatch(t *testing.T) {
	h := ServiceTokenAuth("s3cret-token")(serviceTokenNext())
	r := httptest.NewRequest(http.MethodGet, "/api/internal/x", nil)
	r.Header.Set("Authorization", "Bearer s3cret-token-extra")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("length-mismatched token must be 401, got %d", w.Code)
	}
}

func TestServiceTokenAuthRejectsMissingHeader(t *testing.T) {
	h := ServiceTokenAuth("s3cret-token")(serviceTokenNext())
	r := httptest.NewRequest(http.MethodGet, "/api/internal/x", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("missing header must be 401, got %d", w.Code)
	}
	if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("missing header content type = %q, want application/json", got)
	}
	if !strings.Contains(w.Body.String(), `"error":"invalid_service_token"`) {
		t.Fatalf("missing header body = %s", w.Body.String())
	}
}

func TestServiceTokenAuthFailsClosedWhenUnconfigured(t *testing.T) {
	h := ServiceTokenAuth("")(serviceTokenNext())
	r := httptest.NewRequest(http.MethodGet, "/api/internal/x", nil)
	r.Header.Set("Authorization", "Bearer anything")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured token must fail closed with 503, got %d", w.Code)
	}
	if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("unconfigured content type = %q, want application/json", got)
	}
	if !strings.Contains(w.Body.String(), `"error":"service_auth_not_configured"`) {
		t.Fatalf("unconfigured body = %s", w.Body.String())
	}
}

func TestServiceTokenMatches(t *testing.T) {
	tests := []struct {
		name     string
		expected string
		got      string
		want     bool
	}{
		{name: "match", expected: "s3cret-token", got: "s3cret-token", want: true},
		{name: "same length mismatch", expected: "s3cret-token", got: "s3cret-tokem", want: false},
		{name: "short mismatch", expected: "s3cret-token", got: "s3cret", want: false},
		{name: "long mismatch", expected: "s3cret-token", got: "s3cret-token-extra", want: false},
		{name: "missing presented token", expected: "s3cret-token", got: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := serviceTokenMatches(tt.expected, tt.got); got != tt.want {
				t.Fatalf("serviceTokenMatches(%q, %q) = %t, want %t", tt.expected, tt.got, got, tt.want)
			}
		})
	}
}
