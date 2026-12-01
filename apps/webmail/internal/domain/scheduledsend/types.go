// Package scheduledsend owns the panel-side send-later queue. A
// Scheduled row holds the AES-256-GCM ciphertext of the panel-built
// MIME envelope + recipient list; the Worker claims one due row at a
// time via SELECT ... FOR UPDATE SKIP LOCKED, dispatches via the
// existing SMTP submission path, and stamps the final state on the
// row. Transient SMTP failures retry with exponential backoff
// (base 30 s, cap 30 min) until send_after_at + 24h; past that
// cutoff the row turns `delivery_error` and no further attempts run.

package scheduledsend

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Status enumerates the rows the worker walks through. Matches the
// migration's CHECK constraint.
type Status string

const (
	StatusScheduled     Status = "scheduled"
	StatusDispatching   Status = "dispatching"
	StatusDispatched    Status = "dispatched"
	StatusCancelled     Status = "cancelled"
	StatusDeliveryError Status = "delivery_error"
)

// IsValid reports whether s is one of the allowlist values.
func (s Status) IsValid() bool {
	switch s {
	case StatusScheduled, StatusDispatching, StatusDispatched, StatusCancelled, StatusDeliveryError:
		return true
	}
	return false
}

// Scheduled is one webmail_scheduled_send row.
type Scheduled struct {
	ID                     uuid.UUID
	EmailAccountID         uuid.UUID
	IdentityID             *uuid.UUID
	IdempotencyKey         string
	MIMEBodyCiphertext     []byte
	RcptEnvelopeCiphertext []byte
	CryptoOptions          map[string]any
	SendAfterAt            time.Time
	Status                 Status
	LockedAt               *time.Time
	DispatchedAt           *time.Time
	LastAttemptAt          *time.Time
	Attempts               int
	LastErrorCode          string
	CreatedAt              time.Time
}

// ScheduledWire is the SPA-facing shape for Email/listScheduled.
type ScheduledWire struct {
	ID             uuid.UUID  `json:"id"`
	IdentityID     *uuid.UUID `json:"identity_id,omitempty"`
	IdempotencyKey string     `json:"idempotency_key"`
	SendAfterAt    time.Time  `json:"send_after_at"`
	Status         Status     `json:"status"`
	Attempts       int        `json:"attempts"`
	LastErrorCode  string     `json:"last_error_code,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	DispatchedAt   *time.Time `json:"dispatched_at,omitempty"`
}

// Sentinel errors. Callers test with errors.Is.
var (
	ErrNotFound           = errors.New("scheduledsend: not found")
	ErrAlreadyExists      = errors.New("scheduledsend: idempotency_key already on file")
	ErrAlreadyDispatching = errors.New("scheduledsend: row is already dispatching")
	ErrAlreadyDispatched  = errors.New("scheduledsend: row is already dispatched")
	ErrStaleClaim         = errors.New("scheduledsend: dispatch claim is stale")
	ErrSendAfterTooSoon   = errors.New("scheduledsend: send_after_at must be >= 60 seconds from now")
	ErrSendAfterTooFar    = errors.New("scheduledsend: send_after_at must be <= 365 days from now")
	ErrInvalidStatus      = errors.New("scheduledsend: invalid status value")
	ErrInvalidAccountID   = errors.New("scheduledsend: invalid account id")
)
