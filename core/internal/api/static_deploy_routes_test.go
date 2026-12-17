package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/staticdeploy"
	"github.com/pidginhost/ph-panel/core/internal/config"
)

const listedOrigin = "https://billing.example.com"

func ticketRouter(t *testing.T) http.Handler {
	t.Helper()
	cfg := config.Load()
	cfg.IPRateLimitPerMinute = 1000
	cfg.UploadOrigins = []string{listedOrigin}
	return NewRouter(Deps{Config: cfg})
}

func serveOrigin(router http.Handler, method, path, origin string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func corsHeaders(rec *httptest.ResponseRecorder) map[string]string {
	out := map[string]string{}
	for k := range rec.Header() {
		if strings.HasPrefix(k, "Access-Control-") {
			out[k] = rec.Header().Get(k)
		}
	}
	return out
}

var preflight = map[string]string{
	"Access-Control-Request-Method":  "PUT",
	"Access-Control-Request-Headers": "authorization, content-range, content-type",
}

// A page of a listed origin may call the ticket routes from a browser:
// preflights, answers, errors and rate limits all carry the origin. No
// cookie is ever used, so credentials are never allowed, and nothing else
// of the panel answers another origin.
func TestTicketRoutesCrossOrigin(t *testing.T) {
	router := ticketRouter(t)
	archive := "/api/static-deploys/" + uuid.NewString() + "/archive"

	t.Run("preflight of a listed origin", func(t *testing.T) {
		rec := serveOrigin(router, http.MethodOptions, archive, listedOrigin, preflight)
		require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
		assert.Equal(t, map[string]string{
			"Access-Control-Allow-Origin":  listedOrigin,
			"Access-Control-Allow-Methods": "PUT, GET, POST",
			"Access-Control-Allow-Headers": "Authorization, Content-Range, Content-Type",
			"Access-Control-Max-Age":       "600",
		}, corsHeaders(rec))
		assert.Contains(t, rec.Header().Values("Vary"), "Origin")
	})

	t.Run("error answer", func(t *testing.T) {
		rec := serveOrigin(router, http.MethodPut, archive, listedOrigin, map[string]string{"Authorization": "Bearer nope"})
		require.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Equal(t, map[string]string{
			"Access-Control-Allow-Origin":   listedOrigin,
			"Access-Control-Expose-Headers": "Retry-After",
		}, corsHeaders(rec))
		assert.Contains(t, rec.Header().Values("Vary"), "Origin")
	})

	t.Run("real answer", func(t *testing.T) {
		ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
		h := staticdeploy.CrossOrigin(map[string]bool{listedOrigin: true})(ok)
		rec := serveOrigin(h, http.MethodGet, "/api/static-deploys/"+uuid.NewString(), listedOrigin, nil)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Equal(t, listedOrigin, rec.Header().Get("Access-Control-Allow-Origin"))
		assert.Equal(t, "Retry-After", rec.Header().Get("Access-Control-Expose-Headers"))
	})

	t.Run("rate limited", func(t *testing.T) {
		router := ticketRouter(t)
		state := "/api/static-deploys/" + uuid.NewString()
		var rec *httptest.ResponseRecorder
		for i := 0; i < 400; i++ {
			rec = serveOrigin(router, http.MethodGet, state, listedOrigin, nil)
			if rec.Code == http.StatusTooManyRequests {
				break
			}
		}
		require.Equal(t, http.StatusTooManyRequests, rec.Code)
		assert.NotEmpty(t, rec.Header().Get("Retry-After"))
		assert.Equal(t, listedOrigin, rec.Header().Get("Access-Control-Allow-Origin"))
		assert.Equal(t, "Retry-After", rec.Header().Get("Access-Control-Expose-Headers"))
	})

	for _, origin := range []string{
		"https://evil.example.com", "null", "http://billing.example.com", "https://billing.example.com:8443",
		"https://BILLING.example.com.evil.test", "",
	} {
		t.Run("unlisted "+origin, func(t *testing.T) {
			rec := serveOrigin(router, http.MethodOptions, archive, origin, preflight)
			assert.NotEqual(t, http.StatusNoContent, rec.Code)
			assert.Empty(t, corsHeaders(rec))
			rec = serveOrigin(router, http.MethodGet, "/api/static-deploys/"+uuid.NewString(), origin, nil)
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Empty(t, corsHeaders(rec))
		})
	}

	for _, path := range []string{"/api/account/domains", "/api/auth/login", "/api/admin/settings", "/api/branding", "/api/static-deploysx"} {
		t.Run("no preflight on "+path, func(t *testing.T) {
			rec := serveOrigin(router, http.MethodOptions, path, listedOrigin, preflight)
			assert.NotEqual(t, http.StatusNoContent, rec.Code)
			assert.Empty(t, corsHeaders(rec))
			rec = serveOrigin(router, http.MethodGet, path, listedOrigin, nil)
			assert.Empty(t, corsHeaders(rec))
		})
	}

	for _, rec := range []*httptest.ResponseRecorder{
		serveOrigin(router, http.MethodOptions, archive, listedOrigin, preflight),
		serveOrigin(router, http.MethodGet, archive, listedOrigin, nil),
	} {
		assert.NotEqual(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
		assert.Empty(t, rec.Header().Get("Access-Control-Allow-Credentials"))
	}
}

// An archive is thousands of slices: the ticket routes sit outside every
// mutation limit, and their own per-address limit lets 200 a minute through.
func TestTicketSlicesPassTheRouteLimits(t *testing.T) {
	router := ticketRouter(t)
	slice := "/api/static-deploys/" + uuid.NewString() + "/archive"
	for i := range 200 {
		req := httptest.NewRequest(http.MethodPut, slice, strings.NewReader("x"))
		req.Header.Set("Content-Range", "bytes 0-0/1")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusUnauthorized, rec.Code, "slice %d: %s", i+1, rec.Body.String())
		require.Contains(t, rec.Body.String(), "invalid_ticket", "the ticket handler must be mounted")
	}
}
