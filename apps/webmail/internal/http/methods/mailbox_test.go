package methods

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// fakeMailboxes returns a fixed list and optional error so the
// happy-path and error-path tests can share one implementation.
type fakeMailboxes struct {
	items []Mailbox
	err   error
}

func (f fakeMailboxes) ListMailboxes(_ context.Context) ([]Mailbox, error) {
	return f.items, f.err
}

type countingMailboxes struct {
	calls int
}

func (f *countingMailboxes) ListMailboxes(_ context.Context) ([]Mailbox, error) {
	f.calls++
	return []Mailbox{{ID: "mbox-inbox", Name: "INBOX"}}, nil
}

// fakeState returns a fixed state token. The Phase-1 state token is
// opaque -- the tests just round-trip whatever the lister produced.
type fakeState struct {
	token string
	err   error
}

func (f fakeState) CurrentState(_ context.Context) (string, error) {
	return f.token, f.err
}

type countingState struct {
	calls int
	token string
}

func (f *countingState) CurrentState(_ context.Context) (string, error) {
	f.calls++
	return f.token, nil
}

func mailboxSessionContext(t *testing.T) context.Context {
	t.Helper()
	return contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: uuid.New(), OwnerEmail: "user@example.com"})
}

func TestMailboxGetHappyPath(t *testing.T) {
	boxes := []Mailbox{
		{ID: "mbox-aaa111", Name: "INBOX", Role: "inbox", Total: 12, Unread: 3, SpecialUse: "inbox"},
		{ID: "mbox-bbb222", Name: "Sent", Role: "sent", Total: 7, Unread: 0, SpecialUse: "sent"},
	}
	h := MailboxGet(fakeMailboxes{items: boxes}, fakeState{token: "state-1"})
	out, err := h(mailboxSessionContext(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, ok := out.(MailboxGetOut)
	if !ok {
		t.Fatalf("expected MailboxGetOut, got %T", out)
	}
	if len(body.List) != 2 {
		t.Fatalf("expected 2 mailboxes, got %d", len(body.List))
	}
	if body.State != "state-1" {
		t.Fatalf("expected state token in response, got %q", body.State)
	}
	encoded, _ := json.Marshal(body)
	if !strings.Contains(string(encoded), `"id":"mbox-aaa111"`) {
		t.Fatalf("missing slug in JSON: %s", encoded)
	}
}

func TestMailboxGetMissingSessionReturnsUnauthenticated(t *testing.T) {
	lister := &countingMailboxes{}
	h := MailboxGet(lister, fakeState{token: "state-1"})
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated problem, got %v", err)
	}
	if lister.calls != 0 {
		t.Fatalf("missing session should not reach lister, got %d calls", lister.calls)
	}
}

func TestMailboxGetNormalizesWireShape(t *testing.T) {
	boxes := []Mailbox{
		{ID: "Projects/2026", Name: "Projects/2026", Total: 5, Unread: 1},
		{ID: "", Name: "Sent", SpecialUse: "sent"},
	}
	h := MailboxGet(fakeMailboxes{items: boxes}, fakeState{token: "state-1"})
	out, err := h(mailboxSessionContext(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(MailboxGetOut)
	if got, want := body.List[0].ID, MailboxSlug("Projects/2026"); got != want {
		t.Fatalf("unsafe id was not slugged: got %q want %q", got, want)
	}
	if body.List[0].Role != "other" {
		t.Fatalf("empty role should normalize to other, got %q", body.List[0].Role)
	}
	if body.List[1].Role != "sent" {
		t.Fatalf("special_use should fill role, got %q", body.List[1].Role)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded), `"imap_path"`) {
		t.Fatalf("wire shape must not expose raw IMAP paths: %s", encoded)
	}
	if strings.Contains(string(encoded), `"id":"Projects/2026"`) {
		t.Fatalf("wire id must be path-safe: %s", encoded)
	}
}

func TestMailboxGetIgnoresFilterArgs(t *testing.T) {
	// The handler returns the full list; the test pins the contract so a
	// future filtered implementation updates the spec and test together.
	boxes := []Mailbox{{ID: "mbox-aaa111", Name: "INBOX"}}
	h := MailboxGet(fakeMailboxes{items: boxes}, fakeState{token: "state-1"})
	raw := json.RawMessage(`{"ids":["mbox-xxx"],"properties":["name"]}`)
	out, err := h(mailboxSessionContext(t), raw)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(MailboxGetOut)
	if len(body.List) != 1 || body.List[0].ID != "mbox-aaa111" {
		t.Fatalf("expected unfiltered list, got %+v", body.List)
	}
}

func TestMailboxGetListerError(t *testing.T) {
	h := MailboxGet(fakeMailboxes{err: errors.New("imap down")}, fakeState{token: "state-1"})
	_, err := h(mailboxSessionContext(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected error from lister")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestMailboxGetStateError(t *testing.T) {
	h := MailboxGet(fakeMailboxes{items: []Mailbox{{ID: "mbox-inbox", Name: "INBOX"}}}, fakeState{err: errors.New("state down")})
	_, err := h(mailboxSessionContext(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected state error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestMailboxGetMissingLister(t *testing.T) {
	h := MailboxGet(nil, fakeState{token: "x"})
	_, err := h(mailboxSessionContext(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected wiring error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestMailboxGetBadJSON(t *testing.T) {
	h := MailboxGet(fakeMailboxes{}, fakeState{token: "x"})
	_, err := h(mailboxSessionContext(t), json.RawMessage(`not json`))
	if err == nil {
		t.Fatal("expected decode error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
}

func TestMailboxChangesEmptySince(t *testing.T) {
	// Empty since_state is treated as a "what is the current state?"
	// probe -- the handler returns the current token with empty diff
	// sets so the SPA can prime its local sync state.
	h := MailboxChanges(fakeState{token: "state-now"})
	out, err := h(mailboxSessionContext(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("changes: %v", err)
	}
	body, ok := out.(MailboxChangesOut)
	if !ok {
		t.Fatalf("expected MailboxChangesOut, got %T", out)
	}
	if body.NewState != "state-now" {
		t.Fatalf("expected NewState to be the current token, got %q", body.NewState)
	}
	if body.OldState != "" {
		t.Fatalf("expected empty OldState on probe, got %q", body.OldState)
	}
	if len(body.Created) != 0 || len(body.Updated) != 0 || len(body.Destroyed) != 0 {
		t.Fatalf("expected empty diff sets, got created=%v updated=%v destroyed=%v",
			body.Created, body.Updated, body.Destroyed)
	}
}

func TestMailboxChangesMissingSessionReturnsUnauthenticated(t *testing.T) {
	state := &countingState{token: "state-now"}
	h := MailboxChanges(state)
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated problem, got %v", err)
	}
	if state.calls != 0 {
		t.Fatalf("missing session should not reach state provider, got %d calls", state.calls)
	}
}

func TestMailboxChangesNonEmptySinceReturnsNotImplemented(t *testing.T) {
	// The handler cannot compute CONDSTORE-style diffs yet; it must return
	// the spec-defined "notImplemented" problem so the SPA falls back to a
	// full refresh.
	h := MailboxChanges(fakeState{token: "state-now"})
	_, err := h(mailboxSessionContext(t), json.RawMessage(`{"since_state":"state-old"}`))
	if err == nil {
		t.Fatal("expected notImplemented error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *Problem, got %T: %v", err, err)
	}
	if p.Type != "urn:phpanel:webmail:problem:notImplemented" {
		t.Fatalf("expected notImplemented type, got %q", p.Type)
	}
	if p.Status != 501 {
		t.Fatalf("expected 501 status, got %d", p.Status)
	}
}

func TestMailboxChangesMissingState(t *testing.T) {
	h := MailboxChanges(nil)
	_, err := h(mailboxSessionContext(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected wiring error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestMailboxChangesStateError(t *testing.T) {
	// State.CurrentState failure on the empty-since probe path must
	// return a 500 problem so the SPA can show a transient error and
	// retry, rather than silently presenting a stale token.
	h := MailboxChanges(fakeState{err: errors.New("imap select failed")})
	_, err := h(mailboxSessionContext(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected state error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestMailboxSlugStableAndPathSafe(t *testing.T) {
	got := MailboxSlug("INBOX")
	want := MailboxSlug("INBOX")
	if got != want {
		t.Fatalf("slug must be deterministic: %q vs %q", got, want)
	}
	if !strings.HasPrefix(got, "mbox-") {
		t.Fatalf("slug must start with mbox-: %q", got)
	}
	if len(got) != len("mbox-")+12 {
		t.Fatalf("expected slug length 17, got %d (%q)", len(got), got)
	}
	// Path-safe characters only: base64url alphabet plus '-' and the
	// fixed "mbox-" prefix. URL-encoding would change anything else.
	for _, r := range got {
		safe := r == '-' || r == '_' ||
			(r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9')
		if !safe {
			t.Fatalf("slug character %q is not path-safe", r)
		}
	}
	other := MailboxSlug("Sent")
	if other == got {
		t.Fatalf("distinct names should produce distinct slugs: %q == %q", got, other)
	}
}
