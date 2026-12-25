package metrics_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/pidginhost/ph-panel/pkg/metrics"
)

// TestHTTPMiddleware_RoutePattern verifies the middleware labels
// requests by chi's RoutePattern (parametrised). Emitting the raw
// URL path would be a cardinality bomb.
func TestHTTPMiddleware_RoutePattern(t *testing.T) {
	r := chi.NewRouter()
	r.Use(metrics.HTTPMiddleware)
	r.Get("/api/admin/nodes/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	for _, id := range []string{"abc", "def", "ghi"} {
		req := httptest.NewRequest(http.MethodGet, "/api/admin/nodes/"+id, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d", rec.Code)
		}
	}

	body := scrape(t)
	want := `phpanel_http_requests_total{method="GET",route="/api/admin/nodes/{id}",status="200"}`
	if !strings.Contains(body, want) {
		t.Fatalf("expected %q in metrics, got:\n%s", want, body)
	}
	for _, id := range []string{"abc", "def", "ghi"} {
		if strings.Contains(body, `route="/api/admin/nodes/`+id+`"`) {
			t.Fatalf("raw URL path leaked into route label for %q:\n%s", id, body)
		}
	}
}

// TestHTTPMiddleware_UnmatchedFallback exercises the defensive
// branch where a request lands in the middleware without a chi
// RouteContext — wrapping the middleware around a vanilla
// http.Handler is the realistic shape. The chi router doesn't
// trigger this branch in production, but the fallback exists so a
// future non-chi caller doesn't get cardinality blow-up.
func TestHTTPMiddleware_UnmatchedFallback(t *testing.T) {
	wrapped := metrics.HTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	req := httptest.NewRequest(http.MethodGet, "/anywhere", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d", rec.Code)
	}
	body := scrape(t)
	if !strings.Contains(body, `route="_unmatched"`) {
		t.Errorf("expected _unmatched label, got:\n%s", body)
	}
}

func TestHTTPMiddleware_StatusFromHandler(t *testing.T) {
	r := chi.NewRouter()
	r.Use(metrics.HTTPMiddleware)
	r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	body := scrape(t)
	if !strings.Contains(body, `status="503"`) {
		t.Errorf("expected status=503 label, got:\n%s", body)
	}
}

func TestHTTPMiddleware_RecordsFirstHeaderStatus(t *testing.T) {
	r := chi.NewRouter()
	r.Use(metrics.HTTPMiddleware)
	r.Post("/double-header", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	req := httptest.NewRequest(http.MethodPost, "/double-header", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d", rec.Code)
	}

	body := scrape(t)
	if !strings.Contains(body, `phpanel_http_requests_total{method="POST",route="/double-header",status="201"}`) {
		t.Errorf("expected first status=201 label, got:\n%s", body)
	}
	if strings.Contains(body, `route="/double-header",status="503"`) {
		t.Errorf("recorded ignored second status header:\n%s", body)
	}
}

func TestHTTPMiddleware_PreservesFlusher(t *testing.T) {
	wrapped := metrics.HTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("wrapped response writer does not expose http.Flusher")
			return
		}
		w.WriteHeader(http.StatusAccepted)
		flusher.Flush()
	}))

	req := httptest.NewRequest(http.MethodGet, "/stream", nil)
	rec := httptest.NewRecorder()
	wrapped.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status=%d", rec.Code)
	}
	if !rec.Flushed {
		t.Fatal("expected underlying recorder to be flushed")
	}
}

func scrape(t *testing.T) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status=%d body=%s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// Clients choose the method, so anything outside the standard set must share
// one series.
func TestHTTPMiddleware_UnknownMethodsShareOneLabel(t *testing.T) {
	r := chi.NewRouter()
	r.Use(metrics.HTTPMiddleware)
	r.Get("/method-label", func(http.ResponseWriter, *http.Request) {})
	for _, method := range []string{http.MethodGet, "PROPFIND", "MADEUP1", "MADEUP2", "get"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/method-label", nil))
	}

	body := scrape(t)
	for _, leaked := range []string{"MADEUP1", "MADEUP2", "get"} {
		if strings.Contains(body, `method="`+leaked+`"`) {
			t.Errorf("client-chosen method %q became a label", leaked)
		}
	}
	for _, want := range []string{`method="GET",route="/method-label"`, `method="PROPFIND"`, `method="other"`} {
		if !strings.Contains(body, want) {
			t.Errorf("expected %s in metrics, got:\n%s", want, body)
		}
	}
}
