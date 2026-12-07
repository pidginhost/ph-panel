package metrics_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/metrics"
	pkgmetrics "github.com/pidginhost/ph-panel/pkg/metrics"
)

// TestAgentPushCounter verifies the panel-only counter publishes
// through the shared registry served by pkg/metrics.Handler so a
// single /metrics endpoint covers both packages.
func TestAgentPushCounter(t *testing.T) {
	metrics.AgentPush("CREATE", "ok")
	metrics.AgentPush("CREATE", "rejected")
	body := scrape(t)
	for _, want := range []string{
		`phpanel_agent_push_total{change_type="CREATE",outcome="ok"}`,
		`phpanel_agent_push_total{change_type="CREATE",outcome="rejected"}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in metrics:\n%s", want, body)
		}
	}
}

func scrape(t *testing.T) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	pkgmetrics.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status=%d body=%s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}
