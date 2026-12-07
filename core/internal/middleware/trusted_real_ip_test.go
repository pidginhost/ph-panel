package middleware_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

// recordHandler captures whatever RemoteAddr the wrapped handler sees.
func recordHandler() (http.HandlerFunc, *string) {
	var seen string
	return func(_ http.ResponseWriter, r *http.Request) {
		seen = r.RemoteAddr
	}, &seen
}

func TestTrustedRealIP_EmptyListNeverRewrites(t *testing.T) {
	h, seen := recordHandler()
	chain := mw.TrustedRealIP(nil)(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:1234"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	chain.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "203.0.113.5:1234", *seen,
		"empty trusted list must NEVER rewrite RemoteAddr; otherwise an attacker on a directly-exposed panel can spoof source IPs")
}

func TestTrustedRealIP_UntrustedPeerHeaderIgnored(t *testing.T) {
	h, seen := recordHandler()
	chain := mw.TrustedRealIP([]string{"10.0.0.0/8"})(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:1234" // public IP, NOT in trusted CIDR
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	chain.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "203.0.113.5:1234", *seen,
		"peer outside the trusted CIDR set must not have its X-Forwarded-For honoured")
}

func TestTrustedRealIP_TrustedPeerHeaderHonored(t *testing.T) {
	h, seen := recordHandler()
	chain := mw.TrustedRealIP([]string{"10.0.0.0/8"})(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.5.7:55555" // proxy in the trusted CIDR
	req.Header.Set("X-Forwarded-For", "203.0.113.42")
	chain.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "203.0.113.42:55555", *seen,
		"trusted proxy's X-Forwarded-For must replace the host portion of RemoteAddr while preserving the port")
}

func TestTrustedRealIP_PrefersFirstXFFEntry(t *testing.T) {
	// XFF convention: leftmost entry is the original client. Subsequent
	// entries are intermediate proxies. The middleware honours the
	// client's address, not the closest proxy's.
	h, seen := recordHandler()
	chain := mw.TrustedRealIP([]string{"10.0.0.0/8"})(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5555"
	req.Header.Set("X-Forwarded-For", "203.0.113.42, 10.0.0.99")
	chain.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "203.0.113.42:5555", *seen)
}

func TestTrustedRealIP_FallsBackToXRealIP(t *testing.T) {
	h, seen := recordHandler()
	chain := mw.TrustedRealIP([]string{"10.0.0.0/8"})(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.7:9090"
	req.Header.Set("X-Real-IP", "198.51.100.1")
	chain.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "198.51.100.1:9090", *seen)
}

func TestTrustedRealIP_GarbageHeaderDoesNotPanic(t *testing.T) {
	h, seen := recordHandler()
	chain := mw.TrustedRealIP([]string{"10.0.0.0/8"})(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.7:9090"
	req.Header.Set("X-Forwarded-For", "not-an-ip, also-not")
	chain.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "10.0.0.7:9090", *seen,
		"garbage in X-Forwarded-For must leave RemoteAddr untouched")
}

func TestTrustedRealIP_AcceptsBareIPInTrustedList(t *testing.T) {
	// Operators often write a single IP rather than `1.2.3.4/32`; the
	// helper auto-promotes to the host mask.
	h, seen := recordHandler()
	chain := mw.TrustedRealIP([]string{"10.0.0.5"})(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.5:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.99")
	chain.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "203.0.113.99:1234", *seen)
}

func TestTrustedRealIP_GarbageInTrustedListNarrowsNotWidens(t *testing.T) {
	// An unparseable trusted entry is dropped silently — the result is
	// a SMALLER trusted set, never a larger one. This is the correct
	// fail-safe direction.
	h, seen := recordHandler()
	chain := mw.TrustedRealIP([]string{"not-cidr", "10.0.0.0/8"})(h)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.5:1234"
	req.Header.Set("X-Forwarded-For", "1.2.3.4")
	chain.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, "203.0.113.5:1234", *seen)
}
