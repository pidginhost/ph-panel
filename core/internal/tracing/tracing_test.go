package tracing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
)

func TestSetupDisabledWhenEndpointEmpty(t *testing.T) {
	shutdown, enabled, err := Setup(context.Background(), Config{ServiceName: "phpanel-core"})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	if enabled {
		t.Fatal("Setup enabled tracing with empty endpoint")
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown returned error: %v", err)
	}
}

func TestSetupEnabledWithEndpoint(t *testing.T) {
	previousProvider := otel.GetTracerProvider()
	previousPropagator := otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
	})

	for _, endpoint := range []string{"127.0.0.1:4317", "http://127.0.0.1:4317"} {
		t.Run(endpoint, func(t *testing.T) {
			shutdown, enabled, err := Setup(context.Background(), Config{Endpoint: endpoint, Insecure: true})
			if err != nil {
				t.Fatalf("Setup returned error: %v", err)
			}
			if !enabled {
				t.Fatal("Setup did not enable tracing with an endpoint")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := shutdown(ctx); err != nil {
				t.Fatalf("shutdown returned error: %v", err)
			}
		})
	}
}

func TestHTTPMiddlewarePreservesRequest(t *testing.T) {
	handler := HTTPMiddleware("phpanel-core", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context() == nil {
			t.Fatal("request context is nil")
		}
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
}
