package methods

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/template"
)

// fakeTemplateService is the in-memory TemplateService double the
// Template/* handler tests share. It records the account id every call
// is scoped to so the assertions can prove tenant isolation.
type fakeTemplateService struct {
	mu sync.Mutex

	list    []template.Template
	listErr error

	getByID map[uuid.UUID]template.Template
	getErr  error

	created   []template.Template
	createErr error

	updated   []template.Template
	updateErr error

	deleted   []uuid.UUID
	deleteErr error

	lastAccount uuid.UUID
}

func (f *fakeTemplateService) List(_ context.Context, accountID uuid.UUID) ([]template.Template, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAccount = accountID
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.list, nil
}

func (f *fakeTemplateService) Get(_ context.Context, accountID, id uuid.UUID) (template.Template, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAccount = accountID
	if f.getErr != nil {
		return template.Template{}, f.getErr
	}
	t, ok := f.getByID[id]
	if !ok {
		return template.Template{}, template.ErrNotFound
	}
	return t, nil
}

func (f *fakeTemplateService) Create(_ context.Context, in template.Template) (template.Template, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAccount = in.EmailAccountID
	if f.createErr != nil {
		return template.Template{}, f.createErr
	}
	in.ID = uuid.New()
	f.created = append(f.created, in)
	return in, nil
}

func (f *fakeTemplateService) Update(_ context.Context, in template.Template) (template.Template, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAccount = in.EmailAccountID
	if f.updateErr != nil {
		return template.Template{}, f.updateErr
	}
	f.updated = append(f.updated, in)
	return in, nil
}

func (f *fakeTemplateService) Delete(_ context.Context, accountID, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAccount = accountID
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, id)
	return nil
}

func TestTemplateGetListsForAccount(t *testing.T) {
	acct := uuid.New()
	svc := &fakeTemplateService{
		list: []template.Template{
			{ID: uuid.New(), Name: "Welcome", Subject: "Hi", BodyText: "hello"},
		},
	}
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: acct})

	out, err := TemplateGet(svc)(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("TemplateGet: %v", err)
	}
	got := out.(TemplateGetOut)
	if len(got.List) != 1 || got.List[0].Name != "Welcome" {
		t.Fatalf("unexpected list: %+v", got.List)
	}
	if svc.lastAccount != acct {
		t.Fatalf("account not forwarded: got %s want %s", svc.lastAccount, acct)
	}
}

func TestTemplateGetByIDsSkipsMissing(t *testing.T) {
	acct := uuid.New()
	want := uuid.New()
	missing := uuid.New()
	svc := &fakeTemplateService{
		getByID: map[uuid.UUID]template.Template{
			want: {ID: want, Name: "Found"},
		},
	}
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: acct})

	raw, _ := json.Marshal(TemplateGetIn{IDs: []uuid.UUID{want, missing}})
	out, err := TemplateGet(svc)(ctx, raw)
	if err != nil {
		t.Fatalf("TemplateGet: %v", err)
	}
	got := out.(TemplateGetOut)
	if len(got.List) != 1 || got.List[0].ID != want {
		t.Fatalf("expected only the found template, got %+v", got.List)
	}
}

func TestTemplateGetRejectsMissingSession(t *testing.T) {
	if _, err := TemplateGet(&fakeTemplateService{})(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for missing session")
	}
}

func TestTemplateSetCreates(t *testing.T) {
	acct := uuid.New()
	svc := &fakeTemplateService{}
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: acct})

	raw, _ := json.Marshal(TemplateSetIn{
		Create: map[string]TemplateUpsert{
			"tmp1": {Name: "Reply", Subject: "Re:", BodyText: "thanks"},
		},
	})
	out, err := TemplateSet(svc)(ctx, raw)
	if err != nil {
		t.Fatalf("TemplateSet: %v", err)
	}
	got := out.(TemplateSetOut)
	w, ok := got.Created["tmp1"]
	if !ok || w.Name != "Reply" {
		t.Fatalf("expected created tmp1, got %+v", got.Created)
	}
	if len(svc.created) != 1 || svc.created[0].EmailAccountID != acct {
		t.Fatalf("create not scoped to account: %+v", svc.created)
	}
}

func TestTemplateSetUpdateAndDestroy(t *testing.T) {
	acct := uuid.New()
	id := uuid.New()
	svc := &fakeTemplateService{
		getByID: map[uuid.UUID]template.Template{
			id: {
				ID:               id,
				EmailAccountID:   acct,
				Name:             "Original",
				Subject:          "Keep subject",
				BodyText:         "Keep text",
				BodyHTML:         "<p>Keep HTML</p>",
				AttachmentHashes: []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			},
		},
	}
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: acct})

	raw, _ := json.Marshal(TemplateSetIn{
		Update:  map[string]TemplatePatch{id.String(): {Name: strptr("Edited")}},
		Destroy: []string{id.String()},
	})
	out, err := TemplateSet(svc)(ctx, raw)
	if err != nil {
		t.Fatalf("TemplateSet: %v", err)
	}
	got := out.(TemplateSetOut)
	if len(got.Updated) != 1 || got.Updated[0] != id {
		t.Fatalf("expected updated %s, got %+v", id, got.Updated)
	}
	if len(got.Destroyed) != 1 || got.Destroyed[0] != id {
		t.Fatalf("expected destroyed %s, got %+v", id, got.Destroyed)
	}
	if len(svc.updated) != 1 {
		t.Fatalf("expected one update, got %+v", svc.updated)
	}
	updated := svc.updated[0]
	if updated.Name != "Edited" || updated.Subject != "Keep subject" || updated.BodyText != "Keep text" || updated.BodyHTML != "<p>Keep HTML</p>" {
		t.Fatalf("patch did not preserve existing fields: %+v", updated)
	}
	if len(updated.AttachmentHashes) != 1 || updated.AttachmentHashes[0] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("patch did not preserve attachment hashes: %+v", updated.AttachmentHashes)
	}
}

func TestTemplateSetReportsInvalidDestroyPerEntry(t *testing.T) {
	acct := uuid.New()
	id := uuid.New()
	svc := &fakeTemplateService{}
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: acct})

	raw, _ := json.Marshal(TemplateSetIn{Destroy: []string{"not-a-uuid", id.String()}})
	out, err := TemplateSet(svc)(ctx, raw)
	if err != nil {
		t.Fatalf("TemplateSet should not hard-fail on one invalid destroy id: %v", err)
	}
	got := out.(TemplateSetOut)
	if got.NotDestroyed["not-a-uuid"] != "invalid template id" {
		t.Fatalf("expected invalid destroy report, got %+v", got.NotDestroyed)
	}
	if len(got.Destroyed) != 1 || got.Destroyed[0] != id {
		t.Fatalf("expected valid destroy to continue, got %+v", got.Destroyed)
	}
}

func TestTemplateSetRejectsInvalidPatchPerEntry(t *testing.T) {
	acct := uuid.New()
	id := uuid.New()
	svc := &fakeTemplateService{
		getByID: map[uuid.UUID]template.Template{
			id: {ID: id, EmailAccountID: acct, Name: "Original"},
		},
	}
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: acct})

	out, err := TemplateSet(svc)(ctx, json.RawMessage(`{"update":{"`+id.String()+`":{"body_text":null}}}`))
	if err != nil {
		t.Fatalf("TemplateSet should not hard-fail on one invalid patch: %v", err)
	}
	got := out.(TemplateSetOut)
	if got.NotUpdated[id.String()] != "patch fields cannot be null" {
		t.Fatalf("expected invalid patch report, got %+v", got.NotUpdated)
	}
	if len(svc.updated) != 0 {
		t.Fatalf("invalid patch should not update: %+v", svc.updated)
	}
}

func TestTemplateSetReportsValidationFailurePerEntry(t *testing.T) {
	acct := uuid.New()
	svc := &fakeTemplateService{createErr: template.ErrEmptyName}
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: acct})

	raw, _ := json.Marshal(TemplateSetIn{
		Create: map[string]TemplateUpsert{"tmp1": {Name: "  "}},
	})
	out, err := TemplateSet(svc)(ctx, raw)
	if err != nil {
		t.Fatalf("TemplateSet should not hard-fail on per-entry validation: %v", err)
	}
	got := out.(TemplateSetOut)
	if _, ok := got.Created["tmp1"]; ok {
		t.Fatal("invalid template should not be created")
	}
	if got.NotCreated["tmp1"] == "" {
		t.Fatalf("expected NotCreated entry, got %+v", got.NotCreated)
	}
}

var _ TemplateService = (*template.Service)(nil)

// guard against accidental removal of the sentinel the handler maps.
var _ = errors.Is

func strptr(s string) *string { return &s }
