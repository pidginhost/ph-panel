package models

import (
	"time"

	"github.com/google/uuid"
)

// BootstrapToken is one row of bootstrap_tokens. The plaintext token value
// lives only in memory on the panel that minted it and inside the admin's
// clipboard — the database holds sha256(token).
type BootstrapToken struct {
	ID         uuid.UUID
	NodeID     uuid.UUID
	TokenHash  []byte
	ExpiresAt  time.Time
	ConsumedAt *time.Time
	CreatedAt  time.Time
}
