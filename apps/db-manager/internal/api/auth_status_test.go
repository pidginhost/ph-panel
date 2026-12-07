package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/db-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

const upstreamDetail = "upstream-detail-7f3a"

// newAgentSessionRouter mounts the app routes behind the cookie session
// middleware with one agent-backed session whose panel answers every call
// with status.
func newAgentSessionRouter(t *testing.T, status int) (http.Handler, string) {
	t.Helper()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":"token expired `+upstreamDetail+`"}`)
	}))
	t.Cleanup(panel.Close)

	a, err := adapter.NewAgentAdapter(panel.URL, "expired-token", "")
	require.NoError(t, err)
	store := appsdk.NewStore[adapter.DatabaseAdapter]()
	t.Cleanup(store.Close)
	sid := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")

	router := chi.NewRouter()
	router.Route("/api", func(r chi.Router) {
		r.Use(appsdk.CookieSessionMiddleware(store, "db-manager"))
		mountRoutes(r)
	})
	return router, sid
}

// The panel access token baked into an agent session expires long before the
// app session. The SPA relaunches only on 401, so an upstream rejection must
// surface as 401 with a generic body, never as 500 with the upstream text.
func TestDatabaseHandlersMapPanelUnauthorizedToSessionExpired(t *testing.T) {
	router, sid := newAgentSessionRouter(t, http.StatusUnauthorized)

	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/api/databases", ""},
		{http.MethodGet, "/api/databases/shop/tables", ""},
		{http.MethodGet, "/api/databases/shop/views", ""},
		{http.MethodGet, "/api/databases/shop/slow-queries", ""},
		{http.MethodPost, "/api/databases/shop/tables", `{"name":"t","columns":[{"name":"id","data_type":"INT"}]}`},
		{http.MethodPut, "/api/databases/shop/tables/orders", `{"changes":[{"type":"drop_column","old_name":"note"}]}`},
		{http.MethodDelete, "/api/databases/shop/tables/orders", ""},
		{http.MethodGet, "/api/databases/shop/tables/orders/columns", ""},
		{http.MethodGet, "/api/databases/shop/tables/orders/indexes", ""},
		{http.MethodGet, "/api/databases/shop/tables/orders/ddl", ""},
		{http.MethodPost, "/api/databases/shop/tables/orders/data", `{}`},
		{http.MethodPut, "/api/databases/shop/tables/orders/rows", `{"primary_key":{"id":1},"changes":{"note":"x"}}`},
		{http.MethodPost, "/api/databases/shop/tables/orders/rows", `{"note":"x"}`},
		{http.MethodDelete, "/api/databases/shop/tables/orders/rows", `{"primary_keys":[{"id":1}]}`},
		{http.MethodGet, "/api/databases/shop/tables/orders/export/csv", ""},
		{http.MethodGet, "/api/databases/shop/tables/orders/export/sql", ""},
		{http.MethodPost, "/api/query/shop", `{"sql":"SELECT 1"}`},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
			req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("db-manager"), Value: sid})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, map[string]string{"error": "session_expired"}, body)
			assert.NotContains(t, rec.Body.String(), upstreamDetail)
		})
	}
}

func TestWriteAdapterErrorMapsPanelUnauthorizedTo401(t *testing.T) {
	rec := httptest.NewRecorder()
	writeAdapterError(rec, adapter.ErrPanelUnauthorized)
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.JSONEq(t, `{"error":"session_expired"}`, rec.Body.String())
}

func TestDatabaseHandlersKeepOtherUpstreamFailuresInternal(t *testing.T) {
	router, sid := newAgentSessionRouter(t, http.StatusInternalServerError)

	req := httptest.NewRequest(http.MethodGet, "/api/databases", nil)
	req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("db-manager"), Value: sid})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}
