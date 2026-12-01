// migrate_webmail_harness_test.go drives the Phase 7-B5 end-to-end
// integration test of `phpanelctl migrate-webmail-tenant`. The harness
// seeds the seven legacy kinds (addressbook, contact, recipient,
// calendar, event, upload, draft) through the fakeMigrateDB +
// stubAgent shims that ship with this package, runs dry-run + apply +
// re-apply, and asserts the migrator's ledger transitions, agent RPC
// fan-out, and snapshot resync emit shape.

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// harnessFixture captures every row a Phase 7-B harness test seeds
// into the panel's legacy tables. The dispatcher routes per-query
// reads to the matching slice; absent rows produce empty result sets.
type harnessFixture struct {
	emailAccountID uuid.UUID

	addressbooks []addressbookRow
	contacts     []contactRow
	recipients   []recipientRow
	calendars    []calendarRow
	events       []eventRow
	uploads      []uploadRow
	drafts       []draftRow

	// draftAttachments maps a draft id to the upload rows that belong
	// to the draft's JSON attachment references.
	draftAttachments map[uuid.UUID][]draftAttachment

	// ledger captures the per-kind row the migrator would read on
	// recovery. nil means no prior run.
	ledger map[string]migrationLedgerRow
}

// harnessDB is a fakeMigrateDB that routes queries by pattern to the
// fixture's per-kind row slices. It validates the mailbox and draft
// arguments so a query that drops its scope fails the harness.
type harnessDB struct {
	fixture      *harnessFixture
	ledgerWrites map[string]string
	resyncEvents []string
	mu           sync.Mutex
}

func newHarnessDB(fx *harnessFixture) *harnessDB {
	return &harnessDB{fixture: fx, ledgerWrites: map[string]string{}}
}

func (h *harnessDB) QueryContext(_ context.Context, query string, args ...any) (migrateRows, error) {
	switch {
	case strings.Contains(query, "FROM email_accounts"):
		return &fakeMigrateRows{rows: [][]any{}}, nil
	case strings.Contains(query, "FROM webmail_migration_ledger"):
		rows := make([][]any, 0, len(h.fixture.ledger))
		h.mu.Lock()
		for kind, row := range h.fixture.ledger {
			rows = append(rows, []any{kind, row.cursor, row.status, row.rowCount, row.lastErrorCode})
		}
		h.mu.Unlock()
		return &fakeMigrateRows{rows: rows}, nil
	case strings.Contains(query, "FROM webmail_addressbook") && !strings.Contains(query, "JOIN") && !strings.Contains(query, "count("):
		if err := h.requireEmailAccountArg(args); err != nil {
			return nil, err
		}
		out := make([][]any, 0, len(h.fixture.addressbooks))
		for _, r := range h.fixture.addressbooks {
			out = append(out, []any{r.slug, r.name, r.description})
		}
		return &fakeMigrateRows{rows: out}, nil
	case strings.Contains(query, "FROM webmail_contact") && !strings.Contains(query, "count("):
		if err := h.requireEmailAccountArg(args); err != nil {
			return nil, err
		}
		out := make([][]any, 0, len(h.fixture.contacts))
		for _, r := range h.fixture.contacts {
			out = append(out, []any{r.addressbookSlug, r.resourceName, r.rawVCard})
		}
		return &fakeMigrateRows{rows: out}, nil
	case strings.Contains(query, "FROM webmail_recipient_history") && !strings.Contains(query, "count("):
		if err := h.requireEmailAccountArg(args); err != nil {
			return nil, err
		}
		out := make([][]any, 0, len(h.fixture.recipients))
		for _, r := range h.fixture.recipients {
			out = append(out, []any{r.email, r.displayName, r.hitCount, r.lastSeenAt})
		}
		return &fakeMigrateRows{rows: out}, nil
	case strings.Contains(query, "FROM webmail_calendar") && !strings.Contains(query, "count("):
		if err := h.requireEmailAccountArg(args); err != nil {
			return nil, err
		}
		out := make([][]any, 0, len(h.fixture.calendars))
		for _, r := range h.fixture.calendars {
			out = append(out, []any{r.slug, r.name, r.description, r.color, r.timezone})
		}
		return &fakeMigrateRows{rows: out}, nil
	case strings.Contains(query, "FROM webmail_event") && !strings.Contains(query, "count("):
		if err := h.requireEmailAccountArg(args); err != nil {
			return nil, err
		}
		out := make([][]any, 0, len(h.fixture.events))
		for _, r := range h.fixture.events {
			out = append(out, []any{r.calendarSlug, r.resourceName, r.rawICal})
		}
		return &fakeMigrateRows{rows: out}, nil
	case strings.Contains(query, "FROM webmail_upload") && !strings.Contains(query, "count(") && !strings.Contains(query, "draft_id"):
		if err := h.requireEmailAccountArg(args); err != nil {
			return nil, err
		}
		out := make([][]any, 0, len(h.fixture.uploads))
		for _, r := range h.fixture.uploads {
			out = append(out, []any{r.sha256, r.size})
		}
		return &fakeMigrateRows{rows: out}, nil
	case strings.Contains(query, "FROM webmail_upload") && strings.Contains(query, "draft_id"):
		draftID, err := h.requireDraftAttachmentArgs(args)
		if err != nil {
			return nil, err
		}
		attachments := h.fixture.draftAttachments[draftID]
		out := make([][]any, 0, len(attachments))
		for _, r := range attachments {
			out = append(out, []any{r.BlobID, r.SHA256, r.Filename, r.MIME, r.Size})
		}
		return &fakeMigrateRows{rows: out}, nil
	case strings.Contains(query, "FROM webmail_draft") && !strings.Contains(query, "count("):
		if err := h.requireEmailAccountArg(args); err != nil {
			return nil, err
		}
		out := make([][]any, 0, len(h.fixture.drafts))
		for _, r := range h.fixture.drafts {
			rawAttachments, err := draftAttachmentRefsJSON(h.fixture.draftAttachments[r.id])
			if err != nil {
				return nil, err
			}
			out = append(out, []any{r.id, r.ownerEmail, r.toAddrs, r.ccAddrs, r.bccAddrs,
				r.subject, r.bodyText, r.bodyHTML, r.inReplyTo, r.threadRefs,
				rawAttachments, r.updatedAt})
		}
		return &fakeMigrateRows{rows: out}, nil
	}
	return nil, fmt.Errorf("harness: unexpected query: %s", query)
}

func (h *harnessDB) QueryRowContext(_ context.Context, query string, args ...any) migrateRow {
	if strings.Contains(query, "FROM webmail_") {
		if err := h.requireEmailAccountArg(args); err != nil {
			return fakeMigrateRow{err: err}
		}
	}
	switch {
	case strings.Contains(query, "count(*) FROM webmail_addressbook"):
		return fakeMigrateRow{values: []any{int64(len(h.fixture.addressbooks))}}
	case strings.Contains(query, "count(*) FROM webmail_contact"):
		return fakeMigrateRow{values: []any{int64(len(h.fixture.contacts))}}
	case strings.Contains(query, "count(*) FROM webmail_recipient_history"):
		return fakeMigrateRow{values: []any{int64(len(h.fixture.recipients))}}
	case strings.Contains(query, "count(*) FROM webmail_calendar"):
		return fakeMigrateRow{values: []any{int64(len(h.fixture.calendars))}}
	case strings.Contains(query, "count(*) FROM webmail_event"):
		return fakeMigrateRow{values: []any{int64(len(h.fixture.events))}}
	case strings.Contains(query, "count(*) FROM webmail_upload"):
		return fakeMigrateRow{values: []any{int64(len(h.fixture.uploads))}}
	case strings.Contains(query, "count(*) FROM webmail_draft"):
		return fakeMigrateRow{values: []any{int64(len(h.fixture.drafts))}}
	}
	return fakeMigrateRow{err: fmt.Errorf("harness: unexpected row query: %s", query)}
}

func (h *harnessDB) requireEmailAccountArg(args []any) error {
	if h.fixture.emailAccountID == uuid.Nil {
		return nil
	}
	if len(args) < 1 {
		return errors.New("harness: missing email account argument")
	}
	got, ok := args[0].(uuid.UUID)
	if !ok {
		return fmt.Errorf("harness: email account argument has type %T, want uuid.UUID", args[0])
	}
	if got != h.fixture.emailAccountID {
		return fmt.Errorf("harness: email account argument = %s, want %s", got, h.fixture.emailAccountID)
	}
	return nil
}

func (h *harnessDB) requireDraftAttachmentArgs(args []any) (uuid.UUID, error) {
	if err := h.requireEmailAccountArg(args); err != nil {
		return uuid.Nil, err
	}
	if len(args) < 2 {
		return uuid.Nil, errors.New("harness: missing draft id argument")
	}
	draftID, ok := args[1].(uuid.UUID)
	if !ok {
		return uuid.Nil, fmt.Errorf("harness: draft id argument has type %T, want uuid.UUID", args[1])
	}
	return draftID, nil
}

func (h *harnessDB) ExecContext(_ context.Context, query string, args ...any) (migrateExecResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	switch {
	case strings.Contains(query, "INSERT INTO webmail_migration_ledger") && strings.Contains(query, "'running'"):
		kind, _ := args[2].(string)
		h.ledgerWrites[kind] = "running"
		if h.fixture.ledger == nil {
			h.fixture.ledger = map[string]migrationLedgerRow{}
		}
		h.fixture.ledger[kind] = migrationLedgerRow{kind: kind, status: "running"}
	case strings.Contains(query, "INSERT INTO webmail_migration_ledger") && strings.Contains(query, "'complete'"):
		kind, _ := args[2].(string)
		h.ledgerWrites[kind] = "complete"
		if h.fixture.ledger == nil {
			h.fixture.ledger = map[string]migrationLedgerRow{}
		}
		h.fixture.ledger[kind] = migrationLedgerRow{kind: kind, status: "complete"}
	case strings.Contains(query, "INSERT INTO webmail_migration_ledger") && strings.Contains(query, "'failed'"):
		kind, _ := args[2].(string)
		h.ledgerWrites[kind] = "failed"
		if h.fixture.ledger == nil {
			h.fixture.ledger = map[string]migrationLedgerRow{}
		}
		h.fixture.ledger[kind] = migrationLedgerRow{kind: kind, status: "failed"}
	case strings.Contains(query, "INSERT INTO node_events"):
		eventID, _ := args[1].(string)
		h.resyncEvents = append(h.resyncEvents, eventID)
	}
	return fakeMigrateExecResult{rowsAffected: 1}, nil
}

func (h *harnessDB) LockConn(_ context.Context) (migrateLockConn, error) {
	return &harnessLockConn{}, nil
}

type harnessLockConn struct{}

func (c *harnessLockConn) QueryRowContext(_ context.Context, _ string, _ ...any) migrateRow {
	return fakeMigrateRow{values: []any{true}}
}

func (c *harnessLockConn) Close() error { return nil }

func sampleVCard(uid, name string) []byte {
	return []byte(fmt.Sprintf("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:%s\r\nFN:%s\r\nEND:VCARD\r\n", uid, name))
}

func sampleICal(uid string) []byte {
	return []byte(fmt.Sprintf("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:%s\r\nDTSTART:20260101T100000Z\r\nDTEND:20260101T110000Z\r\nSUMMARY:test\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n", uid))
}

func draftAttachmentRefsJSON(attachments []draftAttachment) ([]byte, error) {
	refs := make([]draftAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		refs = append(refs, draftAttachment{
			BlobID:   attachment.BlobID,
			Filename: attachment.Filename,
			MIME:     attachment.MIME,
			Size:     attachment.Size,
		})
	}
	raw, err := json.Marshal(refs)
	if err != nil {
		return nil, fmt.Errorf("harness: marshal draft attachments: %w", err)
	}
	return raw, nil
}

func newDefaultHarnessFixture(t *testing.T) (*harnessFixture, migrateTarget, string) {
	t.Helper()
	mb := newApplyTarget()
	mb.mailbox = "alice@example.org"
	draftID := uuid.New()
	blobID := uuid.New()
	uploadBody := []byte("attachment-body")
	uploadHash := sha256Hex(uploadBody)
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, uploadHash[:2]), 0o750); err != nil {
		t.Fatalf("mkdir shard: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, uploadHash[:2], uploadHash), uploadBody, 0o600); err != nil {
		t.Fatalf("write blob: %v", err)
	}
	attachmentRef := draftAttachment{
		BlobID:   blobID,
		Filename: "fixture.txt",
		MIME:     "text/plain",
		Size:     int64(len(uploadBody)),
	}
	attachmentRow := attachmentRef
	attachmentRow.SHA256 = uploadHash
	fx := &harnessFixture{
		emailAccountID: mb.id,
		addressbooks:   []addressbookRow{{slug: "team", name: "Team", description: "team contacts"}},
		contacts:       []contactRow{{addressbookSlug: "team", resourceName: "bob.vcf", rawVCard: sampleVCard("bob-uid", "Bob")}},
		recipients:     []recipientRow{{email: "carol@example.org", displayName: "Carol", hitCount: 3, lastSeenAt: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)}},
		calendars:      []calendarRow{{slug: "work", name: "Work", description: "", color: "#1e88e5", timezone: "UTC"}},
		events:         []eventRow{{calendarSlug: "work", resourceName: "evt.ics", rawICal: sampleICal("evt-1")}},
		uploads:        []uploadRow{{sha256: uploadHash, size: int64(len(uploadBody))}},
		drafts: []draftRow{{
			id: draftID, ownerEmail: "alice@example.org",
			toAddrs: []string{"bob@example.org"},
			ccAddrs: []string{}, bccAddrs: []string{},
			subject:    "Hello",
			bodyText:   "Body",
			bodyHTML:   "",
			inReplyTo:  sql.NullString{},
			threadRefs: sql.NullString{},
			updatedAt:  time.Date(2026, 5, 28, 8, 0, 0, 0, time.UTC),
		}},
		draftAttachments: map[uuid.UUID][]draftAttachment{draftID: {attachmentRow}},
	}
	return fx, mb, dataDir
}

func TestEndToEndApplyCoversEveryKind(t *testing.T) {
	fx, mb, dataDir := newDefaultHarnessFixture(t)
	t.Setenv("WEBMAIL_DATA_DIR", dataDir)
	db := newHarnessDB(fx)
	agent := &stubAgent{}
	var stdout bytes.Buffer

	for _, fn := range applyKindOrder {
		if err := fn(context.Background(), db, agent, mb, fx.ledger, &stdout); err != nil {
			t.Fatalf("kind error: %v", err)
		}
	}

	wantKinds := []string{"addressbook", "contact", "recipient", "calendar", "event", "upload", "draft"}
	for _, kind := range wantKinds {
		if got := db.ledgerWrites[kind]; got != "complete" {
			t.Fatalf("kind %s ledger state = %q, want complete", kind, got)
		}
	}
	if len(agent.createCalls) != 1 {
		t.Fatalf("addressbook create count = %d, want 1", len(agent.createCalls))
	}
	if len(agent.putCalls) != 1 {
		t.Fatalf("contact put count = %d, want 1", len(agent.putCalls))
	}
	if len(agent.appendCalls) != 1 {
		t.Fatalf("recipient append count = %d, want 1", len(agent.appendCalls))
	}
	if len(agent.createCalendarCalls) != 1 {
		t.Fatalf("calendar create count = %d, want 1", len(agent.createCalendarCalls))
	}
	if len(agent.putEventCalls) != 1 {
		t.Fatalf("event put count = %d, want 1", len(agent.putEventCalls))
	}
	if len(agent.uploadStreams) != 1 {
		t.Fatalf("upload stream count = %d, want 1", len(agent.uploadStreams))
	}
	if len(agent.importDraftCalls) != 1 {
		t.Fatalf("draft import count = %d, want 1", len(agent.importDraftCalls))
	}
	wantAttachment := fx.draftAttachments[fx.drafts[0].id][0]
	gotDraft := agent.importDraftCalls[0]
	gotHashes := gotDraft.GetAttachmentSha256()
	if len(gotHashes) != 1 || gotHashes[0] != wantAttachment.SHA256 {
		t.Fatalf("draft attachment hashes = %#v, want [%s]", gotHashes, wantAttachment.SHA256)
	}
	if !bytes.Contains(gotDraft.GetMimeBody(), []byte(`Content-Disposition: attachment; filename="fixture.txt"`)) {
		t.Fatalf("draft MIME missing attachment stub:\n%s", gotDraft.GetMimeBody())
	}
	// addressbook + contact + recipient + draft kinds emit resync events
	// (calendar, event, upload do not -- no panel projection table).
	if got := len(db.resyncEvents); got != 4 {
		t.Fatalf("resync event count = %d, want 4 (addressbook, contact, recipient, draft)", got)
	}
}

func TestEndToEndApplyIsIdempotent(t *testing.T) {
	fx, mb, dataDir := newDefaultHarnessFixture(t)
	t.Setenv("WEBMAIL_DATA_DIR", dataDir)
	db := newHarnessDB(fx)
	agent := &stubAgent{}
	var stdout bytes.Buffer

	// First pass.
	for _, fn := range applyKindOrder {
		if err := fn(context.Background(), db, agent, mb, fx.ledger, &stdout); err != nil {
			t.Fatalf("first pass kind error: %v", err)
		}
	}
	priorAgentCalls := len(agent.createCalls) + len(agent.putCalls) + len(agent.appendCalls) +
		len(agent.createCalendarCalls) + len(agent.putEventCalls) + len(agent.uploadStreams) + len(agent.importDraftCalls)

	// Second pass: ledger is now complete; every handler must skip.
	for _, fn := range applyKindOrder {
		if err := fn(context.Background(), db, agent, mb, fx.ledger, &stdout); err != nil {
			t.Fatalf("second pass kind error: %v", err)
		}
	}
	currentAgentCalls := len(agent.createCalls) + len(agent.putCalls) + len(agent.appendCalls) +
		len(agent.createCalendarCalls) + len(agent.putEventCalls) + len(agent.uploadStreams) + len(agent.importDraftCalls)
	if currentAgentCalls != priorAgentCalls {
		t.Fatalf("idempotent re-run made %d more agent calls (was %d, now %d)", currentAgentCalls-priorAgentCalls, priorAgentCalls, currentAgentCalls)
	}
}

func TestEndToEndApplyResumesAfterCrashedAddressbook(t *testing.T) {
	fx, mb, dataDir := newDefaultHarnessFixture(t)
	t.Setenv("WEBMAIL_DATA_DIR", dataDir)
	// Seed ledger as if addressbook completed but contact never started.
	fx.ledger = map[string]migrationLedgerRow{
		"addressbook": {kind: "addressbook", status: "complete"},
	}
	db := newHarnessDB(fx)
	agent := &stubAgent{}
	var stdout bytes.Buffer
	for _, fn := range applyKindOrder {
		if err := fn(context.Background(), db, agent, mb, fx.ledger, &stdout); err != nil {
			t.Fatalf("resume error: %v", err)
		}
	}
	if len(agent.createCalls) != 0 {
		t.Fatalf("addressbook must skip after resume; got %d calls", len(agent.createCalls))
	}
	if len(agent.putCalls) != 1 {
		t.Fatalf("contact must run after resume; got %d calls", len(agent.putCalls))
	}
	for _, kind := range []string{"contact", "recipient", "calendar", "event", "upload", "draft"} {
		if db.ledgerWrites[kind] != "complete" {
			t.Fatalf("kind %s ledger = %q, want complete", kind, db.ledgerWrites[kind])
		}
	}
}

func TestEndToEndApplyHaltsOnAgentConflict(t *testing.T) {
	fx, mb, dataDir := newDefaultHarnessFixture(t)
	t.Setenv("WEBMAIL_DATA_DIR", dataDir)
	db := newHarnessDB(fx)
	agent := &stubAgent{createErr: status.Error(codes.FailedPrecondition, "addressbook conflict")}
	var stdout bytes.Buffer

	var err error
	for _, fn := range applyKindOrder {
		err = fn(context.Background(), db, agent, mb, fx.ledger, &stdout)
		if err != nil {
			break
		}
	}
	if err == nil {
		t.Fatal("agent conflict must propagate")
	}
	if db.ledgerWrites["addressbook"] != "failed" {
		t.Fatalf("addressbook ledger = %q, want failed", db.ledgerWrites["addressbook"])
	}
	subsequentCalls := len(agent.putCalls) + len(agent.appendCalls) + len(agent.createCalendarCalls) +
		len(agent.putEventCalls) + len(agent.uploadStreams) + len(agent.importDraftCalls)
	if subsequentCalls != 0 {
		t.Fatalf("subsequent agent calls after conflict = %d, want 0", subsequentCalls)
	}
	for _, kind := range []string{"contact", "recipient", "calendar", "event", "upload", "draft"} {
		if _, ok := db.ledgerWrites[kind]; ok {
			t.Fatalf("kind %s ran after addressbook conflict", kind)
		}
	}
}

func TestEndToEndDryRunCountsEveryKind(t *testing.T) {
	fx, mb, _ := newDefaultHarnessFixture(t)
	db := newHarnessDB(fx)
	var stdout bytes.Buffer
	if err := runMigrateDryRun(context.Background(), db, mb, &stdout); err != nil {
		t.Fatalf("dry-run err: %v", err)
	}
	out := stdout.String()
	for kind, want := range map[string]int{
		"addressbook": 1, "contact": 1, "recipient": 1,
		"calendar": 1, "event": 1, "upload": 1, "draft": 1,
	} {
		needle := fmt.Sprintf("%-12s rows=%d", kind, want)
		if !strings.Contains(out, needle) {
			t.Fatalf("dry-run output missing %q\nout:\n%s", needle, out)
		}
	}
}
