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

func TestRequestsUseTheCurrentSessionsCSRFToken(t *testing.T) {
	store := newMemStore()
	sess := seedSession(store, nil)
	svc := newSvc(store)
	d := quietDispatcher()
	d.Register("Draft/set", func(ctx context.Context, _ json.RawMessage) (any, error) {
		got, ok := SessionFromContext(ctx)
		require.True(t, ok)
		require.Equal(t, sess.ID, got.ID)
		return struct{}{}, nil
	})
	router := NewRouter(RouterDeps{
		Dispatcher:   d,
		RPCSessionMW: OptionalSessionMiddleware(svc),
		SessionMW:    SessionMiddleware(svc),
		CSRFMW:       CSRFMiddleware(),
		Upload:       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
	})
	for _, path := range []string{"/api/rpc", "/api/upload"} {
		for _, token := range []string{sess.CSRFToken, "previous"} {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"method_calls":[["Draft/set",{},"0"]]}`))
			req.AddCookie(&http.Cookie{Name: CookieSession, Value: sess.ID.String()})
			req.AddCookie(&http.Cookie{Name: CookieCSRF, Value: token})
			req.Header.Set(HeaderCSRF, token)
			resp := httptest.NewRecorder()
			router.ServeHTTP(resp, req)
			if token != sess.CSRFToken {
				require.Equal(t, http.StatusForbidden, resp.Code, path)
			} else if path == "/api/upload" {
				require.Equal(t, http.StatusNoContent, resp.Code)
			} else {
				require.Equal(t, http.StatusOK, resp.Code)
			}
		}
	}
}

func TestExpiredSessionDoesNotBlockFreshLogin(t *testing.T) {
	store := newMemStore()
	d := quietDispatcher()
	called := false
	d.Register("Session/login", func(ctx context.Context, _ json.RawMessage) (any, error) {
		_, ok := SessionFromContext(ctx)
		require.False(t, ok)
		called = true
		return struct{}{}, nil
	})
	router := NewRouter(RouterDeps{
		Dispatcher:    d,
		RPCSessionMW:  OptionalSessionMiddleware(newSvc(store)),
		CSRFMW:        CSRFMiddleware(),
		OriginCheckMW: OriginCheckWithSameOrigin(nil),
	})
	req := httptest.NewRequest(http.MethodPost, "https://webmail.example/api/rpc", strings.NewReader(`{"method_calls":[["Session/login",{},"0"]]}`))
	req.AddCookie(&http.Cookie{Name: CookieSession, Value: newTestSession().ID.String()})
	req.Header.Set("Origin", "https://webmail.example")
	resp := httptest.NewRecorder()
	router.ServeHTTP(resp, req)
	require.Equal(t, http.StatusOK, resp.Code)
	require.True(t, called)
}
