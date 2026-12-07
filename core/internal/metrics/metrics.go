// Package metrics holds the panel-process-specific Prometheus
// collectors: DB pool gauges and the agent-push counter. The
// reusable registry + /metrics handler + chi HTTP middleware live in
// `pkg/metrics`; this package registers its panel-only collectors
// with `pkg/metrics.Registry` so a single endpoint serves both.
//
// Exported metrics owned by this package:
//
//   - phpanel_db_pool_open / phpanel_db_pool_in_use / phpanel_db_pool_wait_total
//   - phpanel_agent_push_total{change_type, outcome}
//
// Stable label names — Grafana boards reference them, so renames
// break dashboards.
package metrics

import (
	"context"
	"database/sql"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	pkgmetrics "github.com/pidginhost/ph-panel/pkg/metrics"
)

var (
	dbPoolOpen = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "phpanel_db_pool_open",
		Help: "Total connections in the database pool (idle + in-use).",
	})
	dbPoolInUse = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "phpanel_db_pool_in_use",
		Help: "Database connections currently checked out by handlers.",
	})
	dbPoolWaitCount = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "phpanel_db_pool_wait_total",
		Help: "Cumulative count of handlers that had to wait for a free DB connection.",
	})

	agentPush = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "phpanel_agent_push_total",
			Help: "ApplyChange pushes from the panel to agents, by change type and outcome.",
		},
		[]string{"change_type", "outcome"},
	)
)

func init() {
	pkgmetrics.Registry.MustRegister(
		dbPoolOpen, dbPoolInUse, dbPoolWaitCount,
		agentPush,
	)
}

// StartDBPoolPoller updates the DB pool gauges on a 15s tick.
// Closes when ctx is cancelled.
func StartDBPoolPoller(ctx context.Context, db *sql.DB) {
	if db == nil {
		return
	}
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		var lastWait int64
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				st := db.Stats()
				dbPoolOpen.Set(float64(st.OpenConnections))
				dbPoolInUse.Set(float64(st.InUse))
				if delta := st.WaitCount - lastWait; delta > 0 {
					dbPoolWaitCount.Add(float64(delta))
					lastWait = st.WaitCount
				}
			}
		}
	}()
}

// AgentPush records an outbound ApplyChange. Called from the
// agent_push_hooks dispatcher; outcome is "ok" / "rejected" /
// "failed" so a Grafana board can split rejection rate (handler
// chose to refuse) from network failure rate (couldn't reach the
// agent at all).
func AgentPush(changeType, outcome string) {
	agentPush.WithLabelValues(changeType, outcome).Inc()
}
