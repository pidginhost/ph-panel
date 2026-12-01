package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRealIP_NoXFFReturnsDirectPeer(t *testing.T) {
	r, err := NewRealIP([]string{"127.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:4242"
	got := r.ClientIP(req)
	if got == nil || got.String() != "127.0.0.1" {
		t.Fatalf("no XFF should return direct peer, got %v", got)
	}
}

func TestRealIP_UntrustedRemoteIgnoresXFF(t *testing.T) {
	r, err := NewRealIP([]string{"127.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "203.0.113.99:443"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	got := r.ClientIP(req)
	if got == nil || got.String() != "203.0.113.99" {
		t.Fatalf("untrusted xff should be ignored: %v", got)
	}
}

func TestRealIP_TrustedRemoteSingleXFF(t *testing.T) {
	r, err := NewRealIP([]string{"127.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1000"
	req.Header.Set("X-Forwarded-For", "203.0.113.42")
	got := r.ClientIP(req)
	if got == nil || got.String() != "203.0.113.42" {
		t.Fatalf("trusted xff: %v", got)
	}
}

func TestRealIP_TrustedRemoteUsesAllXFFHeaderLines(t *testing.T) {
	r, err := NewRealIP([]string{"127.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1000"
	req.Header.Add("X-Forwarded-For", "203.0.113.99")
	req.Header.Add("X-Forwarded-For", "10.0.0.5")
	got := r.ClientIP(req)
	if got == nil || got.String() != "10.0.0.5" {
		t.Fatalf("rightmost untrusted header line should win, got %v", got)
	}
}

func TestRealIP_TrustedRemoteMultipleXFFRightmostUntrustedWins(t *testing.T) {
	// 10.0.0.0/8 + 127.0.0.0/8 both trusted. The XFF is:
	//   "client, edge, inner".
	// Walking from the right: 10.0.0.7 (trusted), 10.0.0.5 (trusted),
	// 198.51.100.7 (untrusted) -- that is the real client.
	r, err := NewRealIP([]string{"127.0.0.0/8", "10.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1000"
	req.Header.Set("X-Forwarded-For", "198.51.100.7, 10.0.0.5, 10.0.0.7")
	got := r.ClientIP(req)
	if got == nil || got.String() != "198.51.100.7" {
		t.Fatalf("rightmost untrusted should win: %v", got)
	}
}

func TestRealIP_AllXFFEntriesTrustedFallsBackToPeer(t *testing.T) {
	r, err := NewRealIP([]string{"10.0.0.0/8", "127.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1000"
	req.Header.Set("X-Forwarded-For", "10.0.0.5, 10.0.0.6")
	got := r.ClientIP(req)
	if got == nil || got.String() != "127.0.0.1" {
		t.Fatalf("all-trusted XFF must fall back to peer, got %v", got)
	}
}

func TestRealIP_MalformedXFFFallsBackToPeer(t *testing.T) {
	r, err := NewRealIP([]string{"127.0.0.0/8", "10.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1000"
	req.Header.Set("X-Forwarded-For", "198.51.100.7, not-an-ip, 10.0.0.7")
	got := r.ClientIP(req)
	if got == nil || got.String() != "127.0.0.1" {
		t.Fatalf("malformed XFF must fall back to peer, got %v", got)
	}
}

func TestRealIPMiddlewareStoresClientIP(t *testing.T) {
	r, err := NewRealIP([]string{"127.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	h := r.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
		ip, ok := ClientIPFromContext(req.Context())
		if !ok || ip.String() != "198.51.100.7" {
			t.Fatalf("context ip: got %v ok=%v", ip, ok)
		}
	}))
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "127.0.0.1:1000"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	h.ServeHTTP(httptest.NewRecorder(), req)
}

func TestRealIPMiddlewarePanicsOnNilRealIP(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatalf("expected panic")
		}
	}()
	var r *RealIP
	_ = r.Middleware()
}

func TestRealIP_MalformedRemoteReturnsNil(t *testing.T) {
	r, err := NewRealIP(nil)
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "not-an-address"
	if got := r.ClientIP(req); got != nil {
		t.Fatalf("malformed remote should return nil, got %v", got)
	}
}

func TestNewRealIP_RejectsMalformedCIDR(t *testing.T) {
	if _, err := NewRealIP([]string{"not-a-cidr"}); err == nil {
		t.Fatalf("expected error for malformed CIDR")
	}
}

// X-Forwarded-Proto is a claim by whoever sent the request. It decides
// cookie Secure flags and the same-origin check, so only a trusted proxy
// may make it.
func TestRequestIsSecureTrustsForwardedProtoOnlyFromTrustedProxy(t *testing.T) {
	r, err := NewRealIP([]string{"127.0.0.0/8"})
	if err != nil {
		t.Fatalf("NewRealIP: %v", err)
	}
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{"127.0.0.1:1000", true},
		{"203.0.113.9:1000", false},
	} {
		var got bool
		h := r.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
			got = requestIsSecure(req)
		}))
		req := httptest.NewRequest("POST", "/api/rpc", nil)
		req.RemoteAddr = tc.remote
		req.Header.Set("X-Forwarded-Proto", "https")
		h.ServeHTTP(httptest.NewRecorder(), req)
		if got != tc.want {
			t.Errorf("X-Forwarded-Proto from %s: secure = %v, want %v", tc.remote, got, tc.want)
		}
	}
	if requestIsSecure(httptest.NewRequest("GET", "/", nil)) {
		t.Error("a plain request without RealIP must not be secure")
	}
}
