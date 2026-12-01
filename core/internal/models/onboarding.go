package models

import (
	"time"

	"github.com/google/uuid"
)

type AccountOnboardingState struct {
	AccountID   uuid.UUID  `json:"account_id"`
	SkippedAt   *time.Time `json:"skipped_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}
