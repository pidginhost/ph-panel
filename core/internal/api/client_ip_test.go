package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// TrustedRealIP has already decided whether the forwarded headers count, so
// the session list must not read them again.
func TestClientIPIgnoresForwardedHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "203.0.113.42:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.1")
	assert.Equal(t, "203.0.113.42", clientIP(req))

	req.RemoteAddr = "[2001:db8::42]:1234"
	assert.Equal(t, "2001:db8::42", clientIP(req))

	req.RemoteAddr = "203.0.113.42"
	assert.Equal(t, "203.0.113.42", clientIP(req))
}
