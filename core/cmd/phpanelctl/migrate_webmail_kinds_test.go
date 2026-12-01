package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
)

type stubAgent struct {
	createCalls           []*agentv1.CreateAddressBookRequest
	putCalls              []*agentv1.PutContactRequest
	appendCalls           []*agentv1.AppendRecipientHistoryRequest
	createCalendarCalls   []*agentv1.CreateCalendarRequest
	putEventCalls         []*agentv1.PutEventRequest
	importDraftCalls      []*agentv1.ImportDraftRequest
	uploadStreams         []*fakeUploadClientStream
	createErr             error
	putErr                error
	appendErr             error
	createCalendarErr     error
	putEventErr           error
	importDraftErr        error
	importUploadOpenErr   error
	importUploadCloseErr  error
	importUploadCloseResp *agentv1.ImportUploadBlobResponse
}

type fakeUploadClientStream struct {
	ctx       context.Context
	sent      []*agentv1.ImportUploadBlobRequest
	closeErr  error
	closeResp *agentv1.ImportUploadBlobResponse
	closed    bool
}

func (f *fakeUploadClientStream) Send(m *agentv1.ImportUploadBlobRequest) error {
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeUploadClientStream) CloseAndRecv() (*agentv1.ImportUploadBlobResponse, error) {
	f.closed = true
	if f.closeErr != nil {
		return nil, f.closeErr
	}
	if f.closeResp != nil {
		return f.closeResp, nil
	}
	return &agentv1.ImportUploadBlobResponse{}, nil
}

func (f *fakeUploadClientStream) Header() (metadata.MD, error) { return nil, nil }
func (f *fakeUploadClientStream) Trailer() metadata.MD         { return nil }
func (f *fakeUploadClientStream) CloseSend() error             { return nil }
func (f *fakeUploadClientStream) Context() context.Context     { return f.ctx }
func (f *fakeUploadClientStream) SendMsg(m any) error          { return nil }
func (f *fakeUploadClientStream) RecvMsg(m any) error          { return nil }

func (s *stubAgent) CreateAddressBook(_ context.Context, req *agentv1.CreateAddressBookRequest, _ ...grpc.CallOption) (*agentv1.CreateAddressBookResponse, error) {
	s.createCalls = append(s.createCalls, req)
	if s.createErr != nil {
		return nil, s.createErr
	}
	return &agentv1.CreateAddressBookResponse{Slug: req.GetSlug()}, nil
}

func (s *stubAgent) PutContact(_ context.Context, req *agentv1.PutContactRequest, _ ...grpc.CallOption) (*agentv1.PutContactResponse, error) {
	s.putCalls = append(s.putCalls, req)
	if s.putErr != nil {
		return nil, s.putErr
	}
	return &agentv1.PutContactResponse{Etag: "etag"}, nil
}

func (s *stubAgent) AppendRecipientHistory(_ context.Context, req *agentv1.AppendRecipientHistoryRequest, _ ...grpc.CallOption) (*agentv1.AppendRecipientHistoryResponse, error) {
	s.appendCalls = append(s.appendCalls, req)
	if s.appendErr != nil {
		return nil, s.appendErr
	}
	return &agentv1.AppendRecipientHistoryResponse{Imported: uint64(len(req.GetEntries()))}, nil
}

func (s *stubAgent) CreateCalendar(_ context.Context, req *agentv1.CreateCalendarRequest, _ ...grpc.CallOption) (*agentv1.CreateCalendarResponse, error) {
	s.createCalendarCalls = append(s.createCalendarCalls, req)
	if s.createCalendarErr != nil {
		return nil, s.createCalendarErr
	}
	return &agentv1.CreateCalendarResponse{Slug: req.GetSlug()}, nil
}

func (s *stubAgent) PutEvent(_ context.Context, req *agentv1.PutEventRequest, _ ...grpc.CallOption) (*agentv1.PutEventResponse, error) {
	s.putEventCalls = append(s.putEventCalls, req)
	if s.putEventErr != nil {
		return nil, s.putEventErr
	}
	return &agentv1.PutEventResponse{Etag: "etag"}, nil
}

func (s *stubAgent) ImportUploadBlob(ctx context.Context, _ ...grpc.CallOption) (agentv1.AgentWebmailImportService_ImportUploadBlobClient, error) {
	if s.importUploadOpenErr != nil {
		return nil, s.importUploadOpenErr
	}
	stream := &fakeUploadClientStream{ctx: ctx, closeErr: s.importUploadCloseErr, closeResp: s.importUploadCloseResp}
	s.uploadStreams = append(s.uploadStreams, stream)
	return stream, nil
}

func (s *stubAgent) ImportDraft(_ context.Context, req *agentv1.ImportDraftRequest, _ ...grpc.CallOption) (*agentv1.ImportDraftResponse, error) {
	s.importDraftCalls = append(s.importDraftCalls, req)
	if s.importDraftErr != nil {
		return nil, s.importDraftErr
	}
	return &agentv1.ImportDraftResponse{Revision: "1:1"}, nil
}

func newApplyTarget() migrateTarget {
	return migrateTarget{
		id:        uuid.New(),
		accountID: uuid.New(),
		mailbox:   "alice@example.com",
		nodeID:    uuid.New(),
	}
}

func capturingExec(execs *[]execCall) func(context.Context, string, ...any) (migrateExecResult, error) {
	return func(_ context.Context, query string, args ...any) (migrateExecResult, error) {
		*execs = append(*execs, execCall{query: query, args: append([]any(nil), args...)})
		return fakeMigrateExecResult{rowsAffected: 1}, nil
	}
}

type execCall struct {
	query string
	args  []any
}

func TestApplyAddressbookKindSkipsWhenLedgerComplete(t *testing.T) {
	agent := &stubAgent{}
	var execs []execCall
	db := fakeMigrateDB{execFunc: capturingExec(&execs)}
	mb := newApplyTarget()
	ledger := map[string]migrationLedgerRow{"addressbook": {kind: "addressbook", status: "complete"}}
	var stdout bytes.Buffer

	require := func(cond bool, msg string) {
		t.Helper()
		if !cond {
			t.Fatal(msg)
		}
	}

	err := applyAddressbookKind(context.Background(), db, agent, mb, ledger, &stdout)
	require(err == nil, fmt.Sprintf("err = %v", err))
	require(len(agent.createCalls) == 0, "must not call agent when ledger complete")
	require(len(execs) == 0, "must not touch ledger when complete")
	require(strings.Contains(stdout.String(), "ledger=complete (skip)"), "stdout missing skip line")
}

func TestApplyAddressbookKindHappyPath(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{}
	var execs []execCall
	rows := &fakeMigrateRows{rows: [][]any{
		{"contacts", "Contacts", ""},
		{"team", "Team", "Shared work contacts"},
	}}
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer

	if err := applyAddressbookKind(context.Background(), db, agent, mb, nil, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := len(agent.createCalls); got != 2 {
		t.Fatalf("create calls = %d, want 2", got)
	}
	if agent.createCalls[1].GetSlug() != "team" {
		t.Fatalf("second slug = %q", agent.createCalls[1].GetSlug())
	}
	if agent.createCalls[1].GetDescription() != "Shared work contacts" {
		t.Fatalf("description not forwarded: %q", agent.createCalls[1].GetDescription())
	}
	// exec sequence: running, resync, complete. The ledger must not be
	// complete until the resync side effect is queued.
	if len(execs) != 3 {
		t.Fatalf("exec count = %d, want 3 (running, resync, complete). got %#v", len(execs), execs)
	}
	if !strings.Contains(execs[0].query, "status, started_at") {
		t.Fatalf("first exec not running ledger: %q", execs[0].query)
	}
	if !strings.Contains(execs[1].query, "INSERT INTO node_events") {
		t.Fatalf("second exec not resync event: %q", execs[1].query)
	}
	if !strings.Contains(execs[2].query, "'complete'") {
		t.Fatalf("third exec not complete ledger: %q", execs[2].query)
	}
}

func TestApplyAddressbookKindWritesFailedOnAgentError(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{createErr: status.Error(codes.FailedPrecondition, "duplicate slug")}
	var execs []execCall
	rows := &fakeMigrateRows{rows: [][]any{{"contacts", "Contacts", ""}}}
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer
	err := applyAddressbookKind(context.Background(), db, agent, mb, nil, &stdout)
	if err == nil {
		t.Fatal("agent error must propagate")
	}
	if !strings.Contains(err.Error(), "create addressbook") {
		t.Fatalf("error missing stage prefix: %v", err)
	}
	// running + failed exec only; no complete, no resync.
	if len(execs) != 2 {
		t.Fatalf("exec count = %d, want 2 (running, failed)", len(execs))
	}
	if !strings.Contains(execs[1].query, "'failed'") {
		t.Fatalf("second exec not failed ledger: %q", execs[1].query)
	}
	// last_error_code arg = code from gRPC status.
	if execs[1].args[3] != "failed_precondition" {
		t.Fatalf("last_error_code = %v, want failed_precondition", execs[1].args[3])
	}
}

func TestApplyContactKindForwardsRawVCard(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{}
	vcardBody := []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Bob\r\nEND:VCARD\r\n")
	rows := &fakeMigrateRows{rows: [][]any{
		{"team", "bob.vcf", vcardBody},
	}}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer
	if err := applyContactKind(context.Background(), db, agent, mb, nil, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := len(agent.putCalls); got != 1 {
		t.Fatalf("put calls = %d, want 1", got)
	}
	if string(agent.putCalls[0].GetVcard()) != string(vcardBody) {
		t.Fatal("vcard body not forwarded verbatim")
	}
	if agent.putCalls[0].GetResourceName() != "bob.vcf" {
		t.Fatalf("resource_name = %q", agent.putCalls[0].GetResourceName())
	}
	if agent.putCalls[0].GetAddressbookSlug() != "team" {
		t.Fatalf("addressbook_slug = %q", agent.putCalls[0].GetAddressbookSlug())
	}
}

func TestApplyContactKindDoesNotCompleteLedgerWhenResyncFails(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{}
	vcardBody := []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Bob\r\nEND:VCARD\r\n")
	rows := &fakeMigrateRows{rows: [][]any{
		{"team", "bob.vcf", vcardBody},
	}}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: func(_ context.Context, query string, args ...any) (migrateExecResult, error) {
			execs = append(execs, execCall{query: query, args: append([]any(nil), args...)})
			if strings.Contains(query, "INSERT INTO node_events") {
				return nil, errors.New("event insert failed")
			}
			return fakeMigrateExecResult{rowsAffected: 1}, nil
		},
	}
	var stdout bytes.Buffer
	err := applyContactKind(context.Background(), db, agent, mb, nil, &stdout)
	if err == nil {
		t.Fatal("resync failure must propagate")
	}
	if !strings.Contains(err.Error(), "emit resync contact") {
		t.Fatalf("error missing resync prefix: %v", err)
	}
	if got := len(agent.putCalls); got != 1 {
		t.Fatalf("put calls = %d, want 1", got)
	}
	for _, call := range execs {
		if strings.Contains(call.query, "'complete'") {
			t.Fatalf("ledger was marked complete after resync failure: %#v", execs)
		}
	}
}

func TestApplyRecipientKindBatchesAndPreservesCounters(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{}
	stamp := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	rowData := make([][]any, 0, recipientBatchSize+1)
	for i := 0; i < recipientBatchSize+1; i++ {
		email := fmt.Sprintf("bob%d@example.org", i)
		rowData = append(rowData, []any{email, "Bob", int64(i + 1), stamp})
	}
	rows := &fakeMigrateRows{rows: rowData}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer
	if err := applyRecipientKind(context.Background(), db, agent, mb, nil, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := len(agent.appendCalls); got != 2 {
		t.Fatalf("append batch count = %d, want 2 (200 + 1)", got)
	}
	if got := len(agent.appendCalls[0].GetEntries()); got != recipientBatchSize {
		t.Fatalf("first batch size = %d, want %d", got, recipientBatchSize)
	}
	if got := len(agent.appendCalls[1].GetEntries()); got != 1 {
		t.Fatalf("second batch size = %d, want 1", got)
	}
	// hit_count is preserved per row (legacy webmail_recipient_history hit_count).
	last := agent.appendCalls[1].GetEntries()[0]
	if last.GetHitCount() != uint64(recipientBatchSize+1) {
		t.Fatalf("tail hit_count = %d, want %d", last.GetHitCount(), recipientBatchSize+1)
	}
	if !last.GetLastSeenAt().AsTime().Equal(stamp) {
		t.Fatalf("last_seen_at lost: got %v want %v", last.GetLastSeenAt().AsTime(), stamp)
	}
}

func TestApplyRecipientKindWritesFailedOnAgentError(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{appendErr: errors.New("connection refused")}
	rows := &fakeMigrateRows{rows: [][]any{{"bob@example.org", "Bob", int64(1), time.Now().UTC()}}}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer
	err := applyRecipientKind(context.Background(), db, agent, mb, nil, &stdout)
	if err == nil {
		t.Fatal("agent error must propagate")
	}
	if !strings.Contains(err.Error(), "append recipient") {
		t.Fatalf("error missing stage prefix: %v", err)
	}
	if len(execs) != 2 || !strings.Contains(execs[1].query, "'failed'") {
		t.Fatalf("expected running + failed execs, got %#v", execs)
	}
	if execs[1].args[3] != "internal" {
		t.Fatalf("non-grpc error must map to internal, got %v", execs[1].args[3])
	}
}

func TestApplyCalendarKindSkipsWhenLedgerComplete(t *testing.T) {
	agent := &stubAgent{}
	var execs []execCall
	db := fakeMigrateDB{execFunc: capturingExec(&execs)}
	mb := newApplyTarget()
	ledger := map[string]migrationLedgerRow{"calendar": {kind: "calendar", status: "complete"}}
	var stdout bytes.Buffer

	if err := applyCalendarKind(context.Background(), db, agent, mb, ledger, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(agent.createCalendarCalls) != 0 {
		t.Fatal("must not call agent when ledger complete")
	}
	if len(execs) != 0 {
		t.Fatal("must not touch ledger when complete")
	}
	if !strings.Contains(stdout.String(), "ledger=complete (skip)") {
		t.Fatalf("stdout missing skip line: %q", stdout.String())
	}
}

func TestApplyCalendarKindHappyPath(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{}
	var execs []execCall
	rows := &fakeMigrateRows{rows: [][]any{
		{"default", "Default", "", "#1e88e5", "UTC"},
		{"team", "Team", "Shared work", "#cc0000", "Europe/Berlin"},
	}}
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer

	if err := applyCalendarKind(context.Background(), db, agent, mb, nil, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := len(agent.createCalendarCalls); got != 2 {
		t.Fatalf("create calls = %d, want 2", got)
	}
	if agent.createCalendarCalls[1].GetSlug() != "team" {
		t.Fatalf("second slug = %q", agent.createCalendarCalls[1].GetSlug())
	}
	if agent.createCalendarCalls[1].GetColor() != "#cc0000" {
		t.Fatalf("color not forwarded: %q", agent.createCalendarCalls[1].GetColor())
	}
	if agent.createCalendarCalls[1].GetTimezone() != "Europe/Berlin" {
		t.Fatalf("timezone not forwarded: %q", agent.createCalendarCalls[1].GetTimezone())
	}
	if len(execs) != 2 {
		t.Fatalf("exec count = %d, want 2 (running, complete). got %#v", len(execs), execs)
	}
	if !strings.Contains(execs[0].query, "status, started_at") {
		t.Fatalf("first exec not running ledger: %q", execs[0].query)
	}
	if strings.Contains(execs[1].query, "INSERT INTO node_events") {
		t.Fatalf("calendar kind must not emit unsupported resync event: %q", execs[1].query)
	}
	if !strings.Contains(execs[1].query, "'complete'") {
		t.Fatalf("second exec not complete ledger: %q", execs[1].query)
	}
}

func TestApplyCalendarKindWritesFailedOnAgentError(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{createCalendarErr: status.Error(codes.FailedPrecondition, "conflict")}
	var execs []execCall
	rows := &fakeMigrateRows{rows: [][]any{{"default", "Default", "", "#1e88e5", "UTC"}}}
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer
	err := applyCalendarKind(context.Background(), db, agent, mb, nil, &stdout)
	if err == nil {
		t.Fatal("agent error must propagate")
	}
	if !strings.Contains(err.Error(), "create calendar") {
		t.Fatalf("error missing stage prefix: %v", err)
	}
	if len(execs) != 2 {
		t.Fatalf("exec count = %d, want 2 (running, failed)", len(execs))
	}
	if !strings.Contains(execs[1].query, "'failed'") {
		t.Fatalf("second exec not failed ledger: %q", execs[1].query)
	}
	if execs[1].args[3] != "failed_precondition" {
		t.Fatalf("last_error_code = %v, want failed_precondition", execs[1].args[3])
	}
}

func TestApplyEventKindForwardsRawICal(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{}
	icalBody := []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:evt-1\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	rows := &fakeMigrateRows{rows: [][]any{
		{"default", "evt.ics", icalBody},
	}}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer
	if err := applyEventKind(context.Background(), db, agent, mb, nil, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := len(agent.putEventCalls); got != 1 {
		t.Fatalf("put calls = %d, want 1", got)
	}
	if string(agent.putEventCalls[0].GetIcal()) != string(icalBody) {
		t.Fatal("ical body not forwarded verbatim")
	}
	if agent.putEventCalls[0].GetResourceName() != "evt.ics" {
		t.Fatalf("resource_name = %q", agent.putEventCalls[0].GetResourceName())
	}
	if agent.putEventCalls[0].GetCalendarSlug() != "default" {
		t.Fatalf("calendar_slug = %q", agent.putEventCalls[0].GetCalendarSlug())
	}
	if len(execs) != 2 {
		t.Fatalf("exec count = %d, want 2 (running, complete). got %#v", len(execs), execs)
	}
	if strings.Contains(execs[1].query, "INSERT INTO node_events") {
		t.Fatalf("event kind must not emit unsupported resync event: %q", execs[1].query)
	}
	if !strings.Contains(execs[1].query, "'complete'") {
		t.Fatalf("second exec not complete ledger: %q", execs[1].query)
	}
}

func TestApplyEventKindSkipsWhenLedgerComplete(t *testing.T) {
	agent := &stubAgent{}
	var execs []execCall
	db := fakeMigrateDB{execFunc: capturingExec(&execs)}
	mb := newApplyTarget()
	ledger := map[string]migrationLedgerRow{"event": {kind: "event", status: "complete"}}
	var stdout bytes.Buffer

	if err := applyEventKind(context.Background(), db, agent, mb, ledger, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(agent.putEventCalls) != 0 {
		t.Fatal("must not call agent when ledger complete")
	}
	if len(execs) != 0 {
		t.Fatal("must not touch ledger when complete")
	}
	if !strings.Contains(stdout.String(), "ledger=complete (skip)") {
		t.Fatalf("stdout missing skip line: %q", stdout.String())
	}
}

func TestApplyEventKindWritesFailedOnAgentError(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{putEventErr: status.Error(codes.FailedPrecondition, "event body mismatch")}
	icalBody := []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nEND:VCALENDAR\r\n")
	rows := &fakeMigrateRows{rows: [][]any{{"default", "evt.ics", icalBody}}}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer
	err := applyEventKind(context.Background(), db, agent, mb, nil, &stdout)
	if err == nil {
		t.Fatal("agent error must propagate")
	}
	if !strings.Contains(err.Error(), "put event") {
		t.Fatalf("error missing stage prefix: %v", err)
	}
	if len(execs) != 2 || !strings.Contains(execs[1].query, "'failed'") {
		t.Fatalf("expected running + failed execs, got %#v", execs)
	}
	if execs[1].args[3] != "failed_precondition" {
		t.Fatalf("last_error_code = %v, want failed_precondition", execs[1].args[3])
	}
}

func TestLedgerErrorCodeMapping(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, ""},
		{status.Error(codes.InvalidArgument, "x"), "invalid_argument"},
		{status.Error(codes.FailedPrecondition, "x"), "failed_precondition"},
		{status.Error(codes.PermissionDenied, "x"), "permission_denied"},
		{status.Error(codes.Unavailable, "x"), "unavailable"},
		{status.Error(codes.DeadlineExceeded, "x"), "deadline_exceeded"},
		{status.Error(codes.Canceled, "x"), "canceled"},
		{status.Error(codes.Unknown, "x"), "internal"},
		{errors.New("plain"), "internal"},
	}
	for _, tc := range cases {
		got := ledgerErrorCode(tc.err)
		if got != tc.want {
			t.Errorf("ledgerErrorCode(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestEmitResyncEventIsIdempotentPerDay(t *testing.T) {
	mb := newApplyTarget()
	mb.mailbox = "Alice@Example.COM"
	var execs []execCall
	db := fakeMigrateDB{execFunc: capturingExec(&execs)}
	if err := emitResyncEvent(context.Background(), db, mb, "contact"); err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(execs) != 1 {
		t.Fatalf("exec count = %d, want 1", len(execs))
	}
	q := execs[0].query
	if !strings.Contains(q, "ON CONFLICT (node_id, event_id) DO NOTHING") {
		t.Fatalf("missing idempotent conflict clause: %q", q)
	}
	if !strings.Contains(q, "webmail.dav.resync_required") {
		t.Fatalf("event type not webmail.dav.resync_required: %q", q)
	}
	// args order: node_id, event_id, resource_id, metadata
	eventID, ok := execs[0].args[1].(string)
	if !ok || !strings.HasPrefix(eventID, "webmail.migrate.") {
		t.Fatalf("event_id = %v", execs[0].args[1])
	}
	if !strings.Contains(eventID, mb.id.String()) {
		t.Fatalf("event_id missing mailbox id: %s", eventID)
	}
	if !strings.Contains(eventID, "contact") {
		t.Fatalf("event_id missing kind: %s", eventID)
	}
	if got := execs[0].args[2]; got != "alice@example.com" {
		t.Fatalf("resource_id = %v, want lower-cased mailbox", got)
	}
	metadata, ok := execs[0].args[3].(string)
	if !ok {
		t.Fatalf("metadata arg has type %T", execs[0].args[3])
	}
	if !strings.Contains(metadata, `"mailbox":"alice@example.com"`) {
		t.Fatalf("metadata missing lower-cased mailbox: %s", metadata)
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func writeUploadFixture(t *testing.T, dataDir string, body []byte) string {
	t.Helper()
	hash := sha256Hex(body)
	dir := filepath.Join(dataDir, hash[:2])
	require := func(cond bool, msg string) {
		t.Helper()
		if !cond {
			t.Fatal(msg)
		}
	}
	require(os.MkdirAll(dir, 0o750) == nil, "mkdir shard")
	require(os.WriteFile(filepath.Join(dir, hash), body, 0o600) == nil, "write blob")
	return hash
}

func TestApplyUploadKindSkipsWhenLedgerComplete(t *testing.T) {
	agent := &stubAgent{}
	var execs []execCall
	db := fakeMigrateDB{execFunc: capturingExec(&execs)}
	mb := newApplyTarget()
	ledger := map[string]migrationLedgerRow{"upload": {kind: "upload", status: "complete"}}
	var stdout bytes.Buffer
	if err := applyUploadKind(context.Background(), db, agent, mb, ledger, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(agent.uploadStreams) != 0 {
		t.Fatal("must not call agent when ledger complete")
	}
	if len(execs) != 0 {
		t.Fatal("must not touch ledger when complete")
	}
}

func TestApplyUploadKindHappyPath(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("WEBMAIL_DATA_DIR", dataDir)
	body := []byte("attachment payload")
	hash := writeUploadFixture(t, dataDir, body)

	mb := newApplyTarget()
	agent := &stubAgent{}
	rows := &fakeMigrateRows{rows: [][]any{{hash, int64(len(body))}}}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
		execFunc: capturingExec(&execs),
	}
	var stdout bytes.Buffer
	if err := applyUploadKind(context.Background(), db, agent, mb, nil, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := len(agent.uploadStreams); got != 1 {
		t.Fatalf("upload streams = %d, want 1", got)
	}
	stream := agent.uploadStreams[0]
	if len(stream.sent) < 2 {
		t.Fatalf("stream sent = %d, want >= 2 (meta + chunk)", len(stream.sent))
	}
	meta := stream.sent[0].GetMetadata()
	if meta == nil || meta.GetSha256Hex() != hash {
		t.Fatalf("first message is not metadata or sha mismatch: %v", stream.sent[0])
	}
	if !stream.closed {
		t.Fatal("stream must be closed after import")
	}
	// running + complete only; no resync emit for upload.
	if len(execs) != 2 {
		t.Fatalf("exec count = %d, want 2 (running, complete). got %#v", len(execs), execs)
	}
}

func TestApplyUploadKindFailsWithoutDataDir(t *testing.T) {
	t.Setenv("WEBMAIL_DATA_DIR", "")
	mb := newApplyTarget()
	agent := &stubAgent{}
	rows := &fakeMigrateRows{rows: [][]any{}}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) { return rows, nil },
		execFunc:  capturingExec(&execs),
	}
	var stdout bytes.Buffer
	err := applyUploadKind(context.Background(), db, agent, mb, nil, &stdout)
	if err == nil {
		t.Fatal("missing WEBMAIL_DATA_DIR must fail")
	}
	if !strings.Contains(err.Error(), "WEBMAIL_DATA_DIR") {
		t.Fatalf("error missing env reference: %v", err)
	}
	// running + failed only.
	if len(execs) != 2 {
		t.Fatalf("exec count = %d, want 2 (running, failed)", len(execs))
	}
}

func TestApplyUploadKindFailsOnMissingBlobFile(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("WEBMAIL_DATA_DIR", dataDir)
	hash := sha256Hex([]byte("nope"))
	mb := newApplyTarget()
	agent := &stubAgent{}
	rows := &fakeMigrateRows{rows: [][]any{{hash, int64(4)}}}
	var execs []execCall
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) { return rows, nil },
		execFunc:  capturingExec(&execs),
	}
	var stdout bytes.Buffer
	err := applyUploadKind(context.Background(), db, agent, mb, nil, &stdout)
	if err == nil {
		t.Fatal("missing blob file must fail")
	}
	if !strings.Contains(err.Error(), "open blob") {
		t.Fatalf("error missing open-blob prefix: %v", err)
	}
}

func TestApplyDraftKindHappyPath(t *testing.T) {
	mb := newApplyTarget()
	agent := &stubAgent{}
	draftID := uuid.New()
	updatedAt := time.Date(2026, 5, 28, 9, 0, 0, 0, time.UTC)
	// Draft row scan order: id, owner_email, to_addrs, cc_addrs, bcc_addrs,
	// subject, body_text, body_html, in_reply_to, thread_refs, attachments, updated_at.
	rows := &fakeMigrateRows{rows: [][]any{{
		draftID, "alice@example.com",
		[]string{"bob@example.com"}, []string{}, []string{},
		"Hello", "Plain body", "", sql.NullString{}, sql.NullString{},
		[]byte("[]"), updatedAt,
	}}}
	queryCalls := 0
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, q string, _ ...any) (migrateRows, error) {
			queryCalls++
			if strings.Contains(q, "FROM webmail_draft") {
				return rows, nil
			}
			// attachments scan
			return &fakeMigrateRows{rows: [][]any{}}, nil
		},
		execFunc: capturingExec(new([]execCall)),
	}
	var stdout bytes.Buffer
	if err := applyDraftKind(context.Background(), db, agent, mb, nil, &stdout); err != nil {
		t.Fatalf("err: %v", err)
	}
	if got := len(agent.importDraftCalls); got != 1 {
		t.Fatalf("import draft calls = %d, want 1", got)
	}
	got := agent.importDraftCalls[0]
	if got.GetDraftId() != draftID.String() {
		t.Fatalf("draft_id = %q, want %q", got.GetDraftId(), draftID.String())
	}
	if !bytes.Contains(got.GetMimeBody(), []byte("X-PHPanel-Draft-ID: "+draftID.String())) {
		t.Fatalf("mime missing draft-id header: %q", got.GetMimeBody())
	}
	if !bytes.Contains(got.GetMimeBody(), []byte("Date: Thu, 28 May 2026 09:00:00 +0000")) {
		t.Fatalf("mime missing deterministic updated_at date: %q", got.GetMimeBody())
	}
}

func TestBuildDraftMIMEEmitsExpectedHeaders(t *testing.T) {
	draftID := uuid.New()
	body, err := buildDraftMIME(draftRow{
		id:               draftID,
		ownerEmail:       "alice@example.org",
		toAddrs:          []string{"bob@example.org"},
		ccAddrs:          []string{"carol@example.org"},
		bccAddrs:         []string{"dan@example.org"},
		subject:          "Hello world",
		bodyText:         "Body text",
		bodyHTML:         "<p>Body html</p>",
		attachmentHashes: []string{strings.Repeat("a", 64), strings.Repeat("b", 64)},
		attachments: []draftAttachment{
			{Filename: "a.txt", MIME: "text/plain", Size: 12, SHA256: strings.Repeat("a", 64)},
			{Filename: "b.bin", MIME: "application/octet-stream", Size: 34, SHA256: strings.Repeat("b", 64)},
		},
		updatedAt: time.Date(2026, 5, 28, 10, 11, 12, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	s := string(body)
	for _, want := range []string{
		"From: alice@example.org",
		"To: bob@example.org",
		"Cc: carol@example.org",
		"Bcc: dan@example.org",
		"X-PHPanel-Draft-ID: " + draftID.String(),
		"X-PHPanel-Attachment-SHA256: " + strings.Repeat("a", 64),
		"X-PHPanel-Attachment-SHA256: " + strings.Repeat("b", 64),
		"Content-Type: multipart/mixed",
		"Content-Transfer-Encoding: 8bit",
		"Content-Disposition: attachment; filename=\"a.txt\"",
		"X-PHPanel-Attachment-Size: 12",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("MIME body missing %q\nbody:\n%s", want, s)
		}
	}
}

func TestBuildDraftMIMEKeepsBodyReadableForDraftGetParser(t *testing.T) {
	body, err := buildDraftMIME(draftRow{
		id:         uuid.New(),
		ownerEmail: "alice@example.org",
		subject:    "Readable",
		bodyText:   "A=B\nC",
		updatedAt:  time.Date(2026, 5, 28, 10, 11, 12, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	s := string(body)
	if strings.Contains(s, "A=3DB") {
		t.Fatalf("body was quoted-printable encoded, which Draft/get does not decode:\n%s", s)
	}
	if !strings.Contains(s, "A=B\r\nC") {
		t.Fatalf("body did not keep readable CRLF-normalized text:\n%s", s)
	}
}

func TestBuildDraftMIMERejectsEmptyOwnerEmail(t *testing.T) {
	_, err := buildDraftMIME(draftRow{id: uuid.New()})
	if err == nil {
		t.Fatal("empty owner_email must fail")
	}
}

func TestBuildDraftMIMEIsDeterministicForSameDraft(t *testing.T) {
	draftID := uuid.New()
	d := draftRow{
		id:         draftID,
		ownerEmail: "alice@example.org",
		subject:    "Same",
		bodyText:   "Body",
		updatedAt:  time.Date(2026, 5, 28, 10, 11, 12, 0, time.UTC),
	}
	first, err := buildDraftMIME(d)
	if err != nil {
		t.Fatalf("first err: %v", err)
	}
	second, err := buildDraftMIME(d)
	if err != nil {
		t.Fatalf("second err: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("MIME body changed between builds:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

func TestBuildDraftMIMEStripsHeaderControls(t *testing.T) {
	draftID := uuid.New()
	hash := strings.Repeat("a", 64)
	body, err := buildDraftMIME(draftRow{
		id:               draftID,
		ownerEmail:       "alice@example.org\r\nX-Evil: yes",
		toAddrs:          []string{"bob@example.org\r\nX-Evil: yes"},
		subject:          "safe\r\nX-Evil: yes",
		bodyText:         "Body",
		attachmentHashes: []string{hash},
		attachments: []draftAttachment{{
			Filename: "report\r\nX-Evil: yes.txt",
			MIME:     "text/plain\r\nX-Evil: yes",
			Size:     1,
			SHA256:   hash,
		}},
		updatedAt: time.Date(2026, 5, 28, 10, 11, 12, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	s := string(body)
	if strings.Contains(s, "\r\nX-Evil: yes") {
		t.Fatalf("header injection was not stripped:\n%s", s)
	}
	if !strings.Contains(s, "Subject: safe X-Evil: yes") {
		t.Fatalf("subject controls were not collapsed:\n%s", s)
	}
	if !strings.Contains(s, "Content-Type: application/octet-stream;") {
		t.Fatalf("unsafe media type did not fall back:\n%s", s)
	}
	if !strings.Contains(s, "filename=\"report X-Evil: yes.txt\"") {
		t.Fatalf("filename controls were not collapsed:\n%s", s)
	}
}

func TestReadDraftAttachmentsPreservesJSONOrderAndMetadata(t *testing.T) {
	draftID := uuid.New()
	emailID := uuid.New()
	firstBlobID := uuid.New()
	secondBlobID := uuid.New()
	firstHash := strings.Repeat("b", 64)
	secondHash := strings.Repeat("a", 64)
	refs := []draftAttachment{
		{BlobID: firstBlobID, Filename: "first.txt", MIME: "text/plain", Size: 11},
		{BlobID: secondBlobID, Filename: "second.html", MIME: "text/html", Size: 22},
	}
	rows := &fakeMigrateRows{rows: [][]any{
		{secondBlobID, secondHash, "db-second", "application/octet-stream", int64(222)},
		{firstBlobID, firstHash, "db-first", "application/octet-stream", int64(111)},
	}}
	db := fakeMigrateDB{
		queryFunc: func(_ context.Context, _ string, _ ...any) (migrateRows, error) {
			return rows, nil
		},
	}
	got, err := readDraftAttachments(context.Background(), db, emailID, draftID, refs)
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("attachments = %d, want 2: %#v", len(got), got)
	}
	if got[0].SHA256 != firstHash || got[0].Filename != "first.txt" || got[0].MIME != "text/plain" || got[0].Size != 11 {
		t.Fatalf("first attachment not preserved from JSON order/metadata: %#v", got[0])
	}
	if got[1].SHA256 != secondHash || got[1].Filename != "second.html" || got[1].MIME != "text/html" || got[1].Size != 22 {
		t.Fatalf("second attachment not preserved from JSON order/metadata: %#v", got[1])
	}
}

func TestParseDraftAttachmentsRejectsMalformedJSON(t *testing.T) {
	_, err := parseDraftAttachments(uuid.New(), []byte(`{"blob_id":`))
	if err == nil {
		t.Fatal("malformed attachments JSON must fail")
	}
}

func TestParseDraftAttachmentsRejectsEmptyBlobID(t *testing.T) {
	raw, err := json.Marshal([]draftAttachment{{Filename: "missing.txt"}})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	_, err = parseDraftAttachments(uuid.New(), raw)
	if err == nil {
		t.Fatal("empty blob_id must fail")
	}
}
