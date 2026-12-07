package methods

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/identity"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// fakeIdentityService is the in-memory IdentityService double the tests
// share. The recorded call lists let the assertion path verify the
// handler forwards the session's accountID and ownerEmail through every
// collaborator method.
type fakeIdentityService struct {
	mu sync.Mutex

	listCalls   int
	listAccount uuid.UUID
	listOut     []identity.Identity
	listErr     error

	createCalls []fakeIdentityCreate
	createOut   identity.Identity
	createErr   error

	updateCalls []fakeIdentityUpdate
	updateOut   identity.Identity
	updateErr   error

	deleteCalls   []fakeIdentityDelete
	deleteErrByID map[uuid.UUID]error

	panicOnCreate bool
}

type fakeIdentityCreate struct {
	Account    uuid.UUID
	OwnerEmail string
	Identity   identity.Identity
}

type fakeIdentityUpdate struct {
	Account uuid.UUID
	ID      uuid.UUID
	Patch   identity.Patch
}

type fakeIdentityDelete struct {
	Account uuid.UUID
	ID      uuid.UUID
}

func (f *fakeIdentityService) List(_ context.Context, accountID uuid.UUID) ([]identity.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCalls++
	f.listAccount = accountID
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]identity.Identity(nil), f.listOut...), nil
}

func (f *fakeIdentityService) Create(_ context.Context, accountID uuid.UUID, ownerEmail string, i identity.Identity) (identity.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCalls = append(f.createCalls, fakeIdentityCreate{Account: accountID, OwnerEmail: ownerEmail, Identity: i})
	if f.panicOnCreate {
		panic("identity create boom")
	}
	if f.createErr != nil {
		return identity.Identity{}, f.createErr
	}
	out := f.createOut
	if out.ID == uuid.Nil {
		out.ID = uuid.New()
	}
	out.EmailAccountID = accountID
	out.OwnerEmail = ownerEmail
	out.DisplayName = i.DisplayName
	out.FromEmail = i.FromEmail
	return out, nil
}

func (f *fakeIdentityService) Update(_ context.Context, accountID uuid.UUID, id uuid.UUID, p identity.Patch) (identity.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateCalls = append(f.updateCalls, fakeIdentityUpdate{Account: accountID, ID: id, Patch: p})
	if f.updateErr != nil {
		return identity.Identity{}, f.updateErr
	}
	out := f.updateOut
	if out.ID == uuid.Nil {
		out.ID = id
	}
	out.EmailAccountID = accountID
	return out, nil
}

func (f *fakeIdentityService) Delete(_ context.Context, accountID uuid.UUID, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls = append(f.deleteCalls, fakeIdentityDelete{Account: accountID, ID: id})
	if err, ok := f.deleteErrByID[id]; ok {
		return err
	}
	return nil
}

func TestIdentityGetReturnsAllWhenNoIDs(t *testing.T) {
	svc := &fakeIdentityService{
		listOut: []identity.Identity{
			{ID: uuid.New(), DisplayName: "Alice"},
			{ID: uuid.New(), DisplayName: "Alias"},
		},
	}
	h := IdentityGet(svc)
	out, err := h(emailSessionContext(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body, ok := out.(IdentityGetOut)
	if !ok {
		t.Fatalf("expected IdentityGetOut, got %T", out)
	}
	if len(body.List) != 2 {
		t.Fatalf("expected 2 identities, got %d", len(body.List))
	}
	if body.NotFound == nil {
		t.Fatal("expected non-nil NotFound")
	}
	if svc.listCalls != 1 || svc.listAccount == uuid.Nil {
		t.Fatalf("list call shape broken: calls=%d account=%s", svc.listCalls, svc.listAccount)
	}
}

func TestIdentityGetResponseUsesWireShape(t *testing.T) {
	id := uuid.New()
	accountID := uuid.New()
	svc := &fakeIdentityService{
		listOut: []identity.Identity{
			{
				ID:             id,
				EmailAccountID: accountID,
				OwnerEmail:     "user@example.com",
				DisplayName:    "Alice",
				FromEmail:      "alice@example.com",
				IsDefault:      true,
			},
		},
	}
	h := IdentityGet(svc)
	out, err := h(emailSessionContext(t), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(IdentityGetOut)
	if len(body.List) != 1 || body.List[0].ID != id {
		t.Fatalf("expected identity wire item, got %+v", body.List)
	}
	if body.List[0].FromEmail != "alice@example.com" || !body.List[0].IsDefault {
		t.Fatalf("expected public fields in wire item, got %+v", body.List[0])
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	wire := string(encoded)
	for _, forbidden := range []string{"EmailAccountID", "OwnerEmail", "email_account_id", "owner_email"} {
		if strings.Contains(wire, forbidden) {
			t.Fatalf("wire response leaked %q: %s", forbidden, wire)
		}
	}
	for _, required := range []string{`"id"`, `"display_name"`, `"from_email"`, `"is_default"`} {
		if !strings.Contains(wire, required) {
			t.Fatalf("wire response missing %q: %s", required, wire)
		}
	}
}

func TestIdentityGetFiltersByIDs(t *testing.T) {
	known := uuid.New()
	missing := uuid.New()
	svc := &fakeIdentityService{
		listOut: []identity.Identity{
			{ID: known, DisplayName: "Known"},
		},
	}
	h := IdentityGet(svc)
	raw, _ := json.Marshal(map[string]any{"ids": []string{known.String(), missing.String(), "not-a-uuid"}})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	body := out.(IdentityGetOut)
	if len(body.List) != 1 || body.List[0].ID != known {
		t.Fatalf("expected only known identity in list, got %+v", body.List)
	}
	if len(body.NotFound) != 2 {
		t.Fatalf("expected 2 not_found entries, got %v", body.NotFound)
	}
}

func TestIdentityGetMissingSession(t *testing.T) {
	svc := &fakeIdentityService{}
	h := IdentityGet(svc)
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
}

func TestIdentityGetRejectsNilAccount(t *testing.T) {
	svc := &fakeIdentityService{}
	h := IdentityGet(svc)
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.Nil,
		OwnerEmail:     "user@example.com",
	})
	_, err := h(ctx, json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected nil account rejection")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if svc.listCalls != 0 {
		t.Fatalf("nil account must not reach repo, got %d list calls", svc.listCalls)
	}
}

func TestIdentityGetListErrorBubblesAsInternal(t *testing.T) {
	svc := &fakeIdentityService{listErr: errors.New("db gone")}
	h := IdentityGet(svc)
	_, err := h(emailSessionContext(t), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
}

func TestIdentitySetCreateUpdateDestroy(t *testing.T) {
	updateID := uuid.New()
	deleteID := uuid.New()
	svc := &fakeIdentityService{}
	h := IdentitySet(svc)
	raw, _ := json.Marshal(map[string]any{
		"create": map[string]any{
			"tmpA": map[string]any{
				"display_name": "Alice",
				"from_email":   "alice@example.com",
				"is_default":   true,
			},
		},
		"update": map[string]any{
			updateID.String(): map[string]any{
				"display_name": "Renamed",
			},
		},
		"destroy": []string{deleteID.String()},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(IdentitySetOut)
	if len(body.Created) != 1 {
		t.Fatalf("expected 1 created, got %+v", body.Created)
	}
	if got := svc.createCalls; len(got) != 1 {
		t.Fatalf("expected 1 create call, got %d", len(got))
	}
	if svc.createCalls[0].OwnerEmail != "user@example.com" {
		t.Fatalf("ownerEmail not stamped: %q", svc.createCalls[0].OwnerEmail)
	}
	if svc.createCalls[0].Identity.DisplayName != "Alice" {
		t.Fatalf("displayName lost: %q", svc.createCalls[0].Identity.DisplayName)
	}
	if !svc.createCalls[0].Identity.IsDefault {
		t.Fatal("isDefault flag lost on create")
	}
	if len(body.Updated) != 1 || body.Updated[updateID.String()].ID != updateID {
		t.Fatalf("update branch unexpected: %+v", body.Updated)
	}
	if svc.updateCalls[0].Patch.DisplayName == nil || *svc.updateCalls[0].Patch.DisplayName != "Renamed" {
		t.Fatalf("displayName patch lost: %+v", svc.updateCalls[0].Patch)
	}
	if !reflect.DeepEqual(body.Destroyed, []string{deleteID.String()}) {
		t.Fatalf("destroy branch unexpected: %+v", body.Destroyed)
	}
}

func TestIdentitySetRejectsUnsupportedPatchKey(t *testing.T) {
	id := uuid.New()
	svc := &fakeIdentityService{}
	h := IdentitySet(svc)
	raw, _ := json.Marshal(map[string]any{
		"update": map[string]any{
			id.String(): map[string]any{
				"unknown": "value",
			},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(IdentitySetOut)
	rec, ok := body.NotUpdated[id.String()]
	if !ok {
		t.Fatalf("expected not_updated entry, got %+v", body.NotUpdated)
	}
	if rec["type"] != "invalidPatch" {
		t.Fatalf("expected invalidPatch type, got %+v", rec)
	}
	if len(svc.updateCalls) != 0 {
		t.Fatalf("unsupported key must not reach repo: %d calls", len(svc.updateCalls))
	}
}

func TestIdentitySetRejectsNullPatchField(t *testing.T) {
	id := uuid.New()
	svc := &fakeIdentityService{}
	h := IdentitySet(svc)
	raw := json.RawMessage(`{"update":{"` + id.String() + `":{"display_name":null}}}`)
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(IdentitySetOut)
	rec, ok := body.NotUpdated[id.String()]
	if !ok {
		t.Fatalf("expected not_updated entry, got %+v", body.NotUpdated)
	}
	if rec["type"] != "invalidPatch" {
		t.Fatalf("expected invalidPatch type, got %+v", rec)
	}
	if len(svc.updateCalls) != 0 {
		t.Fatalf("null patch must not reach service: %+v", svc.updateCalls)
	}
}

func TestIdentitySetSurfacesFromNotAllowed(t *testing.T) {
	id := uuid.New()
	svc := &fakeIdentityService{updateErr: identity.ErrFromNotAllowed}
	h := IdentitySet(svc)
	raw, _ := json.Marshal(map[string]any{
		"update": map[string]any{
			id.String(): map[string]any{"from_email": "evil@elsewhere.com"},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(IdentitySetOut)
	rec := body.NotUpdated[id.String()]
	if rec["type"] != "fromNotAllowed" {
		t.Fatalf("expected fromNotAllowed type, got %+v", rec)
	}
}

func TestIdentitySetGenericErrorsDoNotLeakDetails(t *testing.T) {
	id := uuid.New()
	svc := &fakeIdentityService{updateErr: errors.New("sql: password=secret host=db")}
	h := IdentitySet(svc)
	raw, _ := json.Marshal(map[string]any{
		"update": map[string]any{
			id.String(): map[string]any{"display_name": "Renamed"},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(IdentitySetOut)
	rec := body.NotUpdated[id.String()]
	detail, _ := rec["detail"].(string)
	if strings.Contains(detail, "secret") || strings.Contains(detail, "host=db") {
		t.Fatalf("generic error detail leaked backend text: %+v", rec)
	}
}

func TestIdentitySetMissingSession(t *testing.T) {
	svc := &fakeIdentityService{}
	h := IdentitySet(svc)
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 unauthenticated, got %v", err)
	}
}

func TestIdentitySetRejectsNilAccount(t *testing.T) {
	svc := &fakeIdentityService{}
	h := IdentitySet(svc)
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.Nil,
		OwnerEmail:     "user@example.com",
	})
	_, err := h(ctx, json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected uuid.Nil rejection")
	}
}

func TestIdentitySetPanicLandsInNotCreated(t *testing.T) {
	svc := &fakeIdentityService{panicOnCreate: true}
	h := IdentitySet(svc)
	raw, _ := json.Marshal(map[string]any{
		"create": map[string]any{
			"tmp1": map[string]any{
				"display_name": "Boom",
				"from_email":   "boom@example.com",
			},
		},
	})
	out, err := h(emailSessionContext(t), raw)
	if err != nil {
		t.Fatalf("set: %v", err)
	}
	body := out.(IdentitySetOut)
	if _, ok := body.NotCreated["tmp1"]; !ok {
		t.Fatalf("panic should land in not_created: %+v", body.NotCreated)
	}
	if len(body.Created) != 0 {
		t.Fatalf("panicked create must not appear in created: %+v", body.Created)
	}
}

func TestIdentitySetIsAccountScoped(t *testing.T) {
	accountA := uuid.New()
	accountB := uuid.New()
	svc := &fakeIdentityService{}
	h := IdentitySet(svc)
	raw, _ := json.Marshal(map[string]any{
		"create": map[string]any{
			"tmp": map[string]any{
				"display_name": "Alice",
				"from_email":   "alice@example.com",
			},
		},
	})
	if _, err := h(emailSessionContextForAccount(t, accountA), raw); err != nil {
		t.Fatalf("A: %v", err)
	}
	if _, err := h(emailSessionContextForAccount(t, accountB), raw); err != nil {
		t.Fatalf("B: %v", err)
	}
	if len(svc.createCalls) != 2 {
		t.Fatalf("expected 2 create calls, got %d", len(svc.createCalls))
	}
	if svc.createCalls[0].Account != accountA {
		t.Fatalf("first create account: got %s want %s", svc.createCalls[0].Account, accountA)
	}
	if svc.createCalls[1].Account != accountB {
		t.Fatalf("second create account: got %s want %s", svc.createCalls[1].Account, accountB)
	}
}
