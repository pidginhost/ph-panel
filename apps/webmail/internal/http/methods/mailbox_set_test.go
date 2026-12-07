package methods

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

type fakeMailboxManager struct {
	created    []MailboxCreate
	renamed    [][2]string
	destroyed  []string
	createErr  error
	renameErr  error
	destroyErr error
}

func (f *fakeMailboxManager) CreateMailbox(_ context.Context, name, parentID string) (Mailbox, error) {
	f.created = append(f.created, MailboxCreate{Name: name, ParentID: parentID})
	if f.createErr != nil {
		return Mailbox{}, f.createErr
	}
	full := name
	if parentID != "" {
		full = parentID + "/" + name
	}
	return Mailbox{ID: MailboxSlug(full), Name: full, Role: "other"}, nil
}

func (f *fakeMailboxManager) RenameMailbox(_ context.Context, id, newName string) (Mailbox, error) {
	f.renamed = append(f.renamed, [2]string{id, newName})
	if f.renameErr != nil {
		return Mailbox{}, f.renameErr
	}
	return Mailbox{ID: MailboxSlug(newName), Name: newName, Role: "other"}, nil
}

func (f *fakeMailboxManager) DestroyMailbox(_ context.Context, id string) error {
	f.destroyed = append(f.destroyed, id)
	return f.destroyErr
}

func sessionCtx(t *testing.T) context.Context {
	t.Helper()
	return contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "a@b.c",
	})
}

func callMailboxSet(t *testing.T, mgr MailboxManager, args string) MailboxSetOut {
	t.Helper()
	res, err := MailboxSet(mgr)(sessionCtx(t), json.RawMessage(args))
	if err != nil {
		t.Fatalf("MailboxSet: %v", err)
	}
	out, ok := res.(MailboxSetOut)
	if !ok {
		t.Fatalf("unexpected result type %T", res)
	}
	return out
}

func TestMailboxSetCreateRenameDestroy(t *testing.T) {
	mgr := &fakeMailboxManager{}
	out := callMailboxSet(t, mgr,
		`{"create":{"t1":{"name":"2026","parent_id":"mbox-work"}},`+
			`"update":{"mbox-old":{"name":"Renamed"}},`+
			`"destroy":["mbox-dead"]}`)

	if box, ok := out.Created["t1"]; !ok || box.Name != "mbox-work/2026" {
		t.Fatalf("create result wrong: %+v", out.Created)
	}
	if box, ok := out.Updated["mbox-old"]; !ok || box.Name != "Renamed" {
		t.Fatalf("update result wrong: %+v", out.Updated)
	}
	if len(out.Destroyed) != 1 || out.Destroyed[0] != "mbox-dead" {
		t.Fatalf("destroy result wrong: %+v", out.Destroyed)
	}
	if len(mgr.created) != 1 || mgr.created[0].ParentID != "mbox-work" {
		t.Fatalf("manager not called with parent: %+v", mgr.created)
	}
}

func TestMailboxSetMapsErrorsPerID(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantType string
	}{
		{"notFound", ErrMailboxNotFound, "notFound"},
		{"protected", ErrMailboxProtected, "forbidden"},
		{"invalid", ErrMailboxNameInvalid, "invalidName"},
		{"opaque", errors.New("imap boom"), "serverError"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr := &fakeMailboxManager{destroyErr: tc.err}
			out := callMailboxSet(t, mgr, `{"destroy":["mbox-x"]}`)
			if len(out.Destroyed) != 0 {
				t.Fatalf("want no destroyed, got %+v", out.Destroyed)
			}
			prob := out.NotDestroyed["mbox-x"]
			if prob["type"] != tc.wantType {
				t.Fatalf("want type %q, got %+v", tc.wantType, prob)
			}
		})
	}
}

func TestMailboxSetCreateErrorDoesNotLeakIMAPText(t *testing.T) {
	mgr := &fakeMailboxManager{createErr: errors.New("imap create INBOX.Secret: NO over quota")}
	out := callMailboxSet(t, mgr, `{"create":{"t1":{"name":"x"}}}`)
	prob := out.NotCreated["t1"]
	if prob["type"] != "serverError" {
		t.Fatalf("want serverError, got %+v", prob)
	}
	if _, hasDetail := prob["detail"]; hasDetail {
		t.Fatalf("opaque error must not carry a detail: %+v", prob)
	}
}

func TestMailboxSetRequiresSession(t *testing.T) {
	_, err := MailboxSet(&fakeMailboxManager{})(context.Background(), json.RawMessage(`{}`))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 {
		t.Fatalf("want 401 problem, got %v", err)
	}
}

func TestMailboxSetNotWired(t *testing.T) {
	_, err := MailboxSet(nil)(sessionCtx(t), json.RawMessage(`{}`))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("want 500 problem, got %v", err)
	}
}
