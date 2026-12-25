// Package metrics holds the reusable Prometheus instrumentation
// shared by core, the standalone apps (webmail, db-manager, etc.),
// and the agent-side runtime. The panel-process-specific collectors
// (DB pool gauges, agent-push counter) stay in
// `core/internal/metrics`; this package owns the registry, the
// /metrics handler, and the chi-aware HTTP middleware so multiple
// processes can serve identical metrics shapes on their own
// /metrics endpoints.
//
// Exported metrics:
//
//   - phpanel_http_requests_total{route, method, status}
//   - phpanel_http_request_duration_seconds{route, method}
//
// Convention: cumulative counters are total-suffixed; histograms
// carry _seconds. Stable label names — Grafana boards reference
// them, so renames break dashboards.
package metrics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Registry is the process-wide Prometheus registry. Importers that
// need to register additional collectors call
// `metrics.Registry.MustRegister(...)`. We do not use the default
// registry so test runs don't accumulate metrics across t.Run
// iterations.
var Registry = prometheus.NewRegistry()

var (
	httpRequests = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "phpanel_http_requests_total",
			Help: "Total HTTP requests served by the process, partitioned by chi route pattern, method, and status.",
		},
		[]string{"route", "method", "status"},
	)
	httpDuration = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "phpanel_http_request_duration_seconds",
			Help:    "HTTP request handler latency. Buckets favour sub-second median; the 5s bucket catches long round-trips.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
		},
		[]string{"route", "method"},
	)
)

func init() {
	Registry.MustRegister(
		httpRequests, httpDuration,
		// Standard go runtime + process metrics. Without these
		// operators have to juggle two scrape configs to see
		// HTTP latency alongside GC pauses on one board.
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
}

// Handler returns the http.Handler for the /metrics endpoint.
// Mount with `http.NewServeMux().Handle("/metrics", metrics.Handler())`.
func Handler() http.Handler {
	return promhttp.HandlerFor(Registry, promhttp.HandlerOpts{
		EnableOpenMetrics: true,
	})
}

// HTTPMiddleware wraps a chi router so every request bumps the
// counters + records latency. Uses chi.RouteContext to pick up the
// matched pattern instead of the raw URL path — otherwise every
// "/api/admin/nodes/<uuid>" hit becomes a fresh label and blows up
// cardinality.
func HTTPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)

		// chi.RoutePattern is the parametrised pattern (e.g.
		// "/api/admin/nodes/{id}"); using r.URL.Path would emit
		// one label per UUID and blow up cardinality.
		//
		// chi v5's default 404 short-circuits middlewares, so
		// unmatched routes never reach this code path. The
		// "_unmatched" fallback below is defensive: if a future
		// caller wraps this middleware around a non-chi handler
		// or a chi subrouter without a NotFound handler, we
		// still get a single label rather than a cardinality
		// fountain.
		route := "_unmatched"
		if rc := chi.RouteContext(r.Context()); rc != nil && rc.RoutePattern() != "" {
			route = rc.RoutePattern()
		}
		method := methodLabel(r.Method)
		status := ww.Status()
		if status == 0 {
			status = http.StatusOK
		}
		httpRequests.WithLabelValues(route, method, strconv.Itoa(status)).Inc()
		httpDuration.WithLabelValues(route, method).Observe(time.Since(start).Seconds())
	})
}

// methodLabel keeps a client from creating a series per made-up method. The
// last four are the DAV verbs webmail routes.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace,
		"PROPFIND", "REPORT", "MKCOL", "MKCALENDAR":
		return method
	}
	return "other"
}
