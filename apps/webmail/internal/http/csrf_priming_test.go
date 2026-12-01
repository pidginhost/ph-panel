package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewRouterCSRFPrimingOriginAndProxyTrust(t *testing.T) {
	const body = `{"using":[],"method_calls":[["Session/me",{},"0"]]}`
	for _, tc := range []struct {
		name       string
		target     string
		remote     string
		proto      string
		origin     string
		noRealIP   bool
		csrfCookie bool
		csrfHeader bool
		wantStatus int
		wantSecure bool
	}{
		{name: "direct TLS", target: "https://webmail.example/api/rpc", origin: "https://webmail.example", noRealIP: true, wantStatus: http.StatusOK, wantSecure: true},
		{name: "direct HTTP", origin: "http://webmail.example", wantStatus: http.StatusOK},
		{name: "trusted HTTPS proxy", remote: "192.0.2.10:1234", proto: "https", origin: "https://webmail.example", wantStatus: http.StatusOK, wantSecure: true},
		{name: "allowed panel origin", remote: "192.0.2.10:1234", proto: "https", origin: "https://panel.example", wantStatus: http.StatusOK, wantSecure: true},
		{name: "untrusted HTTPS claim", proto: "https", origin: "https://webmail.example", wantStatus: http.StatusForbidden},
		{name: "untrusted claim leaves HTTP cookies", proto: "https", origin: "http://webmail.example", wantStatus: http.StatusOK},
		{name: "no proxy middleware", remote: "192.0.2.10:1234", proto: "https", origin: "https://webmail.example", noRealIP: true, wantStatus: http.StatusForbidden},
		{name: "trusted proxy without scheme", remote: "192.0.2.10:1234", origin: "https://webmail.example", wantStatus: http.StatusForbidden},
		{name: "missing origin", wantStatus: http.StatusForbidden},
		{name: "foreign origin", origin: "https://foreign.example", wantStatus: http.StatusForbidden},
		{name: "opaque origin", origin: "null", wantStatus: http.StatusForbidden},
		{name: "malformed origin", origin: "://", wantStatus: http.StatusForbidden},
		{name: "existing CSRF cookie requires header", origin: "http://webmail.example", csrfCookie: true, wantStatus: http.StatusForbidden},
		{name: "CSRF pair without origin", csrfCookie: true, csrfHeader: true, wantStatus: http.StatusOK},
		{name: "CSRF pair with opaque origin", origin: "null", csrfCookie: true, csrfHeader: true, wantStatus: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := newTestSession()
			called := false
			d := quietDispatcher()
			d.Register("Session/me", func(ctx context.Context, _ json.RawMessage) (any, error) {
				called = true
				got, ok := SessionFromContext(ctx)
				require.True(t, ok)
				require.Equal(t, sess.ID, got.ID)
				return csrfRefreshMarker{CSRFToken: got.CSRFToken, ExpiresAt: got.ExpiresAt}, nil
			})
			deps := RouterDeps{
				Dispatcher:    d,
				OriginCheckMW: OriginCheckWithSameOrigin([]string{"https://panel.example"}),
				CSRFMW:        CSRFMiddleware(),
				RPCSessionMW: func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						next.ServeHTTP(w, withSession(r, sess))
					})
				},
			}
			if !tc.noRealIP {
				var err error
				deps.RealIP, err = NewRealIP([]string{"192.0.2.10/32"})
				require.NoError(t, err)
			}
			target := tc.target
			if target == "" {
				target = "http://webmail.example/api/rpc"
			}
			req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
			req.RemoteAddr = "198.51.100.20:1234"
			if tc.remote != "" {
				req.RemoteAddr = tc.remote
			}
			req.Header.Set("X-Forwarded-Proto", tc.proto)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			req.AddCookie(&http.Cookie{Name: CookieSession, Value: sess.ID.String()})
			if tc.csrfCookie {
				req.AddCookie(&http.Cookie{Name: CookieCSRF, Value: sess.CSRFToken})
			}
			if tc.csrfHeader {
				req.Header.Set(HeaderCSRF, sess.CSRFToken)
			}
			rec := httptest.NewRecorder()
			NewRouter(deps).ServeHTTP(rec, req)

			require.Equal(t, tc.wantStatus, rec.Code)
			cookies := rec.Result().Cookies()
			if tc.wantStatus != http.StatusOK {
				require.False(t, called)
				require.Empty(t, cookies)
				return
			}
			require.True(t, called)
			require.Len(t, cookies, 1)
			require.Equal(t, CookieCSRF, cookies[0].Name)
			require.Equal(t, sess.CSRFToken, cookies[0].Value)
			require.Equal(t, tc.wantSecure, cookies[0].Secure)
			require.False(t, cookies[0].HttpOnly)
			require.Equal(t, http.SameSiteLaxMode, cookies[0].SameSite)
			require.Equal(t, "/", cookies[0].Path)
		})
	}
}
