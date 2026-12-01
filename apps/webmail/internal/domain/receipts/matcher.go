// Matcher links inbound MDNs to outbound receipt expectations.
// Matching requires (same mailbox, Original-Message-Id in the
// account's receipt_request set). Unmatched MDNs persist with
// Matched=false so the SPA can render the spoof-detection list; they
// never raise a "read receipt" indicator on the original message.

package receipts

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
)

// Matcher combines the parser + repo: parses MDN bytes, looks up an
// expectation, persists the resulting MessageReceipt with the
// correct Matched flag.
type Matcher struct{ repo *Repo }

// NewMatcher binds a Matcher to repo.
func NewMatcher(repo *Repo) (*Matcher, error) {
	if repo == nil {
		return nil, errors.New("receipts: matcher requires a repo")
	}
	return &Matcher{repo: repo}, nil
}

// Match parses the supplied MDN body and persists the resulting row.
// Returns the persisted MessageReceipt. Non-MDN bodies and malformed
// MDNs return ErrNotMDN / ErrMalformedMDN without writing.
func (m *Matcher) Match(ctx context.Context, accountID uuid.UUID, raw []byte) (MessageReceipt, error) {
	if accountID == uuid.Nil {
		return MessageReceipt{}, ErrInvalidAccountID
	}
	parsed, err := Parse(raw)
	if err != nil {
		return MessageReceipt{}, err
	}
	originatingID := strings.TrimSpace(parsed.OriginatingMessageID)
	if originatingID == "" {
		return MessageReceipt{}, ErrMissingOriginatingID
	}
	_, matched, err := m.repo.LookupRequest(ctx, accountID, originatingID)
	if err != nil {
		return MessageReceipt{}, err
	}
	row := MessageReceipt{
		EmailAccountID:       accountID,
		OriginatingMessageID: originatingID,
		ReportingMessageID:   parsed.ReportingMessageID,
		ReportingFrom:        parsed.ReportingFrom,
		FinalRecipient:       parsed.FinalRecipient,
		ReceiptStatus:        parsed.Status,
		Matched:              matched,
	}
	return m.repo.ReceiptCreate(ctx, row)
}

// ToWire projects a MessageReceipt to the SPA shape.
func (m MessageReceipt) ToWire() Wire {
	return Wire{
		ID:                   m.ID,
		OriginatingMessageID: m.OriginatingMessageID,
		ReportingMessageID:   m.ReportingMessageID,
		ReportingFrom:        m.ReportingFrom,
		FinalRecipient:       m.FinalRecipient,
		ReceiptStatus:        m.ReceiptStatus,
		Matched:              m.Matched,
		ReceivedAt:           m.ReceivedAt,
	}
}
