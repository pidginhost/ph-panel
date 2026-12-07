package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/openpgp"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pref"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/receipts"
	domainsession "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/smime"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/template"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

func TestRegisterHandlersRegistersSavedSearchMethods(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	names := registeredMethodNames(t, dispatcher)
	for _, want := range []string{"SavedSearch/get", "SavedSearch/set"} {
		if !hasString(names, want) {
			t.Fatalf("registered methods missing %q: %v", want, names)
		}
	}
}

func TestRegisterHandlersRegistersMailboxMethods(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	names := registeredMethodNames(t, dispatcher)
	for _, want := range []string{"Mailbox/get", "Mailbox/set", "Mailbox/changes"} {
		if !hasString(names, want) {
			t.Fatalf("registered methods missing %q: %v", want, names)
		}
	}
}

func TestRegisterHandlersRegistersPushSubscriptionMethods(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	names := registeredMethodNames(t, dispatcher)
	for _, want := range []string{"PushSubscription/upsert", "PushSubscription/delete"} {
		if !hasString(names, want) {
			t.Fatalf("registered methods missing %q: %v", want, names)
		}
	}
}

func TestRegisterHandlersRegistersSmimeCertMethods(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	names := registeredMethodNames(t, dispatcher)
	for _, want := range []string{
		"Smime/cert/upload", "Smime/cert/list", "Smime/cert/delete", "Signature/get",
		"Openpgp/key/upload", "Openpgp/key/list", "Openpgp/key/delete",
		"Openpgp/ring/import", "Openpgp/ring/list", "Openpgp/ring/delete",
	} {
		if !hasString(names, want) {
			t.Fatalf("registered methods missing %q: %v", want, names)
		}
	}
}

func TestRegisterHandlersRegistersThemeMethods(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	names := registeredMethodNames(t, dispatcher)
	if !hasString(names, "Theme/list") {
		t.Fatalf("registered methods missing Theme/list: %v", names)
	}
}

func TestRegisterHandlersRegistersTemplateMethods(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	names := registeredMethodNames(t, dispatcher)
	for _, want := range []string{"Template/get", "Template/set"} {
		if !hasString(names, want) {
			t.Fatalf("registered methods missing %q: %v", want, names)
		}
	}
}

func TestRegisterHandlersRegistersReceiptMethods(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	names := registeredMethodNames(t, dispatcher)
	if !hasString(names, "Receipt/list") {
		t.Fatalf("registered methods missing Receipt/list: %v", names)
	}
}

func TestRegisterHandlersRegistersFilterMethods(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	names := registeredMethodNames(t, dispatcher)
	for _, want := range []string{"Filter/get", "Filter/set"} {
		if !hasString(names, want) {
			t.Fatalf("registered methods missing %q: %v", want, names)
		}
	}
}

func TestRegisteredSavedSearchMethodsReturnUnauthenticatedProblem(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	resp, err := dispatcher.Dispatch(context.Background(), strings.NewReader(`{
		"using": [],
		"method_calls": [
			["SavedSearch/get", {}, "get"],
			["SavedSearch/set", {}, "set"]
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.MethodResponses) != 2 {
		t.Fatalf("responses=%+v", resp.MethodResponses)
	}
	for i, wantMethod := range []string{"SavedSearch/get", "SavedSearch/set"} {
		if got := resp.MethodResponses[i][0]; got != wantMethod {
			t.Fatalf("response %d method=%v want %q", i, got, wantMethod)
		}
		problem := dispatchProblem(t, resp, i)
		if problem.Type != "urn:phpanel:webmail:problem:unauthenticated" || problem.Status != http.StatusUnauthorized {
			t.Fatalf("%s problem=%+v", wantMethod, problem)
		}
	}
}

func TestRegisteredSavedSearchMethodsReturnInvalidArgsProblem(t *testing.T) {
	dispatcher := newRegisteredTestDispatcher()

	resp, err := dispatcher.Dispatch(registeredSessionContext(t), strings.NewReader(`{
		"using": [],
		"method_calls": [
			["SavedSearch/get", {"ids": 1}, "get"],
			["SavedSearch/set", {"create": {"c1": {"name": 7, "filter": {"in_mailbox": "mbox-inbox"}}}}, "set"]
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.MethodResponses) != 2 {
		t.Fatalf("responses=%+v", resp.MethodResponses)
	}
	for i, wantMethod := range []string{"SavedSearch/get", "SavedSearch/set"} {
		if got := resp.MethodResponses[i][0]; got != wantMethod {
			t.Fatalf("response %d method=%v want %q", i, got, wantMethod)
		}
		problem := dispatchProblem(t, resp, i)
		if problem.Type != wmhttp.ProblemInvalidArgs || problem.Status != http.StatusBadRequest {
			t.Fatalf("%s problem=%+v", wantMethod, problem)
		}
	}
}

func newRegisteredTestDispatcher() *wmhttp.Dispatcher {
	dispatcher := wmhttp.NewDispatcher()
	registerHandlers(dispatcher, methods.SessionDeps{},
		nil, stubRegisterMailboxes{}, nil, nil, nil, nil, nil, nil, nil, nil,
		newRegisterPrefRepo(), thread.NewCache(1), &stubStreamTokenMinter{},
		&stubPushStore{}, methods.VAPIDKeyIDFunc(func() string { return "test-key" }),
		&stubSmimeCertService{}, &stubSignatureLookupService{}, &stubOpenpgpService{},
		&stubTemplateService{},
		&stubReceiptLister{},
		nil,
		&stubFilterService{},
	)
	return dispatcher
}

type stubFilterService struct{}

func (stubFilterService) List(context.Context, uuid.UUID) ([]methods.MailFilter, error) {
	return nil, nil
}

func (stubFilterService) Replace(context.Context, uuid.UUID, []methods.MailFilter) ([]methods.MailFilter, error) {
	return nil, nil
}

func registeredMethodNames(t *testing.T, dispatcher *wmhttp.Dispatcher) []string {
	t.Helper()
	v := reflect.ValueOf(dispatcher).Elem().FieldByName("handlers")
	if !v.IsValid() {
		t.Fatal("dispatcher handler map is missing")
	}
	if v.Kind() != reflect.Map {
		t.Fatalf("dispatcher handler map shape changed: %v", v.Kind())
	}
	names := make([]string, 0, v.Len())
	for _, key := range v.MapKeys() {
		names = append(names, key.String())
	}
	sort.Strings(names)
	return names
}

func hasString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func dispatchProblem(t *testing.T, resp wmhttp.Response, index int) wmhttp.Problem {
	t.Helper()
	if len(resp.MethodResponses) <= index {
		t.Fatalf("responses len=%d, need index %d", len(resp.MethodResponses), index)
	}
	raw, ok := resp.MethodResponses[index][1].(json.RawMessage)
	if !ok {
		t.Fatalf("problem args slot type=%T", resp.MethodResponses[index][1])
	}
	var problem wmhttp.Problem
	if err := json.Unmarshal(raw, &problem); err != nil {
		t.Fatal(err)
	}
	return problem
}

func registeredSessionContext(t *testing.T) context.Context {
	t.Helper()
	store := newRouterSessionStore()
	sess := domainsession.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		CSRFToken:      "csrf-token",
		IP:             net.ParseIP("203.0.113.10"),
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	}
	store.rows[sess.ID] = sess
	svc := domainsession.NewService(store, routerTestKeyring(), time.Hour)

	req := httptest.NewRequest(http.MethodPost, "/api/rpc", nil)
	req.AddCookie(&http.Cookie{Name: wmhttp.CookieSession, Value: sess.ID.String()})
	rec := httptest.NewRecorder()
	var out context.Context
	wmhttp.OptionalSessionMiddleware(svc)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		out = r.Context()
	})).ServeHTTP(rec, req)
	if out == nil {
		t.Fatalf("session middleware did not stamp context: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := wmhttp.SessionFromContext(out); !ok {
		t.Fatal("session was not present in context")
	}
	return out
}

type registerPrefRepo struct {
	mu     sync.Mutex
	stored map[uuid.UUID][]byte
}

func newRegisterPrefRepo() *registerPrefRepo {
	return &registerPrefRepo{stored: map[uuid.UUID][]byte{}}
}

func (r *registerPrefRepo) Get(_ context.Context, accountID uuid.UUID, keys []string) (map[string]json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]json.RawMessage{}
	for _, key := range keys {
		if value, ok := r.stored[accountID]; ok && key == pref.ReservedKeySavedSearches {
			out[key] = append(json.RawMessage(nil), value...)
		}
	}
	return out, nil
}

func (r *registerPrefRepo) Set(context.Context, uuid.UUID, string, map[string]json.RawMessage) error {
	return nil
}

func (r *registerPrefRepo) UpdateSavedSearches(_ context.Context, accountID uuid.UUID, _ string, fn func([]byte) ([]byte, error)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	next, err := fn(r.stored[accountID])
	if err != nil {
		return err
	}
	if next != nil {
		r.stored[accountID] = append([]byte(nil), next...)
	}
	return nil
}

type stubStreamTokenMinter struct{}

func (stubStreamTokenMinter) Mint(_ push.StreamClaims) (string, error) { return "tok", nil }

type stubRegisterMailboxes struct{}

func (stubRegisterMailboxes) ListMailboxes(context.Context) ([]methods.Mailbox, error) {
	return []methods.Mailbox{{ID: "mbox-inbox", Name: "INBOX"}}, nil
}

type stubPushStore struct{}

func (stubPushStore) Upsert(_ context.Context, rec pushsub.Record) (pushsub.Record, error) {
	if rec.ID == uuid.Nil {
		rec.ID = uuid.New()
	}
	return rec, nil
}

func (stubPushStore) Delete(context.Context, uuid.UUID, string) error { return nil }

type stubSmimeCertService struct{}

func (stubSmimeCertService) Upload(context.Context, smime.UploadInput) (smime.Cert, error) {
	return smime.Cert{}, nil
}

func (stubSmimeCertService) List(context.Context, uuid.UUID) ([]smime.CertMetadata, error) {
	return []smime.CertMetadata{}, nil
}

func (stubSmimeCertService) Delete(context.Context, uuid.UUID, uuid.UUID) error {
	return nil
}

type stubSignatureLookupService struct{}

func (stubSignatureLookupService) Lookup(context.Context, uuid.UUID, string, uint32, uint32) (smime.SignatureRecord, bool, error) {
	return smime.SignatureRecord{}, false, nil
}

type stubOpenpgpService struct{}

func (stubOpenpgpService) KeyUpload(context.Context, openpgp.KeyUploadInput) (openpgp.Key, error) {
	return openpgp.Key{}, nil
}

func (stubOpenpgpService) KeyList(context.Context, uuid.UUID) ([]openpgp.Key, error) {
	return []openpgp.Key{}, nil
}

func (stubOpenpgpService) KeyDelete(context.Context, uuid.UUID, uuid.UUID) error { return nil }

func (stubOpenpgpService) RingImport(context.Context, openpgp.RingImportInput) (openpgp.RingEntry, error) {
	return openpgp.RingEntry{}, nil
}

func (stubOpenpgpService) RingList(context.Context, uuid.UUID) ([]openpgp.RingEntry, error) {
	return []openpgp.RingEntry{}, nil
}

func (stubOpenpgpService) RingDelete(context.Context, uuid.UUID, uuid.UUID) error { return nil }

type stubTemplateService struct{}

func (stubTemplateService) List(context.Context, uuid.UUID) ([]template.Template, error) {
	return nil, nil
}

func (stubTemplateService) Get(context.Context, uuid.UUID, uuid.UUID) (template.Template, error) {
	return template.Template{}, nil
}

func (stubTemplateService) Create(context.Context, template.Template) (template.Template, error) {
	return template.Template{}, nil
}

func (stubTemplateService) Update(context.Context, template.Template) (template.Template, error) {
	return template.Template{}, nil
}

func (stubTemplateService) Delete(context.Context, uuid.UUID, uuid.UUID) error { return nil }

type stubReceiptLister struct{}

func (stubReceiptLister) ListReceipts(context.Context, uuid.UUID) ([]receipts.MessageReceipt, error) {
	return nil, nil
}
