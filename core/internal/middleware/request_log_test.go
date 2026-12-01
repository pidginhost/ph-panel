package middleware

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The agent install URL carries a single-use bootstrap token as ?token=.
// The request log must not copy it into the journal, and the handler must
// still see the real value.
func TestRequestLoggerRedactsTokenQuery(t *testing.T) {
	var out bytes.Buffer
	var seen string
	h := RequestLogger(log.New(&out, "", 0))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.Query().Get("token")
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/install/agent.sh?token=bootstrap-secret-value&arch=amd64", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)

	if seen != "bootstrap-secret-value" {
		t.Fatalf("handler saw token %q", seen)
	}
	line := out.String()
	if strings.Contains(line, "bootstrap-secret-value") {
		t.Fatalf("request log carries the token: %s", line)
	}
	if !strings.Contains(line, "/api/install/agent.sh?") || !strings.Contains(line, "arch=amd64") || !strings.Contains(line, "token=REDACTED") {
		t.Fatalf("request log lost the request line: %s", line)
	}
}

func TestRequestLoggerQueryRedaction(t *testing.T) {
	const token = "test-bootstrap-value"
	for _, tt := range []struct {
		name      string
		query     string
		wantQuery string
	}{
		{
			name:      "encoded key",
			query:     "%74oken=" + token + "&arch=amd64",
			wantQuery: "arch=amd64&token=REDACTED",
		},
		{
			name:      "repeated token",
			query:     "token=" + token + "&%74oken=second-test-value",
			wantQuery: "token=REDACTED",
		},
		{
			name:      "semicolon after token",
			query:     "token=" + token + ";arch=amd64",
			wantQuery: "REDACTED",
		},
		{
			name:      "semicolon before token",
			query:     "arch=amd64;token=" + token,
			wantQuery: "REDACTED",
		},
		{
			name:      "invalid value escape",
			query:     "arch=amd64&token=" + token + "%zz",
			wantQuery: "REDACTED",
		},
		{
			name:      "truncated value escape",
			query:     "token=" + token + "%",
			wantQuery: "REDACTED",
		},
		{
			name:      "invalid key escape",
			query:     "to%zzken=" + token,
			wantQuery: "REDACTED",
		},
		{
			name:      "partially parsed query",
			query:     "token=" + token + "&arch=%zz",
			wantQuery: "REDACTED",
		},
		{
			name:      "valid query without token",
			query:     "z=a%20b&a=1&a=2",
			wantQuery: "z=a%20b&a=1&a=2",
		},
		{
			name: "empty query",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const path = "/api/install/agent.sh"
			uri := path + "?" + tt.query
			req := httptest.NewRequest(http.MethodGet, uri, nil)
			originalURL := *req.URL
			var out bytes.Buffer
			called := false
			h := RequestLogger(log.New(&out, "", 0))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				assert.Equal(t, uri, r.RequestURI)
				assert.Equal(t, originalURL, *r.URL)
				w.WriteHeader(http.StatusBadRequest)
			}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			require.True(t, called)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Equal(t, uri, req.RequestURI)
			assert.Equal(t, originalURL, *req.URL)
			line := out.String()
			assert.Contains(t, line, path+"?"+tt.wantQuery+" HTTP/1.1\"")
			assert.Contains(t, line, "- 400 0B in ")
			assert.NotContains(t, line, token)
			assert.NotContains(t, line, "second-test-value")
		})
	}
}
