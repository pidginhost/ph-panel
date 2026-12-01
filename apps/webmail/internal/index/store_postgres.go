package index

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore is the production Store backed by pgxpool. Wired in C3
// (cmd/server) once the composer reads the index in agent locality.
//
// Locking: each WithSeqLock call begins a transaction and runs
//
//	INSERT INTO webmail_index_seq (..., last_seq=0)
//	ON CONFLICT (node_id, account_id, kind) DO NOTHING
//	SELECT last_seq FROM webmail_index_seq
//	  WHERE (node_id, account_id, kind) = (...)
//	  FOR UPDATE
//
// to materialise the row if missing and hold the row lock for the
// duration of the apply. The seq row stays locked until commit, which
// serialises concurrent applies for the same (node, account, kind)
// triple against future C2 snapshot-pull writes.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore returns a PGStore wrapping the supplied pool.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

// WithSeqLock implements the Store interface.
func (s *PGStore) WithSeqLock(ctx context.Context, key SeqKey, fn func(tx SeqTx, lastSeq int64) (SeqDecision, error)) error {
	if s == nil || s.pool == nil {
		return errors.New("index: PGStore not initialised")
	}
	if key.NodeID == uuid.Nil || key.AccountID == uuid.Nil {
		return errors.New("index: SeqKey requires node_id and account_id")
	}
	if !validKind(key.Kind) {
		return fmt.Errorf("index: unknown seq kind %q", key.Kind)
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("index: begin tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(ctx)
		}
	}()

	// Materialise the seq row if missing. ON CONFLICT DO NOTHING
	// keeps the path idempotent under concurrent first-time inserts
	// for the same tuple from C2.
	if _, err := tx.Exec(ctx, `
		INSERT INTO webmail_index_seq (node_id, account_id, kind, last_seq, last_applied_at)
		VALUES ($1, $2, $3, 0, now())
		ON CONFLICT (node_id, account_id, kind) DO NOTHING`,
		key.NodeID, key.AccountID, string(key.Kind),
	); err != nil {
		return fmt.Errorf("index: ensure seq row: %w", err)
	}

	var lastSeq int64
	if err := tx.QueryRow(ctx, `
		SELECT last_seq
		  FROM webmail_index_seq
		 WHERE node_id = $1 AND account_id = $2 AND kind = $3
		 FOR UPDATE`,
		key.NodeID, key.AccountID, string(key.Kind),
	).Scan(&lastSeq); err != nil {
		return fmt.Errorf("index: lock seq row: %w", err)
	}

	handle := &pgSeqTx{tx: tx, accountID: key.AccountID, kind: key.Kind}
	decision, err := fn(handle, lastSeq)
	if err != nil {
		return err
	}
	if decision.Skip {
		// Nothing to write. Roll back so any future caller that
		// returns Skip after staging writes still gets the Store
		// contract: unchanged transaction state.
		if err := tx.Rollback(ctx); err != nil {
			return fmt.Errorf("index: rollback skip: %w", err)
		}
		committed = true
		return nil
	}

	if decision.ResyncRequested && decision.ResyncCleared {
		return fmt.Errorf("index: SeqDecision cannot both request and clear resync")
	}
	switch {
	case decision.NewSeq > 0 && decision.ResyncRequested:
		if _, err := tx.Exec(ctx, `
			UPDATE webmail_index_seq
			   SET last_seq = $4,
			       last_applied_at = $5,
			       resync_requested_at = $5
			 WHERE node_id = $1 AND account_id = $2 AND kind = $3`,
			key.NodeID, key.AccountID, string(key.Kind),
			decision.NewSeq, decision.AppliedTimestamp,
		); err != nil {
			return fmt.Errorf("index: advance seq + resync: %w", err)
		}
	case decision.NewSeq > 0 && decision.ResyncCleared:
		if _, err := tx.Exec(ctx, `
			UPDATE webmail_index_seq
			   SET last_seq = $4,
			       last_applied_at = $5,
			       resync_requested_at = NULL
			 WHERE node_id = $1 AND account_id = $2 AND kind = $3`,
			key.NodeID, key.AccountID, string(key.Kind),
			decision.NewSeq, decision.AppliedTimestamp,
		); err != nil {
			return fmt.Errorf("index: advance seq + clear resync: %w", err)
		}
	case decision.NewSeq > 0:
		if _, err := tx.Exec(ctx, `
			UPDATE webmail_index_seq
			   SET last_seq = $4,
			       last_applied_at = $5
			 WHERE node_id = $1 AND account_id = $2 AND kind = $3`,
			key.NodeID, key.AccountID, string(key.Kind),
			decision.NewSeq, decision.AppliedTimestamp,
		); err != nil {
			return fmt.Errorf("index: advance seq: %w", err)
		}
	case decision.ResyncRequested:
		if _, err := tx.Exec(ctx, `
			UPDATE webmail_index_seq
			   SET resync_requested_at = $4
			 WHERE node_id = $1 AND account_id = $2 AND kind = $3`,
			key.NodeID, key.AccountID, string(key.Kind),
			decision.AppliedTimestamp,
		); err != nil {
			return fmt.Errorf("index: mark resync: %w", err)
		}
	case decision.ResyncCleared:
		if _, err := tx.Exec(ctx, `
			UPDATE webmail_index_seq
			   SET resync_requested_at = NULL
			 WHERE node_id = $1 AND account_id = $2 AND kind = $3`,
			key.NodeID, key.AccountID, string(key.Kind),
		); err != nil {
			return fmt.Errorf("index: clear resync: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("index: commit: %w", err)
	}
	committed = true
	return nil
}

// ListPendingResync returns every webmail_index_seq row with a
// non-null resync_requested_at, oldest request first. The snapshot
// puller iterates the result and runs one snapshot per row, clearing
// the column under WithSeqLock once every record commits.
func (s *PGStore) ListPendingResync(ctx context.Context) ([]PendingResync, error) {
	if s == nil || s.pool == nil {
		return nil, errors.New("index: PGStore not initialised")
	}
	rows, err := s.pool.Query(ctx, `
		SELECT node_id, account_id, kind, last_seq, resync_requested_at
		  FROM webmail_index_seq
		 WHERE resync_requested_at IS NOT NULL
		 ORDER BY resync_requested_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("index: list pending resync: %w", err)
	}
	defer rows.Close()

	var out []PendingResync
	for rows.Next() {
		var (
			row     PendingResync
			kindStr string
		)
		if err := rows.Scan(&row.NodeID, &row.AccountID, &kindStr, &row.LastSeq, &row.ResyncRequestedAt); err != nil {
			return nil, fmt.Errorf("index: scan pending resync: %w", err)
		}
		row.Kind = EventKind(kindStr)
		if !validKind(row.Kind) {
			// Filter out unknown kinds rather than fail the whole
			// list — DB CHECK keeps the column constrained, but a
			// schema drift should not stall the poller.
			continue
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("index: iterate pending resync: %w", err)
	}
	return out, nil
}

func validKind(k EventKind) bool {
	switch k {
	case KindContact, KindAddressbook, KindRecipient, KindDraft:
		return true
	default:
		return false
	}
}

// pgSeqTx is the per-transaction SeqTx the PGStore hands to the
// caller's fn. Writes go straight through the transaction; commit
// happens in the outer WithSeqLock once fn returns.
type pgSeqTx struct {
	tx        pgx.Tx
	accountID uuid.UUID
	kind      EventKind
}

func (h *pgSeqTx) ClearContacts(ctx context.Context, accountID uuid.UUID) error {
	if accountID != h.accountID || h.kind != KindAddressbook {
		return fmt.Errorf("index: contact clear outside locked tuple")
	}
	_, err := h.tx.Exec(ctx, `
		DELETE FROM webmail_contact_index
		 WHERE account_id = $1`,
		accountID,
	)
	if err != nil {
		return fmt.Errorf("index: clear contacts: %w", err)
	}
	return nil
}

func (h *pgSeqTx) UpsertContact(ctx context.Context, row ContactRow) error {
	if row.AccountID != h.accountID {
		return fmt.Errorf("index: contact write outside locked account")
	}
	if h.kind != KindAddressbook {
		return fmt.Errorf("index: contact write under wrong kind lock %q", h.kind)
	}
	emails, err := encodeEmailsLower(row.EmailsLower)
	if err != nil {
		return fmt.Errorf("index: marshal emails_lower: %w", err)
	}
	if _, err := h.tx.Exec(ctx, `
		DELETE FROM webmail_contact_index
		 WHERE account_id = $1
		   AND addressbook_slug = $2
		   AND (resource_name = $3 OR uid = $4)`,
		row.AccountID, row.AddressbookSlug, row.ResourceName, row.UID,
	); err != nil {
		return fmt.Errorf("index: replace contact: %w", err)
	}
	_, err = h.tx.Exec(ctx, `
		INSERT INTO webmail_contact_index
			(account_id, addressbook_slug, resource_name, uid, etag,
			 formatted_name, primary_email, emails_lower, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9)`,
		row.AccountID, row.AddressbookSlug, row.ResourceName, row.UID,
		row.ETag, row.FormattedName, row.PrimaryEmail, emails,
		row.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("index: upsert contact: %w", err)
	}
	return nil
}

func encodeEmailsLower(values []string) (string, error) {
	if values == nil {
		values = []string{}
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (h *pgSeqTx) DeleteContact(ctx context.Context, key ContactKey) error {
	if key.AccountID != h.accountID || h.kind != KindAddressbook {
		return fmt.Errorf("index: contact delete outside locked tuple")
	}
	_, err := h.tx.Exec(ctx, `
		DELETE FROM webmail_contact_index
		 WHERE account_id = $1
		   AND addressbook_slug = $2
		   AND (($3 <> '' AND resource_name = $3) OR ($4 <> '' AND uid = $4))`,
		key.AccountID, key.AddressbookSlug, key.ResourceName, key.UID,
	)
	if err != nil {
		return fmt.Errorf("index: delete contact: %w", err)
	}
	return nil
}

func (h *pgSeqTx) DeleteAddressbook(ctx context.Context, key AddressbookKey) error {
	if key.AccountID != h.accountID || h.kind != KindAddressbook {
		return fmt.Errorf("index: addressbook delete outside locked tuple")
	}
	_, err := h.tx.Exec(ctx, `
		DELETE FROM webmail_contact_index
		 WHERE account_id = $1 AND addressbook_slug = $2`,
		key.AccountID, key.AddressbookSlug,
	)
	if err != nil {
		return fmt.Errorf("index: delete addressbook: %w", err)
	}
	return nil
}

func (h *pgSeqTx) ClearRecipients(ctx context.Context, accountID uuid.UUID) error {
	if accountID != h.accountID || h.kind != KindRecipient {
		return fmt.Errorf("index: recipient clear outside locked tuple")
	}
	_, err := h.tx.Exec(ctx, `
		DELETE FROM webmail_recipient_index
		 WHERE account_id = $1`,
		accountID,
	)
	if err != nil {
		return fmt.Errorf("index: clear recipients: %w", err)
	}
	return nil
}

func (h *pgSeqTx) UpsertRecipient(ctx context.Context, row RecipientRow) error {
	if row.AccountID != h.accountID || h.kind != KindRecipient {
		return fmt.Errorf("index: recipient write outside locked tuple")
	}
	_, err := h.tx.Exec(ctx, `
		INSERT INTO webmail_recipient_index
			(account_id, email_lower, display_name, hit_count, last_seen_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (account_id, email_lower) DO UPDATE
		   SET display_name = EXCLUDED.display_name,
		       hit_count = EXCLUDED.hit_count,
		       last_seen_at = EXCLUDED.last_seen_at`,
		row.AccountID, row.EmailLower, row.DisplayName, row.HitCount, row.LastSeenAt,
	)
	if err != nil {
		return fmt.Errorf("index: upsert recipient: %w", err)
	}
	return nil
}

// ApplyDraftChanged UPSERTs one webmail_draft_index row. The
// migration's CHECK constraints (revision shape, non-negative
// attachment_count, lowercase-hex hashes, hash count equal to
// attachment_count) are duplicated on the consumer side so a malformed
// event surfaces as a permanent payload drop instead of a transaction
// abort that strands the seq cursor.
func (h *pgSeqTx) ApplyDraftChanged(ctx context.Context, row DraftRow) error {
	if row.AccountID != h.accountID || h.kind != KindDraft {
		return fmt.Errorf("index: draft write outside locked tuple")
	}
	hashes, err := encodeDraftHashes(row.AttachmentHashes)
	if err != nil {
		return fmt.Errorf("index: marshal draft hashes: %w", err)
	}
	if _, err := h.tx.Exec(ctx, `
		INSERT INTO webmail_draft_index
			(account_id, draft_id, revision, subject, to_preview, cc_preview,
			 updated_at, attachment_count, attachment_hashes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb)
		ON CONFLICT (account_id, draft_id) DO UPDATE
		   SET revision = EXCLUDED.revision,
		       subject = EXCLUDED.subject,
		       to_preview = EXCLUDED.to_preview,
		       cc_preview = EXCLUDED.cc_preview,
		       updated_at = EXCLUDED.updated_at,
		       attachment_count = EXCLUDED.attachment_count,
		       attachment_hashes = EXCLUDED.attachment_hashes`,
		row.AccountID, row.DraftID, row.Revision,
		row.Subject, row.ToPreview, row.CcPreview,
		row.UpdatedAt, row.AttachmentCount, hashes,
	); err != nil {
		return fmt.Errorf("index: upsert draft: %w", err)
	}
	return nil
}

// ApplyDraftDeleted removes one row by natural key. Missing rows are
// silently absorbed so a duplicate webmail.draft.deleted (e.g. the
// agent's retry queue replaying a flushed event) does not surface as
// a transaction error.
func (h *pgSeqTx) ApplyDraftDeleted(ctx context.Context, key DraftKey) error {
	if key.AccountID != h.accountID || h.kind != KindDraft {
		return fmt.Errorf("index: draft delete outside locked tuple")
	}
	if _, err := h.tx.Exec(ctx, `
		DELETE FROM webmail_draft_index
		 WHERE account_id = $1 AND draft_id = $2`,
		key.AccountID, key.DraftID,
	); err != nil {
		return fmt.Errorf("index: delete draft: %w", err)
	}
	return nil
}

func encodeDraftHashes(values []string) (string, error) {
	if values == nil {
		values = []string{}
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
