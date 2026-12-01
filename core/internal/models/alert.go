package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Alert severity vocabulary. Subset of EventSeverity* — only `warn` and
// `error` are valid for alerts. `info` events do not produce alerts.
const (
	AlertSeverityWarn  = "warn"
	AlertSeverityError = "error"
)

// Alert state used in delivery payloads. The `alerts` table itself does
// not store this directly — `firing` is implied by `resolved_at IS NULL`,
// `resolved` by `resolved_at IS NOT NULL`. The string is materialised when
// the notifier builds a payload or the API returns a row to the UI.
const (
	AlertStateFiring   = "firing"
	AlertStateResolved = "resolved"
)

// Channel kinds. Only `webhook` is wired in v1; the column constraint
// admits exactly this value. SMTP arrives in a follow-up migration that
// widens the CHECK and reuses the same encrypted-config layout.
const (
	AlertChannelKindWebhook = "webhook"
)

// Alert is one row of `alerts`. The (rule, scope_key) pair is unique;
// re-firing after resolution promotes the row by clearing resolved_at
// rather than inserting a new row.
//
// NodeID is nullable in the DB because some future rule may not be
// node-scoped (e.g. a panel-side cert expiring is technically scoped to
// the panel itself, not a node). For the v1 rule set every alert
// carries a non-nil node_id.
type Alert struct {
	ID             uuid.UUID       `json:"id"`
	Rule           string          `json:"rule"`
	ScopeKey       string          `json:"scope_key"`
	NodeID         *uuid.UUID      `json:"node_id,omitempty"`
	Severity       string          `json:"severity"`
	Message        string          `json:"message"`
	Metadata       json.RawMessage `json:"metadata"`
	FirstFiredAt   time.Time       `json:"first_fired_at"`
	LastFiredAt    time.Time       `json:"last_fired_at"`
	ResolvedAt     *time.Time      `json:"resolved_at,omitempty"`
	SilencedReason *string         `json:"silenced_reason,omitempty"`
	LastNotifiedAt *time.Time      `json:"last_notified_at,omitempty"`
	NotifyCount    int             `json:"notify_count"`
}

// State returns the wire-level state string the API and webhook payload
// expose. Silenced rows surface as resolved with `silenced_reason` set —
// downstream consumers do not need a third state.
func (a *Alert) State() string {
	if a.ResolvedAt != nil {
		return AlertStateResolved
	}
	return AlertStateFiring
}

// AlertChannel is one delivery target. Config holds the decrypted
// plaintext after the repo layer has unwrapped config_enc. The repo
// never persists Config directly — only its encrypted form.
type AlertChannel struct {
	ID          uuid.UUID
	Name        string
	Kind        string
	Config      json.RawMessage
	Enabled     bool
	MinSeverity string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// AlertDelivery is one row of `alert_deliveries`. Append-only; rows are
// inserted by the notifier and never updated.
type AlertDelivery struct {
	ID          int64
	AlertID     uuid.UUID
	ChannelID   uuid.UUID
	State       string // 'firing' | 'resolved'
	DeliveredAt time.Time
	Status      string // 'sent' | 'failed'
	HTTPStatus  *int
	Error       *string
}
