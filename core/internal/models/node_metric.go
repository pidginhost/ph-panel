package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Metric types the agent reports on the event channel but that are
// telemetry rather than operator-relevant events. They are stored in
// node_metrics, not node_events, so the admin Events feed stays a list
// of things worth reading and telemetry can carry its own retention.
const (
	MetricTypeMailQueue    = "mail_queue_metrics"
	MetricTypeRspamd       = "rspamd_metrics"
	MetricTypeMailQueueMsg = "mail_queue_message"
)

// NodeMetric is one periodic sample from a node. EventID is the stable
// agent outbox identity used to deduplicate retries. MetricKey is empty
// for host-level samples and carries the object id for per-object ones
// (a Postfix queue id).
type NodeMetric struct {
	ID         int64           `json:"id"`
	NodeID     uuid.UUID       `json:"node_id"`
	EventID    string          `json:"event_id"`
	MetricType string          `json:"metric_type"`
	MetricKey  string          `json:"metric_key"`
	SampledAt  time.Time       `json:"sampled_at"`
	ReceivedAt time.Time       `json:"received_at"`
	Metadata   json.RawMessage `json:"metadata"`
}

// IsMetricEventType reports whether an agent event type is telemetry
// that belongs in node_metrics.
func IsMetricEventType(eventType string) bool {
	switch eventType {
	case MetricTypeMailQueue, MetricTypeRspamd, MetricTypeMailQueueMsg:
		return true
	}
	return false
}
