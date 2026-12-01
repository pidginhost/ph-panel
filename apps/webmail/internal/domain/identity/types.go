// Package identity owns webmail "From" identities: display name, the From
// address, optional Reply-To, and HTML/text signatures. Each row is scoped
// to one email_accounts.id and one row per mailbox may carry is_default=true
// (enforced by the partial unique index webmail_identity_one_default_idx).
package identity

import (
	"time"

	"github.com/google/uuid"
)

// Identity is the in-memory shape of a webmail_identity row.
type Identity struct {
	ID             uuid.UUID
	EmailAccountID uuid.UUID
	OwnerEmail     string
	DisplayName    string
	FromEmail      string
	ReplyTo        string
	SignatureHTML  string
	SignatureText  string
	IsDefault      bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Patch is a sparse update payload. Nil fields are left untouched.
type Patch struct {
	DisplayName   *string
	FromEmail     *string
	ReplyTo       *string
	SignatureHTML *string
	SignatureText *string
	IsDefault     *bool
}
