package models

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

type ServiceClient struct {
	ID                  uuid.UUID `json:"id"`
	ResellerID          uuid.UUID `json:"reseller_id"`
	Name                string    `json:"name"`
	PlanID              uuid.UUID `json:"plan_id"`
	Paused              bool      `json:"paused"`
	RemovalsPerHour     int       `json:"removals_per_hour"`
	SiteRemovalsPerHour int       `json:"site_removals_per_hour"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// ServiceCredential contains only metadata safe to show after issuance.
type ServiceCredential struct {
	ID           uuid.UUID      `json:"id"`
	ClientID     uuid.UUID      `json:"client_id"`
	LastFour     string         `json:"last_four"`
	AllowedCIDRs pq.StringArray `json:"allowed_cidrs"`
	ExpiresAt    *time.Time     `json:"expires_at"`
	RevokedAt    *time.Time     `json:"revoked_at"`
	LastUsedAt   *time.Time     `json:"last_used_at"`
	CreatedAt    time.Time      `json:"created_at"`
}
