package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIPRateLimiterLimitsByClientIP(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	limiter := NewIPRateLimiter(2, time.Minute)
	limiter.now = func() time.Time { return now }

	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "203.0.113.10:1234"
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("request %d: expected 204, got %d", i+1, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.10:5678"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for same IP, got %d", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "60" {
		t.Fatalf("expected Retry-After 60, got %q", got)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.11:1234"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected different IP to pass, got %d", rec.Code)
	}
}

func TestIPRateLimiterResetsAfterWindow(t *testing.T) {
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	limiter := NewIPRateLimiter(1, time.Minute)
	limiter.now = func() time.Time { return now }

	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.10:1234"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected first request to pass, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected second request to be limited, got %d", rec.Code)
	}

	now = now.Add(time.Minute)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected request after window to pass, got %d", rec.Code)
	}
}

func TestIPRateLimiterDisabled(t *testing.T) {
	limiter := NewIPRateLimiter(0, time.Minute)
	calls := 0
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.10:1234"
	for i := 0; i < 3; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("request %d: expected 204, got %d", i+1, rec.Code)
		}
	}
	if calls != 3 {
		t.Fatalf("expected 3 downstream calls, got %d", calls)
	}
}

// One IPv6 host is routinely given a whole /64. Keying on the full address
// would let it rotate source addresses past the limit.
func TestIPRateLimiterKeysIPv6OnSlash64(t *testing.T) {
	limiter := NewIPRateLimiter(1, time.Minute)
	handler := limiter.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	serve := func(remote string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = remote
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := serve("[2001:db8:1:2::10]:1234"); got != http.StatusNoContent {
		t.Fatalf("first request from the /64: %d", got)
	}
	if got := serve("[2001:db8:1:2:ffff::99]:1234"); got != http.StatusTooManyRequests {
		t.Fatalf("another address in the same /64: %d, want 429", got)
	}
	if got := serve("[2001:db8:1:3::10]:1234"); got != http.StatusNoContent {
		t.Fatalf("a different /64: %d, want 204", got)
	}
}

func TestRateLimitKey(t *testing.T) {
	for remote, want := range map[string]string{
		"203.0.113.10:1234":          "203.0.113.10",
		"[::ffff:203.0.113.10]:1234": "203.0.113.10",
		"[2001:db8:1:2::10]:1234":    "2001:db8:1:2::/64",
		"[fe80::1%eth0]:1234":        "fe80::/64",
		"not-an-address":             "not-an-address",
	} {
		if got := RateLimitKey(remote); got != want {
			t.Errorf("RateLimitKey(%q) = %q, want %q", remote, got, want)
		}
	}
}
