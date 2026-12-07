package adapter

import (
	"context"
	"errors"
	"testing"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

func newManagerWith(t *testing.T, client *fakeMailClient, seed map[string]string) *MailboxManager {
	t.Helper()
	slugs := newSlugMap()
	for slug, raw := range seed {
		slugs.Set(slug, raw)
	}
	return newMailboxManagerWithClient(client, slugs)
}

func TestCreateMailboxTopLevel(t *testing.T) {
	client := &fakeMailClient{delim: '/'}
	mgr := newManagerWith(t, client, nil)

	box, err := mgr.CreateMailbox(context.Background(), "  Projects  ", "")
	if err != nil {
		t.Fatalf("CreateMailbox: %v", err)
	}
	if box.Name != "Projects" || box.ID != slugFor("Projects") {
		t.Fatalf("unexpected created box: %+v", box)
	}
	if len(client.createdFolders) != 1 || client.createdFolders[0] != "Projects" {
		t.Fatalf("CreateFolder calls = %+v", client.createdFolders)
	}
}

func TestCreateMailboxNestedUnderParent(t *testing.T) {
	client := &fakeMailClient{delim: '/'}
	parentSlug := slugFor("Work")
	mgr := newManagerWith(t, client, map[string]string{parentSlug: "Work"})

	box, err := mgr.CreateMailbox(context.Background(), "2026", parentSlug)
	if err != nil {
		t.Fatalf("CreateMailbox: %v", err)
	}
	if box.Name != "Work/2026" {
		t.Fatalf("want nested name Work/2026, got %q", box.Name)
	}
	if client.createdFolders[0] != "Work/2026" {
		t.Fatalf("CreateFolder = %q", client.createdFolders[0])
	}
}

func TestCreateMailboxRejectsBadNamesAndUnknownParent(t *testing.T) {
	client := &fakeMailClient{delim: '/'}
	mgr := newManagerWith(t, client, nil)

	if _, err := mgr.CreateMailbox(context.Background(), "  ", ""); !errors.Is(err, methods.ErrMailboxNameInvalid) {
		t.Fatalf("empty name: want ErrMailboxNameInvalid, got %v", err)
	}
	if _, err := mgr.CreateMailbox(context.Background(), "a/b", ""); !errors.Is(err, methods.ErrMailboxNameInvalid) {
		t.Fatalf("delimiter in name: want ErrMailboxNameInvalid, got %v", err)
	}
	if _, err := mgr.CreateMailbox(context.Background(), "x", "mbox-nope"); !errors.Is(err, methods.ErrMailboxNotFound) {
		t.Fatalf("unknown parent: want ErrMailboxNotFound, got %v", err)
	}
	if len(client.createdFolders) != 0 {
		t.Fatalf("no folder should be created on validation failure: %+v", client.createdFolders)
	}
}

func TestRenameMailboxPreservesParentPath(t *testing.T) {
	client := &fakeMailClient{delim: '/'}
	slug := slugFor("Work/2026")
	slugs := newSlugMap()
	slugs.Set(slug, "Work/2026")
	mgr := newMailboxManagerWithClient(client, slugs)

	box, err := mgr.RenameMailbox(context.Background(), slug, "2025")
	if err != nil {
		t.Fatalf("RenameMailbox: %v", err)
	}
	if box.Name != "Work/2025" {
		t.Fatalf("want Work/2025, got %q", box.Name)
	}
	if client.renamedFolders[0] != [2]string{"Work/2026", "Work/2025"} {
		t.Fatalf("RenameFolder = %+v", client.renamedFolders)
	}
	if _, ok := slugs.Resolve(slug); ok {
		t.Fatalf("old slug %q still resolves after rename", slug)
	}
	if got, ok := slugs.Resolve(box.ID); !ok || got != "Work/2025" {
		t.Fatalf("new slug resolves to %q, %v; want Work/2025, true", got, ok)
	}
}

func TestRenameMailboxRefusesProtectedAndUnknown(t *testing.T) {
	client := &fakeMailClient{delim: '/', specialSent: "Sent"}
	inboxSlug := slugFor("INBOX")
	sentSlug := slugFor("Sent")
	mgr := newManagerWith(t, client, map[string]string{
		inboxSlug: "INBOX",
		sentSlug:  "Sent",
	})

	if _, err := mgr.RenameMailbox(context.Background(), inboxSlug, "X"); !errors.Is(err, methods.ErrMailboxProtected) {
		t.Fatalf("INBOX: want ErrMailboxProtected, got %v", err)
	}
	if _, err := mgr.RenameMailbox(context.Background(), sentSlug, "X"); !errors.Is(err, methods.ErrMailboxProtected) {
		t.Fatalf("Sent: want ErrMailboxProtected, got %v", err)
	}
	if _, err := mgr.RenameMailbox(context.Background(), "mbox-nope", "X"); !errors.Is(err, methods.ErrMailboxNotFound) {
		t.Fatalf("unknown: want ErrMailboxNotFound, got %v", err)
	}
	if len(client.renamedFolders) != 0 {
		t.Fatalf("no rename should reach IMAP: %+v", client.renamedFolders)
	}
}

func TestDestroyMailbox(t *testing.T) {
	client := &fakeMailClient{delim: '/', specialTrash: "Trash"}
	workSlug := slugFor("Work")
	trashSlug := slugFor("Trash")
	slugs := newSlugMap()
	slugs.Set(workSlug, "Work")
	slugs.Set(trashSlug, "Trash")
	mgr := newMailboxManagerWithClient(client, slugs)

	if err := mgr.DestroyMailbox(context.Background(), workSlug); err != nil {
		t.Fatalf("DestroyMailbox: %v", err)
	}
	if len(client.deletedFolders) != 1 || client.deletedFolders[0] != "Work" {
		t.Fatalf("DeleteFolder = %+v", client.deletedFolders)
	}
	if _, ok := slugs.Resolve(workSlug); ok {
		t.Fatalf("deleted slug %q still resolves", workSlug)
	}
	if err := mgr.DestroyMailbox(context.Background(), trashSlug); !errors.Is(err, methods.ErrMailboxProtected) {
		t.Fatalf("Trash: want ErrMailboxProtected, got %v", err)
	}
	if err := mgr.DestroyMailbox(context.Background(), "mbox-nope"); !errors.Is(err, methods.ErrMailboxNotFound) {
		t.Fatalf("unknown: want ErrMailboxNotFound, got %v", err)
	}
}

func TestCreateMailboxPropagatesFolderError(t *testing.T) {
	client := &fakeMailClient{delim: '/', folderOpErr: errors.New("imap no")}
	mgr := newManagerWith(t, client, nil)
	if _, err := mgr.CreateMailbox(context.Background(), "X", ""); err == nil {
		t.Fatal("want propagated folder error")
	}
}
