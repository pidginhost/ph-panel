// migrate_webmail_kinds.go implements the per-kind import handlers
// driven by `phpanelctl migrate-webmail-tenant` (Phase 7-B2). Each
// handler reads legacy panel rows for one ledger kind, ships them
// through the mTLS-only AgentWebmailImportService, and upserts the
// matching `webmail_migration_ledger` row to status=complete. Kinds
// backed by panel projection tables also queue a
// `webmail.dav.resync_required` event on `node_events` so the panel's
// webmail index consumer pulls the agent's authoritative snapshot
// instead of replaying a burst of synthetic live events.
//
// Resume semantics: when the ledger row for a kind is already
// `complete`, the handler short-circuits without re-reading the
// legacy table. When the row is `running` or `failed` the handler
// re-reads from scratch and lets the agent's idempotency primitives
// (matching ETag / hit_count >= cap) noop the rows it already wrote
// in a prior attempt.

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/ca"
	"github.com/pidginhost/phpanel/core/internal/config"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// migrateAgentClient is the narrow surface the migrator needs from the
// agent's mTLS-only AgentWebmailImportService. Defined as an interface
// so unit tests inject an in-memory stub instead of dialing a real
// agent.
type migrateAgentClient interface {
	CreateAddressBook(ctx context.Context, req *agentv1.CreateAddressBookRequest, opts ...grpc.CallOption) (*agentv1.CreateAddressBookResponse, error)
	PutContact(ctx context.Context, req *agentv1.PutContactRequest, opts ...grpc.CallOption) (*agentv1.PutContactResponse, error)
	AppendRecipientHistory(ctx context.Context, req *agentv1.AppendRecipientHistoryRequest, opts ...grpc.CallOption) (*agentv1.AppendRecipientHistoryResponse, error)
	CreateCalendar(ctx context.Context, req *agentv1.CreateCalendarRequest, opts ...grpc.CallOption) (*agentv1.CreateCalendarResponse, error)
	PutEvent(ctx context.Context, req *agentv1.PutEventRequest, opts ...grpc.CallOption) (*agentv1.PutEventResponse, error)
	ImportUploadBlob(ctx context.Context, opts ...grpc.CallOption) (agentv1.AgentWebmailImportService_ImportUploadBlobClient, error)
	ImportDraft(ctx context.Context, req *agentv1.ImportDraftRequest, opts ...grpc.CallOption) (*agentv1.ImportDraftResponse, error)
}

// blobChunkSize is the gRPC chunk size for ImportUploadBlob streaming.
// 64 KiB keeps every chunk well under the gRPC 4 MiB frame cap while
// keeping per-blob round-trips bounded for the largest 50 MiB blobs.
const blobChunkSize = 64 * 1024

// isLowercaseHex64 returns true if s is exactly 64 lowercase hex
// characters. Used to validate webmail_upload.sha256 before the
// migrator joins it into a filesystem path.
func isLowercaseHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

// recipientBatchSize caps the rows shipped per
// AppendRecipientHistory call. The agent processes them under a single
// flock + aggregate scan; batching too large would block runtime SMTP
// submissions on the same mailbox longer than necessary. 200 mirrors
// the snapshot streaming chunk size and keeps the gRPC frame well
// under the 4 MiB default.
const recipientBatchSize = 200

// applyAddressbookKind imports webmail_addressbook rows.
func applyAddressbookKind(ctx context.Context, database migrateDB, agent migrateAgentClient, mb migrateTarget, ledger map[string]migrationLedgerRow, stdout io.Writer) error {
	const kind = "addressbook"
	if isLedgerComplete(ledger, kind) {
		_, _ = fmt.Fprintf(stdout, "  %-12s ledger=complete (skip)\n", kind)
		return nil
	}
	if err := markLedgerRunning(ctx, database, mb, kind); err != nil {
		return fmt.Errorf("ledger running %s: %w", kind, err)
	}
	rows, err := readAddressbookRows(ctx, database, mb.id)
	if err != nil {
		return markLedgerFailed(ctx, database, mb, kind, "read", err)
	}
	for _, r := range rows {
		req := &agentv1.CreateAddressBookRequest{
			TenantId:       mb.accountID.String(),
			MailboxAddress: mb.mailbox,
			Slug:           r.slug,
			DisplayName:    r.name,
			Description:    r.description,
		}
		if _, err := agent.CreateAddressBook(ctx, req); err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "create", err)
		}
	}
	if err := emitResyncEvent(ctx, database, mb, "addressbook"); err != nil {
		return fmt.Errorf("emit resync %s: %w", kind, err)
	}
	if err := markLedgerComplete(ctx, database, mb, kind, int64(len(rows))); err != nil {
		return fmt.Errorf("ledger complete %s: %w", kind, err)
	}
	_, _ = fmt.Fprintf(stdout, "  %-12s wrote=%d (ledger=complete)\n", kind, len(rows))
	return nil
}

// applyContactKind imports webmail_contact rows. The raw vCard bytes
// in webmail_contact.raw_vcard ship verbatim to the agent; the
// derived columns (formatted_name, primary_email) are only used for
// the panel-side index and the agent rebuilds them on snapshot.
func applyContactKind(ctx context.Context, database migrateDB, agent migrateAgentClient, mb migrateTarget, ledger map[string]migrationLedgerRow, stdout io.Writer) error {
	const kind = "contact"
	if isLedgerComplete(ledger, kind) {
		_, _ = fmt.Fprintf(stdout, "  %-12s ledger=complete (skip)\n", kind)
		return nil
	}
	if err := markLedgerRunning(ctx, database, mb, kind); err != nil {
		return fmt.Errorf("ledger running %s: %w", kind, err)
	}
	rows, err := readContactRows(ctx, database, mb.id)
	if err != nil {
		return markLedgerFailed(ctx, database, mb, kind, "read", err)
	}
	for _, r := range rows {
		req := &agentv1.PutContactRequest{
			TenantId:        mb.accountID.String(),
			MailboxAddress:  mb.mailbox,
			AddressbookSlug: r.addressbookSlug,
			ResourceName:    r.resourceName,
			Vcard:           r.rawVCard,
		}
		if _, err := agent.PutContact(ctx, req); err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "put", err)
		}
	}
	if err := emitResyncEvent(ctx, database, mb, "contact"); err != nil {
		return fmt.Errorf("emit resync %s: %w", kind, err)
	}
	if err := markLedgerComplete(ctx, database, mb, kind, int64(len(rows))); err != nil {
		return fmt.Errorf("ledger complete %s: %w", kind, err)
	}
	_, _ = fmt.Fprintf(stdout, "  %-12s wrote=%d (ledger=complete)\n", kind, len(rows))
	return nil
}

// applyRecipientKind imports webmail_recipient_history rows. Rows are
// batched so the agent flock + aggregate scan only blocks runtime
// SMTP submissions once per batch.
func applyRecipientKind(ctx context.Context, database migrateDB, agent migrateAgentClient, mb migrateTarget, ledger map[string]migrationLedgerRow, stdout io.Writer) error {
	const kind = "recipient"
	if isLedgerComplete(ledger, kind) {
		_, _ = fmt.Fprintf(stdout, "  %-12s ledger=complete (skip)\n", kind)
		return nil
	}
	if err := markLedgerRunning(ctx, database, mb, kind); err != nil {
		return fmt.Errorf("ledger running %s: %w", kind, err)
	}
	rows, err := readRecipientRows(ctx, database, mb.id)
	if err != nil {
		return markLedgerFailed(ctx, database, mb, kind, "read", err)
	}
	total := int64(len(rows))
	for start := 0; start < len(rows); start += recipientBatchSize {
		end := start + recipientBatchSize
		if end > len(rows) {
			end = len(rows)
		}
		entries := make([]*agentv1.RecipientEntry, 0, end-start)
		for _, r := range rows[start:end] {
			entries = append(entries, &agentv1.RecipientEntry{
				EmailLower:  r.email,
				DisplayName: r.displayName,
				HitCount:    uint64(r.hitCount), // #nosec G115 -- hit_count is CHECK >= 1 in webmail_recipient_history
				LastSeenAt:  timestamppb.New(r.lastSeenAt),
			})
		}
		req := &agentv1.AppendRecipientHistoryRequest{
			TenantId:       mb.accountID.String(),
			MailboxAddress: mb.mailbox,
			Entries:        entries,
		}
		if _, err := agent.AppendRecipientHistory(ctx, req); err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "append", err)
		}
	}
	if err := emitResyncEvent(ctx, database, mb, "recipient"); err != nil {
		return fmt.Errorf("emit resync %s: %w", kind, err)
	}
	if err := markLedgerComplete(ctx, database, mb, kind, total); err != nil {
		return fmt.Errorf("ledger complete %s: %w", kind, err)
	}
	_, _ = fmt.Fprintf(stdout, "  %-12s wrote=%d (ledger=complete)\n", kind, total)
	return nil
}

// applyUploadKind imports webmail_upload blob bytes. Each row points
// at a content-addressed file at
// `$WEBMAIL_DATA_DIR/<aa>/<sha256>` on the panel; the migrator
// streams the file to the agent's mTLS ImportUploadBlob RPC which
// atomically renames it into `.draft-blobs/<sha256>` under the
// tenant home. The agent recomputes SHA-256 mid-stream and rejects
// content whose hash does not match the panel's stored value.
// Idempotent: a body that matches an existing blob noops.
//
// Order: applyUploadKind MUST run before applyDraftKind so the
// agent's ImportDraft can find every X-PHPanel-Attachment-SHA256 it
// references on disk.
func applyUploadKind(ctx context.Context, database migrateDB, agent migrateAgentClient, mb migrateTarget, ledger map[string]migrationLedgerRow, stdout io.Writer) error {
	const kind = "upload"
	if isLedgerComplete(ledger, kind) {
		_, _ = fmt.Fprintf(stdout, "  %-12s ledger=complete (skip)\n", kind)
		return nil
	}
	if err := markLedgerRunning(ctx, database, mb, kind); err != nil {
		return fmt.Errorf("ledger running %s: %w", kind, err)
	}
	dataDir := strings.TrimSpace(os.Getenv("WEBMAIL_DATA_DIR"))
	if dataDir == "" {
		return markLedgerFailed(ctx, database, mb, kind, "config", errors.New("WEBMAIL_DATA_DIR is required for upload migration"))
	}
	rows, err := readUploadRows(ctx, database, mb.id)
	if err != nil {
		return markLedgerFailed(ctx, database, mb, kind, "read", err)
	}
	for _, r := range rows {
		if err := importOneBlob(ctx, agent, mb, dataDir, r); err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "upload", err)
		}
	}
	// upload has no panel projection table to converge so the migrator
	// does not emit webmail.dav.resync_required. Drafts (next kind)
	// will emit one resync that fans out webmail_draft_index alone.
	if err := markLedgerComplete(ctx, database, mb, kind, int64(len(rows))); err != nil {
		return fmt.Errorf("ledger complete %s: %w", kind, err)
	}
	_, _ = fmt.Fprintf(stdout, "  %-12s wrote=%d (ledger=complete)\n", kind, len(rows))
	return nil
}

// applyDraftKind imports webmail_draft rows. Each row + its
// attachment list (joined to webmail_upload by draft_id) becomes one
// ImportDraft RPC; the migrator assembles a panel-built RFC 5322
// envelope carrying X-PHPanel-Draft-ID + one X-PHPanel-Attachment-SHA256
// per attachment, and the agent APPENDs the envelope to the tenant's
// Drafts mailbox via Dovecot master credentials. Drafts emit a resync
// because webmail_draft_index is the only panel projection for drafts.
//
// Order: applyDraftKind MUST run after applyUploadKind so every
// referenced blob is already in the agent's .draft-blobs store.
func applyDraftKind(ctx context.Context, database migrateDB, agent migrateAgentClient, mb migrateTarget, ledger map[string]migrationLedgerRow, stdout io.Writer) error {
	const kind = "draft"
	if isLedgerComplete(ledger, kind) {
		_, _ = fmt.Fprintf(stdout, "  %-12s ledger=complete (skip)\n", kind)
		return nil
	}
	if err := markLedgerRunning(ctx, database, mb, kind); err != nil {
		return fmt.Errorf("ledger running %s: %w", kind, err)
	}
	rows, err := readDraftRows(ctx, database, mb.id)
	if err != nil {
		return markLedgerFailed(ctx, database, mb, kind, "read", err)
	}
	for i := range rows {
		attachments, err := readDraftAttachments(ctx, database, mb.id, rows[i].id, rows[i].attachments)
		if err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "read-attachments", err)
		}
		rows[i].attachments = attachments
		rows[i].attachmentHashes = attachmentHashes(attachments)
		mimeBody, err := buildDraftMIME(rows[i])
		if err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "build-mime", err)
		}
		req := &agentv1.ImportDraftRequest{
			TenantId:         mb.accountID.String(),
			MailboxAddress:   mb.mailbox,
			DraftId:          rows[i].id.String(),
			MimeBody:         mimeBody,
			AttachmentSha256: rows[i].attachmentHashes,
		}
		if _, err := agent.ImportDraft(ctx, req); err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "put", err)
		}
	}
	if err := emitResyncEvent(ctx, database, mb, "draft"); err != nil {
		return fmt.Errorf("emit resync %s: %w", kind, err)
	}
	if err := markLedgerComplete(ctx, database, mb, kind, int64(len(rows))); err != nil {
		return fmt.Errorf("ledger complete %s: %w", kind, err)
	}
	_, _ = fmt.Fprintf(stdout, "  %-12s wrote=%d (ledger=complete)\n", kind, len(rows))
	return nil
}

// applyCalendarKind imports webmail_calendar rows. Each row becomes a
// CreateCalendar RPC; metadata fields (display_name, description,
// color, timezone) are forwarded so a metadata-aware future agent
// surface them, but today's agent stores only the slug as collection
// metadata.
func applyCalendarKind(ctx context.Context, database migrateDB, agent migrateAgentClient, mb migrateTarget, ledger map[string]migrationLedgerRow, stdout io.Writer) error {
	const kind = "calendar"
	if isLedgerComplete(ledger, kind) {
		_, _ = fmt.Fprintf(stdout, "  %-12s ledger=complete (skip)\n", kind)
		return nil
	}
	if err := markLedgerRunning(ctx, database, mb, kind); err != nil {
		return fmt.Errorf("ledger running %s: %w", kind, err)
	}
	rows, err := readCalendarRows(ctx, database, mb.id)
	if err != nil {
		return markLedgerFailed(ctx, database, mb, kind, "read", err)
	}
	for _, r := range rows {
		req := &agentv1.CreateCalendarRequest{
			TenantId:       mb.accountID.String(),
			MailboxAddress: mb.mailbox,
			Slug:           r.slug,
			DisplayName:    r.name,
			Description:    r.description,
			Color:          r.color,
			Timezone:       r.timezone,
		}
		if _, err := agent.CreateCalendar(ctx, req); err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "create", err)
		}
	}
	// Calendar collections have no panel projection table to rebuild.
	// The current webmail index consumer only accepts addressbook,
	// contact, and recipient resync kinds, so emitting a calendar
	// resync event would be classified as a permanent failure.
	if err := markLedgerComplete(ctx, database, mb, kind, int64(len(rows))); err != nil {
		return fmt.Errorf("ledger complete %s: %w", kind, err)
	}
	_, _ = fmt.Fprintf(stdout, "  %-12s wrote=%d (ledger=complete)\n", kind, len(rows))
	return nil
}

// applyEventKind imports webmail_event rows. The raw iCalendar bytes
// in webmail_event.raw_ical ship verbatim to the agent; derived
// columns (summary/dtstart/rrule/etc.) and the webmail_event_instance
// + webmail_event_attendee rows are legacy panel-local read models.
// The migrator does not request an event snapshot until the panel has
// a projection-backed event index to rebuild.
func applyEventKind(ctx context.Context, database migrateDB, agent migrateAgentClient, mb migrateTarget, ledger map[string]migrationLedgerRow, stdout io.Writer) error {
	const kind = "event"
	if isLedgerComplete(ledger, kind) {
		_, _ = fmt.Fprintf(stdout, "  %-12s ledger=complete (skip)\n", kind)
		return nil
	}
	if err := markLedgerRunning(ctx, database, mb, kind); err != nil {
		return fmt.Errorf("ledger running %s: %w", kind, err)
	}
	rows, err := readEventRows(ctx, database, mb.id)
	if err != nil {
		return markLedgerFailed(ctx, database, mb, kind, "read", err)
	}
	for _, r := range rows {
		req := &agentv1.PutEventRequest{
			TenantId:       mb.accountID.String(),
			MailboxAddress: mb.mailbox,
			CalendarSlug:   r.calendarSlug,
			ResourceName:   r.resourceName,
			Ical:           r.rawICal,
		}
		if _, err := agent.PutEvent(ctx, req); err != nil {
			return markLedgerFailed(ctx, database, mb, kind, "put", err)
		}
	}
	// Event rows have no panel projection table to rebuild. The agent's
	// CalDAV store is authoritative after PutEvent succeeds.
	if err := markLedgerComplete(ctx, database, mb, kind, int64(len(rows))); err != nil {
		return fmt.Errorf("ledger complete %s: %w", kind, err)
	}
	_, _ = fmt.Fprintf(stdout, "  %-12s wrote=%d (ledger=complete)\n", kind, len(rows))
	return nil
}

type addressbookRow struct {
	slug        string
	name        string
	description string
}

func readAddressbookRows(ctx context.Context, database migrateDB, emailAccountID uuid.UUID) ([]addressbookRow, error) {
	rows, err := database.QueryContext(ctx, `
SELECT slug, name, description
  FROM webmail_addressbook
 WHERE email_account_id = $1
 ORDER BY slug ASC`, emailAccountID)
	if err != nil {
		return nil, fmt.Errorf("query webmail_addressbook: %w", err)
	}
	var out []addressbookRow
	for rows.Next() {
		var r addressbookRow
		if err := rows.Scan(&r.slug, &r.name, &r.description); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close webmail_addressbook rows: %w", err)
	}
	return out, nil
}

type contactRow struct {
	addressbookSlug string
	resourceName    string
	rawVCard        []byte
}

func readContactRows(ctx context.Context, database migrateDB, emailAccountID uuid.UUID) ([]contactRow, error) {
	rows, err := database.QueryContext(ctx, `
SELECT ab.slug, c.resource_name, c.raw_vcard
  FROM webmail_contact c
  JOIN webmail_addressbook ab
    ON ab.id = c.addressbook_id
   AND ab.email_account_id = c.email_account_id
 WHERE c.email_account_id = $1
 ORDER BY ab.slug, c.resource_name`, emailAccountID)
	if err != nil {
		return nil, fmt.Errorf("query webmail_contact: %w", err)
	}
	var out []contactRow
	for rows.Next() {
		var r contactRow
		if err := rows.Scan(&r.addressbookSlug, &r.resourceName, &r.rawVCard); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close webmail_contact rows: %w", err)
	}
	return out, nil
}

type uploadRow struct {
	sha256 string
	size   int64
}

func readUploadRows(ctx context.Context, database migrateDB, emailAccountID uuid.UUID) ([]uploadRow, error) {
	rows, err := database.QueryContext(ctx, `
SELECT encode(sha256, 'hex'), size
  FROM webmail_upload
 WHERE email_account_id = $1
 ORDER BY created_at ASC, id ASC`, emailAccountID)
	if err != nil {
		return nil, fmt.Errorf("query webmail_upload: %w", err)
	}
	var out []uploadRow
	for rows.Next() {
		var r uploadRow
		if err := rows.Scan(&r.sha256, &r.size); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close webmail_upload rows: %w", err)
	}
	return out, nil
}

type draftRow struct {
	id               uuid.UUID
	ownerEmail       string
	toAddrs          []string
	ccAddrs          []string
	bccAddrs         []string
	subject          string
	bodyText         string
	bodyHTML         string
	inReplyTo        sql.NullString
	threadRefs       sql.NullString
	attachmentHashes []string
	attachments      []draftAttachment
	updatedAt        time.Time
}

type draftAttachment struct {
	BlobID   uuid.UUID `json:"blob_id"`
	Filename string    `json:"filename"`
	MIME     string    `json:"mime"`
	Size     int64     `json:"size"`
	SHA256   string
}

func readDraftRows(ctx context.Context, database migrateDB, emailAccountID uuid.UUID) ([]draftRow, error) {
	rows, err := database.QueryContext(ctx, `
SELECT id, owner_email, to_addrs, cc_addrs, bcc_addrs,
       subject, body_text, body_html, in_reply_to, thread_refs,
       attachments, updated_at
  FROM webmail_draft
 WHERE email_account_id = $1
 ORDER BY updated_at ASC, id ASC`, emailAccountID)
	if err != nil {
		return nil, fmt.Errorf("query webmail_draft: %w", err)
	}
	var out []draftRow
	for rows.Next() {
		var r draftRow
		var rawAttachments []byte
		if err := rows.Scan(&r.id, &r.ownerEmail, pq.Array(&r.toAddrs), pq.Array(&r.ccAddrs), pq.Array(&r.bccAddrs),
			&r.subject, &r.bodyText, &r.bodyHTML, &r.inReplyTo, &r.threadRefs, &rawAttachments, &r.updatedAt); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		attachments, err := parseDraftAttachments(r.id, rawAttachments)
		if err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		r.attachments = attachments
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close webmail_draft rows: %w", err)
	}
	return out, nil
}

func parseDraftAttachments(draftID uuid.UUID, raw []byte) ([]draftAttachment, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	var out []draftAttachment
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse draft %s attachments: %w", draftID, err)
	}
	for _, attachment := range out {
		if attachment.BlobID == uuid.Nil {
			return nil, fmt.Errorf("draft %s attachment has empty blob_id", draftID)
		}
	}
	return out, nil
}

// readDraftAttachments resolves the draft's JSON attachment list to
// content hashes while preserving the user's stored attachment order.
// The JSONB column is the editor-state source of truth; webmail_upload
// supplies the content hash and verifies each referenced blob still
// belongs to the same draft.
func readDraftAttachments(ctx context.Context, database migrateDB, emailAccountID, draftID uuid.UUID, refs []draftAttachment) ([]draftAttachment, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(refs))
	seenIDs := make(map[uuid.UUID]struct{}, len(refs))
	for _, ref := range refs {
		if ref.BlobID == uuid.Nil {
			return nil, fmt.Errorf("draft %s attachment has empty blob_id", draftID)
		}
		if _, ok := seenIDs[ref.BlobID]; ok {
			continue
		}
		seenIDs[ref.BlobID] = struct{}{}
		ids = append(ids, ref.BlobID.String())
	}
	rows, err := database.QueryContext(ctx, `
SELECT id, encode(sha256, 'hex'), filename, mime, size
  FROM webmail_upload
 WHERE email_account_id = $1
   AND draft_id = $2
   AND id = ANY($3::uuid[])`, emailAccountID, draftID, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("query draft attachments: %w", err)
	}
	rowsByID := make(map[uuid.UUID]draftAttachment, len(refs))
	for rows.Next() {
		var r draftAttachment
		if err := rows.Scan(&r.BlobID, &r.SHA256, &r.Filename, &r.MIME, &r.Size); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		r.SHA256 = strings.ToLower(strings.TrimSpace(r.SHA256))
		if !isLowercaseHex64(r.SHA256) {
			return nil, closeRowsAfterError(rows, fmt.Errorf("draft %s attachment %s has invalid sha256 %q", draftID, r.BlobID, r.SHA256))
		}
		rowsByID[r.BlobID] = r
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close draft-attachment rows: %w", err)
	}
	out := make([]draftAttachment, 0, len(refs))
	seenHashes := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		row, ok := rowsByID[ref.BlobID]
		if !ok {
			return nil, fmt.Errorf("draft %s attachment %s: upload row not found", draftID, ref.BlobID)
		}
		if _, dup := seenHashes[row.SHA256]; dup {
			continue
		}
		seenHashes[row.SHA256] = struct{}{}
		if strings.TrimSpace(ref.Filename) != "" {
			row.Filename = ref.Filename
		}
		if strings.TrimSpace(ref.MIME) != "" {
			row.MIME = ref.MIME
		}
		if ref.Size >= 0 {
			row.Size = ref.Size
		}
		out = append(out, row)
	}
	return out, nil
}

func attachmentHashes(attachments []draftAttachment) []string {
	if len(attachments) == 0 {
		return nil
	}
	out := make([]string, 0, len(attachments))
	for _, attachment := range attachments {
		out = append(out, attachment.SHA256)
	}
	return out
}

// importOneBlob streams a single upload blob through the agent's
// ImportUploadBlob RPC. The blob lives at
// `<WEBMAIL_DATA_DIR>/<aa>/<sha>` (BlobStore shard layout). A
// missing-file error is wrapped so the operator can decide whether
// to repair the upload row or skip the mailbox.
func importOneBlob(ctx context.Context, agent migrateAgentClient, mb migrateTarget, dataDir string, r uploadRow) error {
	if !isLowercaseHex64(r.sha256) {
		return fmt.Errorf("upload sha256 %q: must be 64 lowercase hex characters", r.sha256)
	}
	cleanDataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return fmt.Errorf("upload sha256 %q: resolve data dir %s: %w", r.sha256, dataDir, err)
	}
	blobPath := filepath.Join(cleanDataDir, r.sha256[:2], r.sha256)
	cleanPath := filepath.Clean(blobPath)
	if !strings.HasPrefix(cleanPath, cleanDataDir+string(filepath.Separator)) {
		return fmt.Errorf("upload sha256 %q: path escapes data dir", r.sha256)
	}
	f, err := os.Open(cleanPath) // #nosec G304,G703 -- cleanPath validated to start with cleanDataDir, sha256 enforced to 64 lowercase hex above
	if err != nil {
		return fmt.Errorf("open blob %s: %w", r.sha256, err)
	}
	defer f.Close() //nolint:errcheck // read-only close; the streaming call surfaces real read errors.

	stream, err := agent.ImportUploadBlob(ctx)
	if err != nil {
		return fmt.Errorf("open upload stream: %w", err)
	}
	meta := &agentv1.ImportUploadBlobRequest{Payload: &agentv1.ImportUploadBlobRequest_Metadata{Metadata: &agentv1.ImportUploadBlobMetadata{
		TenantId:       mb.accountID.String(),
		MailboxAddress: mb.mailbox,
		Sha256Hex:      r.sha256,
		SizeBytes:      uint64(r.size), // #nosec G115 -- size is CHECK >= 0 in webmail_upload
	}}}
	if err := stream.Send(meta); err != nil {
		return fmt.Errorf("send metadata for blob %s: %w", r.sha256, err)
	}
	buf := make([]byte, blobChunkSize)
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			chunk := &agentv1.ImportUploadBlobRequest{Payload: &agentv1.ImportUploadBlobRequest_Chunk{Chunk: append([]byte(nil), buf[:n]...)}}
			if sendErr := stream.Send(chunk); sendErr != nil {
				return fmt.Errorf("send chunk for blob %s: %w", r.sha256, sendErr)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return fmt.Errorf("read blob %s: %w", r.sha256, readErr)
		}
	}
	if _, err := stream.CloseAndRecv(); err != nil {
		return fmt.Errorf("close upload stream for blob %s: %w", r.sha256, err)
	}
	return nil
}

// buildDraftMIME assembles an RFC 5322 envelope for the legacy
// `webmail_draft` row. The envelope carries the X-PHPanel-Draft-ID +
// X-PHPanel-Attachment-SHA256 headers the agent's draftimap.Wrapper
// requires; the agent rebuilds webmail_draft_index from the resulting
// IMAP APPEND on snapshot. Attachment bytes stay in
// `.draft-blobs/<sha>`; the MIME body carries metadata-only stub parts
// so Draft/get can hydrate filename, MIME type, and size.
func buildDraftMIME(d draftRow) ([]byte, error) {
	var hdr bytes.Buffer
	from := strings.TrimSpace(d.ownerEmail)
	if from == "" {
		return nil, errors.New("draft has empty owner_email")
	}
	writeHeaderLine(&hdr, "From", from)
	if len(d.toAddrs) > 0 {
		writeHeaderLine(&hdr, "To", strings.Join(d.toAddrs, ", "))
	}
	if len(d.ccAddrs) > 0 {
		writeHeaderLine(&hdr, "Cc", strings.Join(d.ccAddrs, ", "))
	}
	if len(d.bccAddrs) > 0 {
		// Drafts retain Bcc so a later "resume edit" sees the original
		// list. The runtime SMTP send path strips Bcc before MAIL FROM.
		writeHeaderLine(&hdr, "Bcc", strings.Join(d.bccAddrs, ", "))
	}
	writeHeaderLine(&hdr, "Subject", d.subject)
	date := d.updatedAt
	if date.IsZero() {
		date = time.Unix(0, 0)
	}
	fmt.Fprintf(&hdr, "Date: %s\r\n", date.UTC().Format(time.RFC1123Z))
	fmt.Fprintf(&hdr, "Message-ID: <%s@phpanel.draft>\r\n", d.id.String())
	if d.inReplyTo.Valid && strings.TrimSpace(d.inReplyTo.String) != "" {
		writeHeaderLine(&hdr, "In-Reply-To", d.inReplyTo.String)
	}
	if d.threadRefs.Valid && strings.TrimSpace(d.threadRefs.String) != "" {
		writeHeaderLine(&hdr, "References", d.threadRefs.String)
	}
	fmt.Fprintf(&hdr, "X-PHPanel-Draft-ID: %s\r\n", d.id.String())
	for _, h := range d.attachmentHashes {
		if !isLowercaseHex64(h) {
			return nil, fmt.Errorf("draft %s attachment hash %q is not 64 lowercase hex", d.id, h)
		}
		fmt.Fprintf(&hdr, "X-PHPanel-Attachment-SHA256: %s\r\n", h)
	}
	hdr.WriteString("MIME-Version: 1.0\r\n")

	if len(d.attachments) > 0 {
		mixedBoundary := draftMixedMIMEBoundary(d.id)
		altBoundary := draftAltMIMEBoundary(d.id)
		fmt.Fprintf(&hdr, "Content-Type: multipart/mixed; boundary=\"%s\"\r\n\r\n", mixedBoundary)
		writeDraftBodyPart(&hdr, mixedBoundary, altBoundary, d.bodyText, d.bodyHTML)
		for _, attachment := range d.attachments {
			writeAttachmentStubPart(&hdr, mixedBoundary, attachment)
		}
		fmt.Fprintf(&hdr, "--%s--\r\n", mixedBoundary)
		return hdr.Bytes(), nil
	}
	if d.bodyHTML != "" && d.bodyText != "" {
		boundary := draftAltMIMEBoundary(d.id)
		fmt.Fprintf(&hdr, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", boundary)
		write8BitPart(&hdr, boundary, "text/plain; charset=utf-8", d.bodyText)
		write8BitPart(&hdr, boundary, "text/html; charset=utf-8", d.bodyHTML)
		fmt.Fprintf(&hdr, "--%s--\r\n", boundary)
		return hdr.Bytes(), nil
	}
	if d.bodyHTML != "" {
		hdr.WriteString("Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
		hdr.WriteString(normalizeMIMEBody(d.bodyHTML))
		hdr.WriteString("\r\n")
		return hdr.Bytes(), nil
	}
	hdr.WriteString("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
	hdr.WriteString(normalizeMIMEBody(d.bodyText))
	hdr.WriteString("\r\n")
	return hdr.Bytes(), nil
}

func writeHeaderLine(b *bytes.Buffer, name, value string) {
	fmt.Fprintf(b, "%s: %s\r\n", name, safeHeaderValue(value))
}

func writeDraftBodyPart(b *bytes.Buffer, mixedBoundary, altBoundary, bodyText, bodyHTML string) {
	fmt.Fprintf(b, "--%s\r\n", mixedBoundary)
	if bodyHTML != "" && bodyText != "" {
		fmt.Fprintf(b, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n\r\n", altBoundary)
		write8BitPart(b, altBoundary, "text/plain; charset=utf-8", bodyText)
		write8BitPart(b, altBoundary, "text/html; charset=utf-8", bodyHTML)
		fmt.Fprintf(b, "--%s--\r\n", altBoundary)
		return
	}
	if bodyHTML != "" {
		b.WriteString("Content-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
		b.WriteString(normalizeMIMEBody(bodyHTML))
		b.WriteString("\r\n")
		return
	}
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
	b.WriteString(normalizeMIMEBody(bodyText))
	b.WriteString("\r\n")
}

func writeAttachmentStubPart(b *bytes.Buffer, mixedBoundary string, attachment draftAttachment) {
	filename := safeHeaderValue(attachment.Filename)
	if filename == "" {
		filename = attachment.SHA256
	}
	fmt.Fprintf(b, "--%s\r\n", mixedBoundary)
	fmt.Fprintf(b, "Content-Type: %s; name=\"%s\"\r\n", safeMediaType(attachment.MIME), escapeQuoted(filename))
	fmt.Fprintf(b, "Content-Disposition: attachment; filename=\"%s\"\r\n", escapeQuoted(filename))
	fmt.Fprintf(b, "X-PHPanel-Attachment-SHA256: %s\r\n", attachment.SHA256)
	if attachment.Size >= 0 {
		fmt.Fprintf(b, "X-PHPanel-Attachment-Size: %d\r\n", attachment.Size)
	}
	b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n\r\n")
}

func write8BitPart(b *bytes.Buffer, boundary, contentType, body string) {
	fmt.Fprintf(b, "--%s\r\n", boundary)
	fmt.Fprintf(b, "Content-Type: %s\r\n", contentType)
	b.WriteString("Content-Transfer-Encoding: 8bit\r\n\r\n")
	b.WriteString(normalizeMIMEBody(body))
	b.WriteString("\r\n")
}

func normalizeMIMEBody(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\n", "\r\n")
}

// The MIME boundaries derive from the draft UUID so a re-import
// produces an identical envelope. The agent's ImportDraft idempotency
// comparison hashes the body bytes, so any drift between runs would
// surface as a FailedPrecondition.
func draftMixedMIMEBoundary(id uuid.UUID) string {
	return "phpanel-mixed-" + id.String()
}

func draftAltMIMEBoundary(id uuid.UUID) string {
	return "phpanel-alt-" + id.String()
}

func safeHeaderValue(value string) string {
	var b strings.Builder
	lastWasSpace := false
	for _, r := range value {
		isUnsafe := r == '\r' || r == '\n' || r == '\t' || r == 0x7f || r < 0x20
		next := r
		if isUnsafe {
			next = ' '
		}
		if next == ' ' {
			if !lastWasSpace {
				b.WriteByte(' ')
			}
			lastWasSpace = true
			continue
		}
		b.WriteRune(next)
		lastWasSpace = false
	}
	return strings.TrimSpace(b.String())
}

func safeMediaType(value string) string {
	cleaned := strings.ToLower(safeHeaderValue(value))
	typ, sub, ok := strings.Cut(cleaned, "/")
	if !ok || typ == "" || sub == "" {
		return "application/octet-stream"
	}
	if !safeMediaToken(typ) || !safeMediaToken(sub) {
		return "application/octet-stream"
	}
	return cleaned
}

func safeMediaToken(value string) bool {
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case strings.ContainsRune("!#$&^_.+-", r):
		default:
			return false
		}
	}
	return true
}

func escapeQuoted(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	return strings.ReplaceAll(value, `"`, `\"`)
}

type calendarRow struct {
	slug        string
	name        string
	description string
	color       string
	timezone    string
}

func readCalendarRows(ctx context.Context, database migrateDB, emailAccountID uuid.UUID) ([]calendarRow, error) {
	rows, err := database.QueryContext(ctx, `
SELECT slug, name, description, color, timezone
  FROM webmail_calendar
 WHERE email_account_id = $1
 ORDER BY slug ASC`, emailAccountID)
	if err != nil {
		return nil, fmt.Errorf("query webmail_calendar: %w", err)
	}
	var out []calendarRow
	for rows.Next() {
		var r calendarRow
		if err := rows.Scan(&r.slug, &r.name, &r.description, &r.color, &r.timezone); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close webmail_calendar rows: %w", err)
	}
	return out, nil
}

type eventRow struct {
	calendarSlug string
	resourceName string
	rawICal      []byte
}

func readEventRows(ctx context.Context, database migrateDB, emailAccountID uuid.UUID) ([]eventRow, error) {
	rows, err := database.QueryContext(ctx, `
SELECT c.slug, e.resource_name, e.raw_ical
  FROM webmail_event e
  JOIN webmail_calendar c
    ON c.id = e.calendar_id
   AND c.email_account_id = e.email_account_id
 WHERE e.email_account_id = $1
 ORDER BY c.slug, e.resource_name`, emailAccountID)
	if err != nil {
		return nil, fmt.Errorf("query webmail_event: %w", err)
	}
	var out []eventRow
	for rows.Next() {
		var r eventRow
		if err := rows.Scan(&r.calendarSlug, &r.resourceName, &r.rawICal); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close webmail_event rows: %w", err)
	}
	return out, nil
}

type recipientRow struct {
	email       string
	displayName string
	hitCount    int64
	lastSeenAt  time.Time
}

func readRecipientRows(ctx context.Context, database migrateDB, emailAccountID uuid.UUID) ([]recipientRow, error) {
	rows, err := database.QueryContext(ctx, `
SELECT email, display_name, hit_count, last_seen_at
  FROM webmail_recipient_history
 WHERE email_account_id = $1
 ORDER BY email ASC`, emailAccountID)
	if err != nil {
		return nil, fmt.Errorf("query webmail_recipient_history: %w", err)
	}
	var out []recipientRow
	for rows.Next() {
		var r recipientRow
		if err := rows.Scan(&r.email, &r.displayName, &r.hitCount, &r.lastSeenAt); err != nil {
			return nil, closeRowsAfterError(rows, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, closeRowsAfterError(rows, err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close webmail_recipient_history rows: %w", err)
	}
	return out, nil
}

func isLedgerComplete(ledger map[string]migrationLedgerRow, kind string) bool {
	row, ok := ledger[kind]
	return ok && row.status == "complete"
}

func markLedgerRunning(ctx context.Context, database migrateDB, mb migrateTarget, kind string) error {
	const q = `
INSERT INTO webmail_migration_ledger (
  tenant_id, email_account_id, kind, status, started_at, updated_at
) VALUES (
  $1, $2, $3, 'running', now(), now()
) ON CONFLICT (email_account_id, kind) DO UPDATE
   SET status        = 'running',
       started_at    = COALESCE(webmail_migration_ledger.started_at, EXCLUDED.started_at),
       last_error_code = NULL,
       updated_at    = now()`
	_, err := database.ExecContext(ctx, q, mb.accountID, mb.id, kind)
	return err
}

func markLedgerComplete(ctx context.Context, database migrateDB, mb migrateTarget, kind string, rowCount int64) error {
	const q = `
INSERT INTO webmail_migration_ledger (
  tenant_id, email_account_id, kind, status, row_count, started_at, completed_at, updated_at
) VALUES (
  $1, $2, $3, 'complete', $4, now(), now(), now()
) ON CONFLICT (email_account_id, kind) DO UPDATE
   SET status        = 'complete',
       row_count     = EXCLUDED.row_count,
       completed_at  = now(),
       last_error_code = NULL,
       updated_at    = now()`
	_, err := database.ExecContext(ctx, q, mb.accountID, mb.id, kind, rowCount)
	return err
}

// markLedgerFailed records the failure on the ledger row and returns
// a wrapped error so the caller surfaces it to the operator. The
// returned error preserves the original cause for stderr logging.
func markLedgerFailed(ctx context.Context, database migrateDB, mb migrateTarget, kind, stage string, cause error) error {
	code := ledgerErrorCode(cause)
	const q = `
INSERT INTO webmail_migration_ledger (
  tenant_id, email_account_id, kind, status, last_error_code, updated_at
) VALUES (
  $1, $2, $3, 'failed', $4, now()
) ON CONFLICT (email_account_id, kind) DO UPDATE
   SET status         = 'failed',
       last_error_code = EXCLUDED.last_error_code,
       updated_at      = now()`
	if _, execErr := database.ExecContext(ctx, q, mb.accountID, mb.id, kind, code); execErr != nil {
		return fmt.Errorf("%s %s: %w (ledger update also failed: %v)", stage, kind, cause, execErr)
	}
	return fmt.Errorf("%s %s: %w", stage, kind, cause)
}

// ledgerErrorCode reduces an error to one of the fixed allowlist
// codes the spec requires so `last_error_code` does not leak vCard
// bodies or path fragments into the panel database.
func ledgerErrorCode(err error) string {
	if err == nil {
		return ""
	}
	st, ok := status.FromError(err)
	if !ok {
		return "internal"
	}
	switch st.Code() {
	case codes.InvalidArgument:
		return "invalid_argument"
	case codes.FailedPrecondition:
		return "failed_precondition"
	case codes.PermissionDenied:
		return "permission_denied"
	case codes.Unavailable:
		return "unavailable"
	case codes.DeadlineExceeded:
		return "deadline_exceeded"
	case codes.Canceled:
		return "canceled"
	default:
		return "internal"
	}
}

// emitResyncEvent queues a `webmail.dav.resync_required` event on
// node_events keyed to the mailbox's node + tenant + kind. The panel
// webmail index consumer picks it up, calls AgentDAVService.Snapshot
// for that kind, and converges `webmail_contact_index` /
// `webmail_recipient_index` from the agent's authoritative state.
// The event id is deterministic per (mailbox, kind, day) so re-runs
// within a day collapse to one event; new days emit fresh events.
func emitResyncEvent(ctx context.Context, database migrateDB, mb migrateTarget, kind string) error {
	mailbox := strings.ToLower(strings.TrimSpace(mb.mailbox))
	if mailbox == "" {
		return errors.New("emit resync: mailbox is required")
	}
	day := time.Now().UTC().Format("2006-01-02")
	eventID := fmt.Sprintf("webmail.migrate.%s.%s.%s", mb.id, kind, day)
	metadata := fmt.Sprintf(`{"tenant_id":%q,"mailbox":%q,"kind":%q,"source":"phpanelctl.migrate-webmail-tenant"}`,
		mb.accountID.String(), mailbox, kind)
	const q = `
INSERT INTO node_events (
  node_id, event_id, event_type, severity, resource_type, resource_id, message, metadata, occurred_at
) VALUES (
  $1, $2, 'webmail.dav.resync_required', 'info', 'webmail', $3, 'phase 7-B migrator requested snapshot pull', $4::jsonb, now()
) ON CONFLICT (node_id, event_id) DO NOTHING`
	_, err := database.ExecContext(ctx, q, mb.nodeID, eventID, mailbox, metadata)
	return err
}

// openMigratorAgent is the production agentOpener. It loads the panel
// config + CA, looks up the node's agent_url in the supplied DB
// connection, and dials the agent's mTLS gRPC endpoint through the
// shared pkg/agentclient. The returned close func tears down the
// gRPC connection.
//
// configPath is accepted for the staged CLI flag surface; today the
// env-based config loader is the source of truth.
func openMigratorAgent(_ string, database migrateDB, nodeID uuid.UUID) (migrateAgentClient, func() error, error) {
	cfg := config.Load()
	if cfg.DatabaseURL == "" {
		return nil, nil, errors.New("DATABASE_URL is required")
	}
	if cfg.EncryptionKey == "" {
		return nil, nil, errors.New("ENCRYPTION_KEY is required")
	}
	keyring, err := cfg.EncryptionKeyring()
	if err != nil {
		return nil, nil, fmt.Errorf("build encryption keyring: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	sqlDB, ok := database.(sqlMigrateDB)
	if !ok {
		return nil, nil, errors.New("openMigratorAgent: production opener requires sql-backed migrateDB")
	}
	pkiRepo := repo.NewPKIRepo(sqlDB.db, keyring)
	caMgr, err := ca.LoadOrGenerate(ctx, pkiRepo)
	if err != nil {
		return nil, nil, fmt.Errorf("load CA: %w", err)
	}

	var agentURL string
	if err := sqlDB.db.QueryRowContext(ctx, `SELECT agent_url FROM nodes WHERE id = $1`, nodeID).Scan(&agentURL); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, fmt.Errorf("node %s not found", nodeID)
		}
		return nil, nil, fmt.Errorf("lookup node agent_url: %w", err)
	}
	if strings.TrimSpace(agentURL) == "" {
		return nil, nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}

	tlsCfg, err := caMgr.AgentNodeTLS(ctx, ca.SplitSANs(cfg.GRPCServerAddrs))
	if err != nil {
		return nil, nil, fmt.Errorf("build agent client TLS config: %w", err)
	}

	client, err := agentclient.Dial(agentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(nodeID.String())})
	if err != nil {
		return nil, nil, fmt.Errorf("dial agent %s: %w", agentURL, err)
	}
	return client.WebmailImport(), client.Close, nil
}
