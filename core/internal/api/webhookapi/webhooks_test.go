package webhookapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/webhookapi"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// nonPublicURLs are targets that are internal on their face. They are refused
// when the endpoint is saved so the tenant gets a clear answer up front; the
// dial-time guard still refuses anything that only resolves somewhere
// internal later.
var nonPublicURLs = []struct {
	url  string
	code string
}{
	{"http://127.0.0.1:8080/hook", "webhook_url_not_public"},
	{"http://[::1]/hook", "webhook_url_not_public"},
	{"http://[::ffff:127.0.0.1]/hook", "webhook_url_not_public"},
	{"http://[64:ff9b::7f00:1]/hook", "webhook_url_not_public"},
	{"http://[64:ff9b::a9fe:a9fe]/hook", "webhook_url_not_public"},
	{"http://10.0.0.5/hook", "webhook_url_not_public"},
	{"http://192.168.1.10/hook", "webhook_url_not_public"},
	{"http://[fd00::1]/hook", "webhook_url_not_public"},
	{"http://169.254.169.254/latest/meta-data/", "webhook_url_not_public"},
	{"http://0.0.0.0:9000/hook", "webhook_url_not_public"},
	{"http://localhost:3000/hook", "webhook_url_not_public"},
	{"http://LOCALHOST./hook", "webhook_url_not_public"},
	{"http://api.localhost/hook", "webhook_url_not_public"},
	{"http://metadata/computeMetadata/v1/", "webhook_url_not_public"},
	{"http://printer.local/hook", "webhook_url_not_public"},
	{"http://db.internal/hook", "webhook_url_not_public"},
	{"http://router.home.arpa/hook", "webhook_url_not_public"},
	{"http://[::127.0.0.1]/hook", "webhook_url_not_public"},
	{"http://[fec0::1]/hook", "webhook_url_not_public"},
	{"http://[3fff::1]/hook", "webhook_url_not_public"},
	// Event webhooks connect only to 80 and 443; any other port would let a
	// tenant probe what listens on a public host the panel can reach.
	{"http://hooks.example.com:22/hook", "webhook_url_port_not_allowed"},
	{"https://hooks.example.com:8443/hook", "webhook_url_port_not_allowed"},
	{"http://93.184.216.34:6379/hook", "webhook_url_port_not_allowed"},
	{"http://hooks.example.com:0/hook", "webhook_url_port_not_allowed"},
	{"http://hooks.example.com:99999/hook", "invalid_webhook_url"},
	// Alternative spellings of an address that only some resolvers accept.
	// They are never a real hostname, so they are refused as malformed.
	{"http://127.1/hook", "invalid_webhook_url"},
	{"http://0x7f.0.0.1/hook", "invalid_webhook_url"},
	{"http://2130706433/hook", "invalid_webhook_url"},
	{"http://[::gg]/hook", "invalid_webhook_url"},
	{"http://bad!name.example/hook", "invalid_webhook_url"},
	{"http://-hooks.example/hook", "invalid_webhook_url"},
}

func TestCreateEndpointRefusesANonPublicURL(t *testing.T) {
	for _, tc := range nonPublicURLs {
		t.Run(tc.url, func(t *testing.T) {
			store := &fakeEndpointStore{}
			rec := serve(t, http.MethodPost, "/", endpointBody(tc.url), func(w http.ResponseWriter, r *http.Request) {
				webhookapi.CreateEndpoint(w, r, store, accountScope())
			})

			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			require.Equal(t, tc.code, errorCode(t, rec))
			require.Empty(t, store.created, "a refused URL must never be stored")
		})
	}
}

func TestUpdateEndpointRefusesANonPublicURL(t *testing.T) {
	for _, tc := range nonPublicURLs {
		t.Run(tc.url, func(t *testing.T) {
			scope := accountScope()
			existing := &models.WebhookEndpoint{ID: uuid.New(), AccountID: scope.AccountID, URL: "https://hooks.example.com/in"}
			store := &fakeEndpointStore{existing: existing}
			rec := serve(t, http.MethodPut, "/"+existing.ID.String(), endpointBody(tc.url), func(w http.ResponseWriter, r *http.Request) {
				webhookapi.UpdateEndpoint(w, r, store, scope)
			})

			require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			require.Equal(t, tc.code, errorCode(t, rec))
			require.Empty(t, store.updated, "a refused URL must never be stored")
		})
	}
}

func TestCreateEndpointAcceptsAPublicURLUnderTheEndpointCap(t *testing.T) {
	store := &fakeEndpointStore{}
	rec := serve(t, http.MethodPost, "/", endpointBody("https://hooks.example.com/in?x=1"), func(w http.ResponseWriter, r *http.Request) {
		webhookapi.CreateEndpoint(w, r, store, accountScope())
	})

	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Len(t, store.created, 1)
	require.Equal(t, "https://hooks.example.com/in?x=1", store.created[0].URL)
	require.Equal(t, []int{models.WebhookMaxEndpoints}, store.limits,
		"the store enforces the cap, so the handler must hand it the documented limit")
}

// 80 and 443 are accepted whether spelled out or implied by the scheme, and
// on either scheme.
func TestCreateEndpointAcceptsTheWebPorts(t *testing.T) {
	for _, target := range []string{
		"http://hooks.example.com/in",
		"http://hooks.example.com:80/in",
		"https://hooks.example.com:443/in",
		"http://hooks.example.com:443/in",
		"https://hooks.example.com:80/in",
	} {
		t.Run(target, func(t *testing.T) {
			store := &fakeEndpointStore{}
			rec := serve(t, http.MethodPost, "/", endpointBody(target), func(w http.ResponseWriter, r *http.Request) {
				webhookapi.CreateEndpoint(w, r, store, accountScope())
			})
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
			require.Len(t, store.created, 1)
		})
	}
}

// The store enforces the per-account cap atomically; the handler's job is to
// turn its refusal into a client error the UI can explain, not a 500.
func TestCreateEndpointReportsTheEndpointCap(t *testing.T) {
	store := &fakeEndpointStore{createErr: repo.ErrWebhookEndpointLimit}
	rec := serve(t, http.MethodPost, "/", endpointBody("https://hooks.example.com/in"), func(w http.ResponseWriter, r *http.Request) {
		webhookapi.CreateEndpoint(w, r, store, accountScope())
	})

	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.Equal(t, "webhook_limit_reached", errorCode(t, rec))
}

func accountScope() webhookapi.Scope {
	id := uuid.New()
	return webhookapi.Scope{AccountID: &id}
}

func endpointBody(target string) []byte {
	body, err := json.Marshal(map[string]any{
		"name":        "hook",
		"url":         target,
		"event_types": []string{"cron_job.created"},
	})
	if err != nil {
		panic(err)
	}
	return body
}

func serve(t *testing.T, method, path string, body []byte, h http.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	r.Post("/", h)
	r.Put("/{webhookID}", h)
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.Error
}

type fakeEndpointStore struct {
	existing  *models.WebhookEndpoint
	createErr error
	created   []*models.WebhookEndpoint
	limits    []int
	updated   []*models.WebhookEndpoint
}

func (f *fakeEndpointStore) ListByScope(context.Context, *uuid.UUID) ([]models.WebhookEndpoint, error) {
	return nil, nil
}

func (f *fakeEndpointStore) Create(_ context.Context, w *models.WebhookEndpoint, limit int) error {
	f.limits = append(f.limits, limit)
	if f.createErr != nil {
		return f.createErr
	}
	w.ID = uuid.New()
	f.created = append(f.created, w)
	return nil
}

func (f *fakeEndpointStore) Update(_ context.Context, w *models.WebhookEndpoint, _ *string) error {
	f.updated = append(f.updated, w)
	return nil
}

func (f *fakeEndpointStore) Delete(context.Context, uuid.UUID) error { return nil }

func (f *fakeEndpointStore) FindByID(_ context.Context, id uuid.UUID) (*models.WebhookEndpoint, error) {
	if f.existing != nil && f.existing.ID == id {
		row := *f.existing
		return &row, nil
	}
	return nil, nil
}
