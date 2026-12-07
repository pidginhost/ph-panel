package account

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/api/webhookapi"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

func (h *Handler) ListWebhookEvents(w http.ResponseWriter, r *http.Request) {
	webhookapi.ListEvents(w, r)
}

func (h *Handler) ListWebhooks(w http.ResponseWriter, r *http.Request) {
	webhookapi.ListEndpoints(w, r, h.webhooks, h.webhookScope(r))
}

func (h *Handler) CreateWebhook(w http.ResponseWriter, r *http.Request) {
	webhookapi.CreateEndpoint(w, r, h.webhooks, h.webhookScope(r))
}

func (h *Handler) UpdateWebhook(w http.ResponseWriter, r *http.Request) {
	webhookapi.UpdateEndpoint(w, r, h.webhooks, h.webhookScope(r))
}

func (h *Handler) DeleteWebhook(w http.ResponseWriter, r *http.Request) {
	webhookapi.DeleteEndpoint(w, r, h.webhooks, h.webhookScope(r))
}

func (h *Handler) ListWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	webhookapi.ListDeliveries(w, r, h.webhooks, h.deliveries, h.webhookScope(r))
}

func (h *Handler) webhookScope(r *http.Request) webhookapi.Scope {
	accountID := mw.AccountIDFromCtx(r.Context())
	userID := mw.UserIDFromCtx(r.Context())
	var createdBy *uuid.UUID
	if userID != uuid.Nil {
		createdBy = &userID
	}
	return webhookapi.Scope{AccountID: &accountID, CreatedBy: createdBy}
}
