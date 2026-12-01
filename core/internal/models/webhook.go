package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// WebhookMaxEndpoints caps the event webhooks one account can register, and
// the panel-wide set separately. Every event fans out to each matching
// endpoint, so the cap bounds that fan-out.
const WebhookMaxEndpoints = 10

type WebhookEndpoint struct {
	ID         uuid.UUID  `json:"id"`
	AccountID  *uuid.UUID `json:"account_id,omitempty"`
	CreatedBy  *uuid.UUID `json:"created_by,omitempty"`
	Name       string     `json:"name"`
	URL        string     `json:"url"`
	Secret     string     `json:"-"`
	SecretSet  bool       `json:"secret_set"`
	EventTypes []string   `json:"event_types"`
	Enabled    bool       `json:"enabled"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
}

type WebhookDelivery struct {
	ID             uuid.UUID       `json:"id"`
	EndpointID     uuid.UUID       `json:"endpoint_id"`
	EventType      string          `json:"event_type"`
	ScopeAccountID *uuid.UUID      `json:"scope_account_id,omitempty"`
	Payload        json.RawMessage `json:"payload"`
	Status         string          `json:"status"`
	Attempts       int             `json:"attempts"`
	HTTPStatus     *int            `json:"http_status,omitempty"`
	Error          string          `json:"error"`
	DeliveredAt    *time.Time      `json:"delivered_at,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}
