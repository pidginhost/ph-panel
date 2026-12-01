package models

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type APIToken struct {
	ID        uuid.UUID      `json:"id"`
	UserID    uuid.UUID      `json:"user_id"`
	Name      string         `json:"name"`
	TokenHash string         `json:"-"`
	Scopes    pq.StringArray `json:"scopes"`
	// AllowedIPs is a CIDR allowlist. Empty means "any origin"; a
	// non-empty list rejects any request whose RemoteAddr falls
	// outside every range. Single-host entries are written as /32
	// (v4) or /128 (v6) — the handler normalises bare IPs before
	// persisting so operators can paste "1.2.3.4" without thinking
	// about masks.
	AllowedIPs pq.StringArray `json:"allowed_ips"`
	LastUsedAt *time.Time     `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time     `json:"expires_at,omitempty"`
	// RotatedAt marks the most recent /rotate call. NULL on brand-new
	// tokens; set to NOW() on each rotation so the UI can show "last
	// rotated" next to "created_at".
	RotatedAt *time.Time `json:"rotated_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}
