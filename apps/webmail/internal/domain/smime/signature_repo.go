// signature_repo.go owns the webmail_signature_record table. Every
// verifier run upserts one row per
// (email_account_id, mailbox, uidvalidity, uid, signature_sha256), so
// re-fetching a message does not pile up rows and the stored badge
// always reflects the newest verification.

package smime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// SignatureRepo persists SignatureRecord rows.
type SignatureRepo struct{ pool *pgxpool.Pool }

// NewSignatureRepo binds the repo to a pgx pool.
func NewSignatureRepo(pool *pgxpool.Pool) *SignatureRepo { return &SignatureRepo{pool: pool} }

// Create upserts one signature record. A record for the same
// (email_account_id, mailbox, uidvalidity, uid, signature_sha256)
// takes the new verdict: verification runs on every fetch, and a
// verdict stored under older rules (or before a signer certificate
// expired) must not outlive the check that replaced it. Delayed writes
// cannot replace a newer check. The returned record is the stored verdict.
func (r *SignatureRepo) Create(ctx context.Context, in SignatureRecord) (SignatureRecord, error) {
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	if in.VerifiedAt.IsZero() {
		in.VerifiedAt = time.Now().UTC()
	}
	if in.Status == "" {
		return SignatureRecord{}, errors.New("smime: signature record status is required")
	}
	if in.ReasonCode == "" {
		return SignatureRecord{}, errors.New("smime: signature record reason_code is required")
	}
	if len(in.SignatureSHA256) != 32 {
		return SignatureRecord{}, errors.New("smime: signature_sha256 must be 32 bytes")
	}
	var (
		gotID      uuid.UUID
		verifiedAt time.Time
	)
	err := r.pool.QueryRow(ctx, `
INSERT INTO webmail_signature_record (
    id, email_account_id, mailbox, uidvalidity, uid,
    rfc5322_message_id, signer_email, signer_subject, issuer,
    signer_fingerprint_sha256, signature_sha256,
    status, reason_code, verified_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
ON CONFLICT (email_account_id, mailbox, uidvalidity, uid, signature_sha256)
DO UPDATE SET
    rfc5322_message_id        = EXCLUDED.rfc5322_message_id,
    signer_email              = EXCLUDED.signer_email,
    signer_subject            = EXCLUDED.signer_subject,
    issuer                    = EXCLUDED.issuer,
    signer_fingerprint_sha256 = EXCLUDED.signer_fingerprint_sha256,
    status                    = EXCLUDED.status,
    reason_code               = EXCLUDED.reason_code,
    verified_at               = EXCLUDED.verified_at
WHERE EXCLUDED.verified_at >= webmail_signature_record.verified_at
RETURNING id, verified_at`,
		in.ID, in.EmailAccountID, in.Mailbox, in.UIDValidity, in.UID,
		nullableString(in.RFC5322MessageID), nullableString(in.SignerEmail), nullableString(in.SignerSubject), nullableString(in.Issuer),
		in.SignerFingerprintSHA256, in.SignatureSHA256,
		string(in.Status), in.ReasonCode, in.VerifiedAt,
	).Scan(&gotID, &verifiedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// The conditional upsert locked a newer row without changing it.
		// Read that exact signature in a fresh statement: a CTE fallback
		// could miss a row inserted concurrently after its snapshot began.
		stored, err := scanSignatureRecord(r.pool.QueryRow(ctx, `SELECT `+signatureRecordColumns+`
  FROM webmail_signature_record
 WHERE email_account_id = $1 AND mailbox = $2 AND uidvalidity = $3
   AND uid = $4 AND signature_sha256 = $5`,
			in.EmailAccountID, in.Mailbox, in.UIDValidity, in.UID, in.SignatureSHA256))
		if err != nil {
			return SignatureRecord{}, fmt.Errorf("smime: read newer signature record: %w", err)
		}
		return stored, nil
	}
	if err != nil {
		return SignatureRecord{}, fmt.Errorf("smime: insert signature record: %w", err)
	}
	in.ID = gotID
	in.VerifiedAt = verifiedAt
	return in, nil
}

// Lookup returns the newest signature record for one (mailbox,
// uidvalidity, uid). The SPA renders the badge from this row; the
// (account, mailbox, uidvalidity, uid, signature_sha256) unique index
// allows multiple rows if a message body re-fetch produces a fresh
// signature_sha256 (rare), so we sort newest-first and return one.
// Returns (zero, false, nil) when no row exists.
func (r *SignatureRepo) Lookup(ctx context.Context, accountID uuid.UUID, mailbox string, uidvalidity, uid uint32) (SignatureRecord, bool, error) {
	row := r.pool.QueryRow(ctx, `SELECT `+signatureRecordColumns+`
  FROM webmail_signature_record
 WHERE email_account_id = $1
   AND mailbox = $2
   AND uidvalidity = $3
   AND uid = $4
 ORDER BY verified_at DESC
 LIMIT 1`, accountID, mailbox, uidvalidity, uid)
	rec, err := scanSignatureRecord(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SignatureRecord{}, false, nil
		}
		return SignatureRecord{}, false, fmt.Errorf("smime: lookup signature record: %w", err)
	}
	return rec, true, nil
}

// List returns every signature record for one mailbox, newest-
// verified first. The SPA renders this as the Receipts tag's source
// of truth (matched + unmatched are both included; the caller
// filters).
func (r *SignatureRepo) List(ctx context.Context, accountID uuid.UUID) ([]SignatureRecord, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+signatureRecordColumns+`
  FROM webmail_signature_record
 WHERE email_account_id = $1
 ORDER BY verified_at DESC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("smime: list signature records: %w", err)
	}
	defer rows.Close()
	var out []SignatureRecord
	for rows.Next() {
		rec, err := scanSignatureRecord(rows)
		if err != nil {
			return nil, fmt.Errorf("smime: scan signature record: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("smime: iterate signature records: %w", err)
	}
	return out, nil
}

const signatureRecordColumns = `id, email_account_id, mailbox, uidvalidity, uid,
       COALESCE(rfc5322_message_id, ''),
       COALESCE(signer_email, ''), COALESCE(signer_subject, ''),
       COALESCE(issuer, ''),
       signer_fingerprint_sha256, signature_sha256,
       status, reason_code, verified_at`

func scanSignatureRecord(row pgx.Row) (SignatureRecord, error) {
	var rec SignatureRecord
	err := row.Scan(
		&rec.ID, &rec.EmailAccountID, &rec.Mailbox, &rec.UIDValidity, &rec.UID,
		&rec.RFC5322MessageID, &rec.SignerEmail, &rec.SignerSubject, &rec.Issuer,
		&rec.SignerFingerprintSHA256, &rec.SignatureSHA256,
		&rec.Status, &rec.ReasonCode, &rec.VerifiedAt,
	)
	return rec, err
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
