package methods

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

// fakeStreamTokenMinter records the claims handed to Mint so tests
// can assert the handler forwarded the session + mailbox correctly.
type fakeStreamTokenMinter struct {
	calls    int
	received push.StreamClaims
	out      string
	err      error
}

func (f *fakeStreamTokenMinter) Mint(c push.StreamClaims) (string, error) {
	f.calls++
	f.received = c
	if f.err != nil {
		return "", f.err
	}
	if f.out != "" {
		return f.out, nil
	}
	return "tok", nil
}

type fakeStreamTokenMailboxes struct {
	calls int
	items []Mailbox
	err   error
}

func (f *fakeStreamTokenMailboxes) ListMailboxes(_ context.Context) ([]Mailbox, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if f.items != nil {
		return f.items, nil
	}
	return []Mailbox{{ID: "mbox-inbox", Name: "INBOX"}}, nil
}

func TestEventStreamTokenCreate_HappyPath(t *testing.T) {
	minter := &fakeStreamTokenMinter{out: "tok-1"}
	h := EventStreamTokenCreate(minter, &fakeStreamTokenMailboxes{})
	raw, _ := json.Marshal(map[string]string{"mailbox_id": "mbox-inbox"})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("handler: %v", err)
	}
	body, ok := out.(EventStreamTokenCreateOut)
	if !ok {
		t.Fatalf("expected EventStreamTokenCreateOut, got %T", out)
	}
	if body.Token != "tok-1" {
		t.Fatalf("token mismatch: %q", body.Token)
	}
	if body.ExpiresAt.IsZero() {
		t.Fatal("expected expires_at stamp")
	}
	if !body.ExpiresAt.Equal(minter.received.Exp) {
		t.Fatalf("expires_at %s did not match sealed exp %s", body.ExpiresAt, minter.received.Exp)
	}
	if minter.received.MailboxID != "mbox-inbox" {
		t.Fatalf("mailbox not forwarded: %+v", minter.received)
	}
	if minter.received.SessionID == uuid.Nil || minter.received.EmailAccountID == uuid.Nil {
		t.Fatalf("session/account not forwarded: %+v", minter.received)
	}
}

func TestEventStreamTokenCreate_MissingMailbox(t *testing.T) {
	mailboxes := &fakeStreamTokenMailboxes{}
	minter := &fakeStreamTokenMinter{}
	h := EventStreamTokenCreate(minter, mailboxes)
	_, err := h(emailSessionContext(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
	if mailboxes.calls != 0 || minter.calls != 0 {
		t.Fatalf("missing mailbox should not reach dependencies, mailboxes=%d minter=%d", mailboxes.calls, minter.calls)
	}
}

func TestEventStreamTokenCreate_NonCanonicalMailbox(t *testing.T) {
	mailboxes := &fakeStreamTokenMailboxes{}
	minter := &fakeStreamTokenMinter{}
	h := EventStreamTokenCreate(minter, mailboxes)
	raw, _ := json.Marshal(map[string]string{"mailbox_id": "INBOX"})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected canonical-id rejection")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400, got %v", err)
	}
	if mailboxes.calls != 0 || minter.calls != 0 {
		t.Fatalf("non-canonical mailbox should not reach dependencies, mailboxes=%d minter=%d", mailboxes.calls, minter.calls)
	}
}

func TestEventStreamTokenCreate_UnknownMailbox(t *testing.T) {
	mailboxes := &fakeStreamTokenMailboxes{items: []Mailbox{{ID: "mbox-inbox", Name: "INBOX"}}}
	minter := &fakeStreamTokenMinter{}
	h := EventStreamTokenCreate(minter, mailboxes)
	raw, _ := json.Marshal(map[string]string{"mailbox_id": "mbox-missing"})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected unknown-mailbox rejection")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400, got %v", err)
	}
	if minter.calls != 0 {
		t.Fatalf("unknown mailbox should not mint token, calls=%d", minter.calls)
	}
}

func TestEventStreamTokenCreate_NormalizesMailboxListBeforeLookup(t *testing.T) {
	mailboxID := MailboxSlug("Projects/2026")
	minter := &fakeStreamTokenMinter{}
	h := EventStreamTokenCreate(minter, &fakeStreamTokenMailboxes{
		items: []Mailbox{{ID: "Projects/2026", Name: "Projects/2026"}},
	})
	raw, _ := json.Marshal(map[string]string{"mailbox_id": mailboxID})
	if _, err := h(emailSessionContext(t), raw); err != nil {
		t.Fatalf("handler: %v", err)
	}
	if minter.received.MailboxID != mailboxID {
		t.Fatalf("mailbox not forwarded: %+v", minter.received)
	}
}

func TestEventStreamTokenCreate_MailboxListError(t *testing.T) {
	minter := &fakeStreamTokenMinter{}
	h := EventStreamTokenCreate(minter, &fakeStreamTokenMailboxes{err: errors.New("imap down")})
	raw, _ := json.Marshal(map[string]string{"mailbox_id": "mbox-inbox"})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected list error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500, got %v", err)
	}
	if strings.Contains(err.Error(), "imap down") {
		t.Fatalf("internal error leaked mailbox detail: %v", err)
	}
	if minter.calls != 0 {
		t.Fatalf("mailbox list error should not mint token, calls=%d", minter.calls)
	}
}

func TestEventStreamTokenCreate_MissingSession(t *testing.T) {
	h := EventStreamTokenCreate(&fakeStreamTokenMinter{}, &fakeStreamTokenMailboxes{})
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated")
	}
}

func TestEventStreamTokenCreate_BadJSON(t *testing.T) {
	h := EventStreamTokenCreate(&fakeStreamTokenMinter{}, &fakeStreamTokenMailboxes{})
	_, err := h(emailSessionContext(t), json.RawMessage(`not json`))
	if err == nil {
		t.Fatal("expected decode error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400, got %v", err)
	}
}

func TestEventStreamTokenCreate_MinterError(t *testing.T) {
	minter := &fakeStreamTokenMinter{err: errors.New("boom")}
	h := EventStreamTokenCreate(minter, &fakeStreamTokenMailboxes{})
	raw, _ := json.Marshal(map[string]string{"mailbox_id": "mbox-inbox"})
	_, err := h(emailSessionContext(t), raw)
	if err == nil {
		t.Fatal("expected internal error")
	}
	// Internal error must not leak the underlying minter message.
	if strings.Contains(err.Error(), "boom") {
		t.Fatalf("internal error leaked minter detail: %v", err)
	}
}
