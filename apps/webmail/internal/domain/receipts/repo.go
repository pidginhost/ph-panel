package receipts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type receiptsDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Repo persists webmail_receipt_request + webmail_message_receipt
// rows + drives the matcher.
type Repo struct{ db receiptsDB }

// NewRepo binds a Repo to a pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{db: pool} }

// --- receipt_request rows ----------------------------------------------

// RequestCreate inserts one expectation row at send time.
func (r *Repo) RequestCreate(ctx context.Context, in ReceiptRequest) (ReceiptRequest, error) {
	if in.EmailAccountID == uuid.Nil {
		return ReceiptRequest{}, ErrInvalidAccountID
	}
	originatingID, err := requireOriginatingID(in.OriginatingMessageID)
	if err != nil {
		return ReceiptRequest{}, err
	}
	in.OriginatingMessageID = originatingID
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now().UTC()
	}
	if in.SentAt.IsZero() {
		in.SentAt = in.CreatedAt
	}
	rawTo, err := marshalRequestedTo(in.RequestedTo)
	if err != nil {
		return ReceiptRequest{}, fmt.Errorf("receipts: encode requested_to: %w", err)
	}
	row := r.db.QueryRow(ctx, `
INSERT INTO webmail_receipt_request (
    id, email_account_id, identity_id, originating_message_id,
    requested_to, sent_at, created_at
) VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7)
ON CONFLICT (email_account_id, originating_message_id) DO NOTHING
RETURNING id, email_account_id, identity_id,
          originating_message_id, requested_to, sent_at, created_at`,
		in.ID, in.EmailAccountID, in.IdentityID, in.OriginatingMessageID,
		rawTo, in.SentAt, in.CreatedAt,
	)
	out, err := scanReceiptRequest(row)
	if errors.Is(err, pgx.ErrNoRows) {
		// Duplicate request - return the existing row.
		row := r.db.QueryRow(ctx, `
SELECT id, email_account_id, identity_id,
       originating_message_id, requested_to, sent_at, created_at
  FROM webmail_receipt_request
 WHERE email_account_id = $1 AND originating_message_id = $2`,
			in.EmailAccountID, in.OriginatingMessageID)
		out, scanErr := scanReceiptRequest(row)
		if scanErr != nil {
			return ReceiptRequest{}, fmt.Errorf("receipts: select existing request: %w", scanErr)
		}
		return out, nil
	}
	if err != nil {
		return ReceiptRequest{}, fmt.Errorf("receipts: insert request: %w", err)
	}
	return out, nil
}

// LookupRequest returns the expectation row for an account + message
// id, or false when no row exists.
func (r *Repo) LookupRequest(ctx context.Context, accountID uuid.UUID, originatingID string) (ReceiptRequest, bool, error) {
	if accountID == uuid.Nil {
		return ReceiptRequest{}, false, ErrInvalidAccountID
	}
	originatingID, err := requireOriginatingID(originatingID)
	if err != nil {
		return ReceiptRequest{}, false, err
	}
	row := r.db.QueryRow(ctx, `
SELECT id, email_account_id, identity_id,
       originating_message_id, requested_to, sent_at, created_at
  FROM webmail_receipt_request
 WHERE email_account_id = $1
   AND originating_message_id = $2`, accountID, originatingID)
	req, err := scanReceiptRequest(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ReceiptRequest{}, false, nil
		}
		return ReceiptRequest{}, false, fmt.Errorf("receipts: lookup request: %w", err)
	}
	return req, true, nil
}

// --- message_receipt rows ----------------------------------------------

// ReceiptCreate inserts one inbound MDN row. The unique
// (email_account_id, reporting_message_id) partial index makes a
// second insert with the same reporting id a no-op.
func (r *Repo) ReceiptCreate(ctx context.Context, in MessageReceipt) (MessageReceipt, error) {
	if in.EmailAccountID == uuid.Nil {
		return MessageReceipt{}, ErrInvalidAccountID
	}
	originatingID, err := requireOriginatingID(in.OriginatingMessageID)
	if err != nil {
		return MessageReceipt{}, err
	}
	in.OriginatingMessageID = originatingID
	in.ReportingMessageID = normalizeMessageID(in.ReportingMessageID)
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	if in.ReceivedAt.IsZero() {
		in.ReceivedAt = time.Now().UTC()
	}
	if in.ReceiptStatus == "" {
		in.ReceiptStatus = StatusUnknown
	}
	if !in.ReceiptStatus.IsValid() {
		return MessageReceipt{}, ErrInvalidStatus
	}
	row := r.db.QueryRow(ctx, `
INSERT INTO webmail_message_receipt (
    id, email_account_id, originating_message_id, reporting_message_id,
    reporting_from, final_recipient, receipt_status, matched, received_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (email_account_id, reporting_message_id)
   WHERE reporting_message_id IS NOT NULL
   DO UPDATE SET matched = webmail_message_receipt.matched
RETURNING id, email_account_id, originating_message_id,
          COALESCE(reporting_message_id, ''), reporting_from,
          COALESCE(final_recipient, ''), receipt_status, matched, received_at`,
		in.ID, in.EmailAccountID, in.OriginatingMessageID, nullableString(in.ReportingMessageID),
		in.ReportingFrom, nullableString(in.FinalRecipient), string(in.ReceiptStatus), in.Matched, in.ReceivedAt,
	)
	out, err := scanMessageReceipt(row)
	if err != nil {
		return MessageReceipt{}, fmt.Errorf("receipts: insert receipt: %w", err)
	}
	return out, nil
}

// ListReceipts returns every MessageReceipt row for one mailbox,
// newest first.
func (r *Repo) ListReceipts(ctx context.Context, accountID uuid.UUID) ([]MessageReceipt, error) {
	if accountID == uuid.Nil {
		return nil, ErrInvalidAccountID
	}
	rows, err := r.db.Query(ctx, `
SELECT id, email_account_id, originating_message_id,
       COALESCE(reporting_message_id, ''), reporting_from,
       COALESCE(final_recipient, ''), receipt_status, matched, received_at
  FROM webmail_message_receipt
 WHERE email_account_id = $1
 ORDER BY received_at DESC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("receipts: list receipts: %w", err)
	}
	defer rows.Close()
	var out []MessageReceipt
	for rows.Next() {
		rec, err := scanMessageReceipt(rows)
		if err != nil {
			return nil, fmt.Errorf("receipts: scan receipt: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("receipts: iterate receipts: %w", err)
	}
	return out, nil
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func scanReceiptRequest(row interface{ Scan(dest ...any) error }) (ReceiptRequest, error) {
	var (
		req        ReceiptRequest
		identityID *uuid.UUID
		raw        []byte
	)
	if err := row.Scan(&req.ID, &req.EmailAccountID, &identityID, &req.OriginatingMessageID, &raw, &req.SentAt, &req.CreatedAt); err != nil {
		return ReceiptRequest{}, err
	}
	req.IdentityID = identityID
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req.RequestedTo); err != nil {
			return ReceiptRequest{}, fmt.Errorf("receipts: decode requested_to: %w", err)
		}
	}
	return req, nil
}

func scanMessageReceipt(row interface{ Scan(dest ...any) error }) (MessageReceipt, error) {
	var (
		rec       MessageReceipt
		statusStr string
	)
	if err := row.Scan(&rec.ID, &rec.EmailAccountID, &rec.OriginatingMessageID,
		&rec.ReportingMessageID, &rec.ReportingFrom, &rec.FinalRecipient,
		&statusStr, &rec.Matched, &rec.ReceivedAt); err != nil {
		return MessageReceipt{}, err
	}
	rec.OriginatingMessageID = normalizeMessageID(rec.OriginatingMessageID)
	rec.ReportingMessageID = normalizeMessageID(rec.ReportingMessageID)
	rec.ReceiptStatus = Status(statusStr)
	return rec, nil
}

func marshalRequestedTo(in []string) (string, error) {
	if len(in) == 0 {
		return "[]", nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func requireOriginatingID(id string) (string, error) {
	id = normalizeMessageID(id)
	if strings.TrimSpace(id) == "" {
		return "", ErrMissingOriginatingID
	}
	return id, nil
}
