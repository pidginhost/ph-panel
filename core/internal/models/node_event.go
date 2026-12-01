package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Event severity vocabulary. Matches the strings the agent sends on
// the wire — keep these constants in sync with
// phpanel-server-agent/api/proto/panel/v1/control.proto.
const (
	EventSeverityInfo  = "info"
	EventSeverityWarn  = "warn"
	EventSeverityError = "error"
)

// NodeEvent is a single runtime observation the agent reported via
// ControlService.ReportEvents. Append-only: never mutated after insert.
// (node_id, event_id) is unique so retries of an agent batch are
// idempotent at the database level.
//
// Metadata is JSONB; callers marshal/unmarshal at the edges and keep
// this struct ignorant of individual keys.
type NodeEvent struct {
	ID           uuid.UUID       `json:"id"`
	NodeID       uuid.UUID       `json:"node_id"`
	EventID      string          `json:"event_id"`
	EventType    string          `json:"event_type"`
	Severity     string          `json:"severity"`
	ResourceType string          `json:"resource_type"`
	ResourceID   string          `json:"resource_id"`
	Message      string          `json:"message"`
	Metadata     json.RawMessage `json:"metadata"`
	OccurredAt   time.Time       `json:"occurred_at"`
	ReceivedAt   time.Time       `json:"received_at"`

	// ResolvedAt is set by orphan-resolution actions (adopt / delete).
	// nil for un-actioned rows and for non-orphan event types.
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
}
