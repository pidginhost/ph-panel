package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/dns-manager/internal/adapter"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

const upstreamDetail = "upstream-detail-7f3a"

// newPanelSessionRouter mounts the app routes behind the cookie session
// middleware with one panel-provider session whose panel answers every call
// with status.
func newPanelSessionRouter(t *testing.T, status int) (http.Handler, string) {
	t.Helper()
	return panelSessionWithResponse(t, status, `{"error":"token expired `+upstreamDetail+`"}`)
}

func panelSessionWithResponse(t *testing.T, status int, body string) (http.Handler, string) {
	t.Helper()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(panel.Close)

	a, err := adapter.NewPanelAdapter(adapter.PanelConfig{PanelURL: panel.URL, APIToken: "expired-token"})
	if err != nil {
		t.Fatalf("NewPanelAdapter: %v", err)
	}
	store := appsdk.NewStore[adapter.DNSAdapter]()
	t.Cleanup(store.Close)
	sid := store.CreateWithPanelURLAndCSRF(a, "", "csrf-token")

	router := chi.NewRouter()
	router.Route("/api", func(r chi.Router) {
		r.Use(appsdk.CookieSessionMiddleware(store, "dns-manager"))
		mountRoutes(r)
	})
	return router, sid
}

func TestDNSImportPreservesPanelRefusal(t *testing.T) {
	router, sid := panelSessionWithResponse(t, http.StatusUnprocessableEntity,
		`{"error":"no_importable_records","data":{"skipped":[]}}`)
	req := httptest.NewRequest(http.MethodPost, "/api/zones/zone-1/import", strings.NewReader(`{"bind_data":"; comment"}`))
	req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("dns-manager"), Value: sid})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":"no_importable_records"}`, rec.Body.String())
}

// The panel access token in a DNS launch token expires long before the app
// session. The SPA relaunches only on 401, so a rejection must surface as 401
// with a generic body, never as 500 with the upstream text.
func TestDNSHandlersMapPanelUnauthorizedToSessionExpired(t *testing.T) {
	router, sid := newPanelSessionRouter(t, http.StatusUnauthorized)
	record := `{"type":"A","name":"www","content":"192.0.2.10","ttl":300}`

	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/api/zones", ""},
		{http.MethodGet, "/api/zones/zone-1", ""},
		{http.MethodGet, "/api/zones/zone-1/records", ""},
		{http.MethodPost, "/api/zones/zone-1/records", record},
		{http.MethodPut, "/api/zones/zone-1/records/rec-1", record},
		{http.MethodDelete, "/api/zones/zone-1/records/rec-1", ""},
		{http.MethodGet, "/api/zones/zone-1/export", ""},
		{http.MethodPost, "/api/zones/zone-1/import", `{"bind_data":"www 300 IN A 192.0.2.10"}`},
		{http.MethodPost, "/api/zones/zone-1/import/preview", `{"bind_data":"www 300 IN A 192.0.2.10"}`},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.target, strings.NewReader(tc.body))
			req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("dns-manager"), Value: sid})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusUnauthorized, rec.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode body %q: %v", rec.Body.String(), err)
			}
			if len(body) != 1 || body["error"] != "session_expired" {
				t.Fatalf("body = %v, want only error=session_expired", body)
			}
			if strings.Contains(rec.Body.String(), upstreamDetail) {
				t.Fatalf("body leaks upstream text: %s", rec.Body.String())
			}
		})
	}
}

func TestWriteAdapterErrorMapsPanelUnauthorizedTo401(t *testing.T) {
	for _, write := range []func(http.ResponseWriter, error){writeAdapterError, writeRecordError} {
		rec := httptest.NewRecorder()
		write(rec, adapter.ErrPanelUnauthorized)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
		}
	}
}

func TestDNSHandlersKeepOtherPanelFailuresInternal(t *testing.T) {
	router, sid := newPanelSessionRouter(t, http.StatusInternalServerError)

	req := httptest.NewRequest(http.MethodGet, "/api/zones", nil)
	req.AddCookie(&http.Cookie{Name: appsdk.SessionCookieName("dns-manager"), Value: sid})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusInternalServerError, rec.Body.String())
	}
}
