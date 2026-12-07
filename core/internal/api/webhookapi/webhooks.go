package webhookapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type Scope struct {
	AccountID *uuid.UUID
	CreatedBy *uuid.UUID
}

// EndpointStore is the endpoint persistence the handlers need.
// *repo.WebhookEndpointRepo satisfies it.
type EndpointStore interface {
	ListByScope(ctx context.Context, accountID *uuid.UUID) ([]models.WebhookEndpoint, error)
	Create(ctx context.Context, w *models.WebhookEndpoint, limit int) error
	Update(ctx context.Context, w *models.WebhookEndpoint, secret *string) error
	Delete(ctx context.Context, id uuid.UUID) error
	FindByID(ctx context.Context, id uuid.UUID) (*models.WebhookEndpoint, error)
}

// DeliveryLister reads an endpoint's recent deliveries.
// *repo.WebhookDeliveryRepo satisfies it.
type DeliveryLister interface {
	ListByEndpoint(ctx context.Context, endpointID uuid.UUID, limit int) ([]models.WebhookDelivery, error)
}

type endpointRequest struct {
	Name       string   `json:"name"`
	URL        string   `json:"url"`
	Secret     *string  `json:"secret"`
	EventTypes []string `json:"event_types"`
	Enabled    *bool    `json:"enabled"`
}

func ListEvents(w http.ResponseWriter, _ *http.Request) {
	httputil.RespondJSON(w, http.StatusOK, service.PanelWebhookEventTypes())
}

func ListEndpoints(w http.ResponseWriter, r *http.Request, endpoints EndpointStore, scope Scope) {
	rows, err := endpoints.ListByScope(r.Context(), scope.AccountID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "webhooks_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, rows)
}

func CreateEndpoint(w http.ResponseWriter, r *http.Request, endpoints EndpointStore, scope Scope) {
	req, ok := readEndpointRequest(w, r)
	if !ok {
		return
	}
	row, secret, ok := endpointFromRequest(w, req, scope, true)
	if !ok {
		return
	}
	row.Secret = secret
	if err := endpoints.Create(r.Context(), row, models.WebhookMaxEndpoints); err != nil {
		if errors.Is(err, repo.ErrWebhookEndpointLimit) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "webhook_limit_reached")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "webhook_create_failed")
		return
	}
	row.Secret = ""
	row.SecretSet = secret != ""
	httputil.RespondJSON(w, http.StatusCreated, row)
}

func UpdateEndpoint(w http.ResponseWriter, r *http.Request, endpoints EndpointStore, scope Scope) {
	id, ok := webhookIDFromParam(w, r)
	if !ok {
		return
	}
	existing, ok := endpointInScope(w, r, endpoints, id, scope)
	if !ok {
		return
	}
	req, ok := readEndpointRequest(w, r)
	if !ok {
		return
	}
	row, secret, ok := endpointFromRequest(w, req, scope, false)
	if !ok {
		return
	}
	row.ID = existing.ID
	row.CreatedBy = existing.CreatedBy
	if req.Enabled == nil {
		row.Enabled = existing.Enabled
	}
	if req.Secret == nil {
		secret = existing.Secret
	}
	var secretPtr *string
	if req.Secret != nil {
		secretPtr = &secret
	}
	if err := endpoints.Update(r.Context(), row, secretPtr); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "webhook_update_failed")
		return
	}
	updated, err := endpoints.FindByID(r.Context(), row.ID)
	if err != nil || updated == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "webhook_lookup_failed")
		return
	}
	updated.Secret = ""
	httputil.RespondJSON(w, http.StatusOK, updated)
}

func DeleteEndpoint(w http.ResponseWriter, r *http.Request, endpoints EndpointStore, scope Scope) {
	id, ok := webhookIDFromParam(w, r)
	if !ok {
		return
	}
	if _, ok := endpointInScope(w, r, endpoints, id, scope); !ok {
		return
	}
	if err := endpoints.Delete(r.Context(), id); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "webhook_delete_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func ListDeliveries(w http.ResponseWriter, r *http.Request, endpoints EndpointStore, deliveries DeliveryLister, scope Scope) {
	id, ok := webhookIDFromParam(w, r)
	if !ok {
		return
	}
	if _, ok := endpointInScope(w, r, endpoints, id, scope); !ok {
		return
	}
	rows, err := deliveries.ListByEndpoint(r.Context(), id, 50)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "webhook_deliveries_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, rows)
}

func readEndpointRequest(w http.ResponseWriter, r *http.Request) (endpointRequest, bool) {
	var req endpointRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return req, false
	}
	return req, true
}

func endpointFromRequest(w http.ResponseWriter, req endpointRequest, scope Scope, creating bool) (*models.WebhookEndpoint, string, bool) {
	name := strings.TrimSpace(req.Name)
	target := strings.TrimSpace(req.URL)
	if name == "" || len(name) > 120 {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_webhook_name")
		return nil, "", false
	}
	normalizedURL, errCode := normalizeWebhookURL(target)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return nil, "", false
	}
	events, errCode := normalizeWebhookEventTypes(req.EventTypes)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return nil, "", false
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	secret := ""
	if req.Secret != nil {
		secret = strings.TrimSpace(*req.Secret)
		if len(secret) > 1024 {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_webhook_secret")
			return nil, "", false
		}
	}
	return &models.WebhookEndpoint{
		AccountID:  scope.AccountID,
		CreatedBy:  scope.CreatedBy,
		Name:       name,
		URL:        normalizedURL,
		EventTypes: events,
		Enabled:    enabled,
	}, secret, true
}

// normalizeWebhookURL also refuses a host that is internal on its face, and a
// port outside service.WebhookPorts, so the tenant gets a clear answer when
// saving. That is not the enforcement: every delivery resolves the host again
// and refuses a non-public address or another port at dial time.
func normalizeWebhookURL(value string) (string, string) {
	if value == "" {
		return "", "invalid_webhook_url"
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return "", "invalid_webhook_url"
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", "invalid_webhook_url"
	}
	if parsed.User != nil {
		return "", "invalid_webhook_url"
	}
	if err := netguard.CheckHost(parsed.Hostname(), false); err != nil {
		if errors.Is(err, netguard.ErrBlockedAddress) {
			return "", "webhook_url_not_public"
		}
		return "", "invalid_webhook_url"
	}
	if port := parsed.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return "", "invalid_webhook_url"
		}
		if !slices.Contains(service.WebhookPorts, uint16(n)) {
			return "", "webhook_url_port_not_allowed"
		}
	}
	return parsed.String(), ""
}

func normalizeWebhookEventTypes(values []string) ([]string, string) {
	allowed := map[string]struct{}{}
	for _, eventType := range service.PanelWebhookEventTypes() {
		allowed[eventType] = struct{}{}
	}
	seen := map[string]struct{}{}
	var out []string
	for _, value := range values {
		eventType := strings.TrimSpace(value)
		if eventType == "" {
			continue
		}
		if _, ok := allowed[eventType]; !ok {
			return nil, "invalid_webhook_event_type"
		}
		if _, ok := seen[eventType]; ok {
			continue
		}
		seen[eventType] = struct{}{}
		out = append(out, eventType)
	}
	if len(out) == 0 {
		return nil, "webhook_event_type_required"
	}
	return out, ""
}

func webhookIDFromParam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "webhookID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_webhook_id")
		return uuid.Nil, false
	}
	return id, true
}

func endpointInScope(w http.ResponseWriter, r *http.Request, endpoints EndpointStore, id uuid.UUID, scope Scope) (*models.WebhookEndpoint, bool) {
	row, err := endpoints.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "webhook_lookup_failed")
		return nil, false
	}
	if row == nil || !sameScope(row.AccountID, scope.AccountID) {
		httputil.RespondError(w, http.StatusNotFound, "webhook_not_found")
		return nil, false
	}
	return row, true
}

func sameScope(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
