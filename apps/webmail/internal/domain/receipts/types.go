// Package receipts owns the return-receipt pipeline: pending
// expectations + parsed inbound MDNs + match logic. webmail_receipt_request
// stores "I asked for a read receipt"; webmail_message_receipt stores
// "an MDN arrived". The matcher links the two through
// Original-Message-ID; unmatched rows persist so the SPA can render
// spoof detection.

package receipts

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// ReceiptRequest is one webmail_receipt_request row.
type ReceiptRequest struct {
	ID                   uuid.UUID
	EmailAccountID       uuid.UUID
	IdentityID           *uuid.UUID
	OriginatingMessageID string
	RequestedTo          []string
	SentAt               time.Time
	CreatedAt            time.Time
}

// Status enumerates the allowed disposition values in
// webmail_message_receipt.receipt_status.
type Status string

const (
	StatusDisplayed  Status = "displayed"
	StatusDeleted    Status = "deleted"
	StatusDispatched Status = "dispatched"
	StatusProcessed  Status = "processed"
	StatusFailed     Status = "failed"
	StatusDenied     Status = "denied"
	StatusUnknown    Status = "unknown"
)

// IsValid reports whether s is one of the allowlist values.
func (s Status) IsValid() bool {
	switch s {
	case StatusDisplayed, StatusDeleted, StatusDispatched, StatusProcessed, StatusFailed, StatusDenied, StatusUnknown:
		return true
	}
	return false
}

// MessageReceipt is one webmail_message_receipt row. The matcher
// flips Matched=true after linking to a ReceiptRequest; unmatched
// rows persist so spoof detection can render them.
type MessageReceipt struct {
	ID                   uuid.UUID
	EmailAccountID       uuid.UUID
	OriginatingMessageID string
	ReportingMessageID   string
	ReportingFrom        string
	FinalRecipient       string
	ReceiptStatus        Status
	Matched              bool
	ReceivedAt           time.Time
}

// Wire is the SPA-facing receipt row.
type Wire struct {
	ID                   uuid.UUID `json:"id"`
	OriginatingMessageID string    `json:"originating_message_id"`
	ReportingMessageID   string    `json:"reporting_message_id,omitempty"`
	ReportingFrom        string    `json:"reporting_from"`
	FinalRecipient       string    `json:"final_recipient,omitempty"`
	ReceiptStatus        Status    `json:"receipt_status"`
	Matched              bool      `json:"matched"`
	ReceivedAt           time.Time `json:"received_at"`
}

// Sentinel errors. Callers test with errors.Is.
var (
	ErrNotFound             = errors.New("receipts: not found")
	ErrMalformedMDN         = errors.New("receipts: malformed multipart/report")
	ErrNotMDN               = errors.New("receipts: not an MDN (no report-type=disposition-notification)")
	ErrMissingOriginatingID = errors.New("receipts: MDN missing Original-Message-ID")
	ErrInvalidAccountID     = errors.New("receipts: invalid account id")
	ErrInvalidStatus        = errors.New("receipts: invalid receipt status")
)
