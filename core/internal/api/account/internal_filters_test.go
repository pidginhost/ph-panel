package account

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type fakeFilterStore struct {
	email      *models.EmailAccount
	findErr    error
	updated    []models.EmailFilter
	updateErr  error
	updateID   uuid.UUID
	updateCall int
}

func (f *fakeFilterStore) FindByID(_ context.Context, _ uuid.UUID) (*models.EmailAccount, error) {
	return f.email, f.findErr
}

func (f *fakeFilterStore) UpdateFilters(_ context.Context, id uuid.UUID, filters []models.EmailFilter) error {
	f.updateCall++
	f.updateID = id
	f.updated = filters
	return f.updateErr
}

type fakeEmitter struct {
	events []service.Event
}

func (f *fakeEmitter) Emit(_ context.Context, e service.Event) {
	f.events = append(f.events, e)
}

func filterRouter(store emailFilterStore, emitter filterEventEmitter) *chi.Mux {
	r := chi.NewRouter()
	NewInternalFilterHandler(store, emitter).Routes(r)
	return r
}

func activeEmail() *models.EmailAccount {
	return &models.EmailAccount{
		ID:        uuid.New(),
		AccountID: uuid.New(),
		Status:    "active",
	}
}

func TestInternalFilterUpdatePersistsAndEmits(t *testing.T) {
	email := activeEmail()
	store := &fakeFilterStore{email: email}
	emitter := &fakeEmitter{}
	r := filterRouter(store, emitter)

	body := `{"filters":[{"name":"Bills","enabled":true,"field":"from","operator":"contains","value":"billing@x.com","action":"fileinto","destination":"Bills"}]}`
	req := httptest.NewRequest(http.MethodPut, "/email-accounts/"+email.ID.String()+"/filters", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("update status = %d, body %s", w.Code, w.Body.String())
	}
	if store.updateCall != 1 || store.updateID != email.ID {
		t.Fatalf("UpdateFilters not called for the account: calls=%d id=%v", store.updateCall, store.updateID)
	}
	if len(store.updated) != 1 || store.updated[0].Field != "from" {
		t.Fatalf("filters not persisted as sent: %+v", store.updated)
	}
	if store.updated[0].ID == "" {
		t.Fatal("normalize must assign an id to a new filter")
	}
	if len(emitter.events) != 1 || emitter.events[0].Type != service.EventEmailUpdated {
		t.Fatalf("expected one EventEmailUpdated, got %+v", emitter.events)
	}
	if emitter.events[0].AccountID != email.AccountID {
		t.Fatalf("event account id mismatch: %v", emitter.events[0].AccountID)
	}
}

func TestInternalFilterUpdateRejectsInvalidFilter(t *testing.T) {
	email := activeEmail()
	store := &fakeFilterStore{email: email}
	emitter := &fakeEmitter{}
	r := filterRouter(store, emitter)

	body := `{"filters":[{"name":"Bad","field":"from","operator":"contains","value":"x","action":"teleport"}]}`
	req := httptest.NewRequest(http.MethodPut, "/email-accounts/"+email.ID.String()+"/filters", strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid action must be 422, got %d", w.Code)
	}
	if store.updateCall != 0 || len(emitter.events) != 0 {
		t.Fatalf("invalid filter must not persist or emit: calls=%d events=%d", store.updateCall, len(emitter.events))
	}
}

func TestInternalFilterUpdateNotFound(t *testing.T) {
	store := &fakeFilterStore{email: nil}
	emitter := &fakeEmitter{}
	r := filterRouter(store, emitter)

	req := httptest.NewRequest(http.MethodPut, "/email-accounts/"+uuid.NewString()+"/filters", strings.NewReader(`{"filters":[]}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("missing account must be 404, got %d", w.Code)
	}
	if store.updateCall != 0 || len(emitter.events) != 0 {
		t.Fatal("must not persist or emit for a missing account")
	}
}

func TestInternalFilterUpdateRejectsDeletedAccount(t *testing.T) {
	email := activeEmail()
	email.Status = models.EmailStatusDeleted
	store := &fakeFilterStore{email: email}
	r := filterRouter(store, &fakeEmitter{})

	req := httptest.NewRequest(http.MethodPut, "/email-accounts/"+email.ID.String()+"/filters", strings.NewReader(`{"filters":[]}`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("deleted account must be 404, got %d", w.Code)
	}
}

// Webmail only checks its own session row, so core must refuse a
// mailbox whose login is suspended. Suspended incoming or outgoing mail
// leaves the owner signed in, filters included.
func TestInternalFilterRejectsSuspendedAccount(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		email := activeEmail()
		email.LoginSuspended = true
		store := &fakeFilterStore{email: email}
		emitter := &fakeEmitter{}
		r := filterRouter(store, emitter)

		req := httptest.NewRequest(method, "/email-accounts/"+email.ID.String()+"/filters", strings.NewReader(`{"filters":[]}`))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		if w.Code != http.StatusNotFound {
			t.Fatalf("%s on a suspended account must be 404, got %d", method, w.Code)
		}
		if store.updateCall != 0 || len(emitter.events) != 0 {
			t.Fatalf("%s must not persist or emit for a suspended account", method)
		}
	}
}

func TestInternalFilterServesMailboxWithMailSuspended(t *testing.T) {
	email := activeEmail()
	email.IncomingSuspended = true
	email.OutgoingSuspended = true
	store := &fakeFilterStore{email: email}
	r := filterRouter(store, &fakeEmitter{})

	req := httptest.NewRequest(http.MethodGet, "/email-accounts/"+email.ID.String()+"/filters", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("a mailbox with mail suspended keeps its filters, got %d", w.Code)
	}
}

func TestInternalFilterUpdateMalformedBody(t *testing.T) {
	email := activeEmail()
	store := &fakeFilterStore{email: email}
	r := filterRouter(store, &fakeEmitter{})

	req := httptest.NewRequest(http.MethodPut, "/email-accounts/"+email.ID.String()+"/filters", strings.NewReader(`not json`))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("malformed body must be 400, got %d", w.Code)
	}
	if store.updateCall != 0 {
		t.Fatal("malformed body must not persist")
	}
}

func TestInternalFilterUpdateRejectsMissingFilters(t *testing.T) {
	email := activeEmail()
	for _, body := range []string{`{}`, `{"filters":null}`} {
		t.Run(body, func(t *testing.T) {
			store := &fakeFilterStore{email: email}
			r := filterRouter(store, &fakeEmitter{})

			req := httptest.NewRequest(http.MethodPut, "/email-accounts/"+email.ID.String()+"/filters", strings.NewReader(body))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("missing filters must be 400, got %d", w.Code)
			}
			if store.updateCall != 0 {
				t.Fatal("missing filters must not persist")
			}
		})
	}
}

func TestInternalFilterGetReturnsFilters(t *testing.T) {
	email := activeEmail()
	email.Filters = []models.EmailFilter{{ID: "f1", Name: "Bills", Enabled: true, Field: "from", Operator: "contains", Value: "x", Action: "keep"}}
	store := &fakeFilterStore{email: email}
	emitter := &fakeEmitter{}
	r := filterRouter(store, emitter)

	req := httptest.NewRequest(http.MethodGet, "/email-accounts/"+email.ID.String()+"/filters", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("get status = %d", w.Code)
	}
	var resp struct {
		Data filtersResponse `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (body %s)", err, w.Body.String())
	}
	if len(resp.Data.Filters) != 1 || resp.Data.Filters[0].ID != "f1" {
		t.Fatalf("get returned wrong filters: %+v", resp.Data.Filters)
	}
	if len(emitter.events) != 0 {
		t.Fatal("get must not emit events")
	}
}
