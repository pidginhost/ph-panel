// Package metrics holds the webmail-process Prometheus collectors
// for the composer-index pipeline. Registration happens against the
// shared `pkg/metrics.Registry` so a single /metrics endpoint
// surfaces both the HTTP middleware counters and these
// composer-index gauges.
//
// Phase 6.1 C5 ships:
//
//   - webmail_composer_index_lag_seconds{kind, node_id, account_id}
//   - webmail_composer_index_last_seq{kind, node_id, account_id}
//   - webmail_index_tailer_cursor_lag_seconds{holder}
//   - webmail_composer_index_drops_total{reason}
//   - webmail_agent_snapshot_pulls_total{kind, outcome}
//
// The 30-second sweep + LRU eviction described in the Phase 6.1
// spec is left for the pipeline lifecycle wiring; this package owns
// the registered collectors and the recorder functions that wiring
// calls.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"

	pkgmetrics "github.com/pidginhost/ph-panel/pkg/metrics"
)

const (
	DropReasonAccountNotFound  = "account_not_found"
	DropReasonMetadataInvalid  = "metadata_malformed"
	DropReasonNodeIDMismatch   = "node_id_mismatch"
	DropReasonUnsupportedKind  = "unsupported_resync_kind"
	DropReasonTailerDecodeFail = "tailer_decode_failed"
)

// composerIndexLagSeconds reports the per-(kind, node_id, account_id)
// backlog age the consumer last observed. Zero means caught up; a
// non-zero value is wall-clock seconds between now and the oldest
// unapplied event's occurred_at.
var composerIndexLagSeconds = prometheus.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "webmail_composer_index_lag_seconds",
		Help: "Backlog age in seconds of the per-(kind, node_id, account_id) composer index. 0 when caught up.",
	},
	[]string{"kind", "node_id", "account_id"},
)

// composerIndexLastSeq reports the current last_seq value the
// consumer committed for the tuple. Sampled on Apply.
var composerIndexLastSeq = prometheus.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "webmail_composer_index_last_seq",
		Help: "Current last_seq value for the per-(kind, node_id, account_id) composer index row.",
	},
	[]string{"kind", "node_id", "account_id"},
)

// tailerCursorLagSeconds reports the wall-clock seconds between now
// and the received_at of the next webmail-prefixed node_events row
// after the global cursor, or zero when no row is pending. Catches
// a stuck tailer before per-mailbox lag can be sampled.
var tailerCursorLagSeconds = prometheus.NewGaugeVec(
	prometheus.GaugeOpts{
		Name: "webmail_index_tailer_cursor_lag_seconds",
		Help: "Seconds between now and the oldest unprocessed webmail node_events row after the cursor.",
	},
	[]string{"holder"},
)

// composerIndexDropsTotal counts permanent classification drops in
// the consumer and the tailer.
var composerIndexDropsTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "webmail_composer_index_drops_total",
		Help: "Permanent classification drops in the composer index pipeline, by reason.",
	},
	[]string{"reason"},
)

// agentSnapshotPullsTotal counts snapshotter pulls by kind +
// outcome. Outcome is "ok" / "stream_error" / "apply_error".
var agentSnapshotPullsTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "webmail_agent_snapshot_pulls_total",
		Help: "Snapshot pulls executed by the panel webmail snapshotter, by kind + outcome.",
	},
	[]string{"kind", "outcome"},
)

func init() {
	pkgmetrics.Registry.MustRegister(
		composerIndexLagSeconds,
		composerIndexLastSeq,
		tailerCursorLagSeconds,
		composerIndexDropsTotal,
		agentSnapshotPullsTotal,
	)
}

// RecordComposerIndexLag samples the per-tuple lag value.
func RecordComposerIndexLag(kind, nodeID, accountID string, seconds float64) {
	composerIndexLagSeconds.WithLabelValues(kind, nodeID, accountID).Set(seconds)
}

// RecordComposerIndexLastSeq samples the per-tuple last_seq cursor.
func RecordComposerIndexLastSeq(kind, nodeID, accountID string, seq float64) {
	composerIndexLastSeq.WithLabelValues(kind, nodeID, accountID).Set(seq)
}

// RecordTailerCursorLag samples the global tailer cursor lag.
func RecordTailerCursorLag(holder string, seconds float64) {
	tailerCursorLagSeconds.WithLabelValues(holder).Set(seconds)
}

// IncDrop increments the permanent-drop counter for the supplied
// reason. The reason value should be one of the package-level
// `DropReason*` constants; an unknown value goes through but the
// caller is encouraged to extend the constants table.
func IncDrop(reason string) {
	composerIndexDropsTotal.WithLabelValues(reason).Inc()
}

// IncSnapshotPull records one snapshotter pull outcome.
func IncSnapshotPull(kind, outcome string) {
	agentSnapshotPullsTotal.WithLabelValues(kind, outcome).Inc()
}
