package account

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// emailFilterStore is the narrow persistence surface the internal filter
// endpoint needs. *repo.EmailAccountRepo satisfies it.
type emailFilterStore interface {
	FindByID(ctx context.Context, id uuid.UUID) (*models.EmailAccount, error)
	UpdateFilters(ctx context.Context, id uuid.UUID, filters []models.EmailFilter) error
}

// filterEventEmitter is the slice of the event dispatcher the handler
// uses to trigger an agent reprovision after a filter write.
// *service.EventDispatcher satisfies it.
type filterEventEmitter interface {
	Emit(ctx context.Context, e service.Event)
}

// InternalFilterHandler serves the service-token-guarded mail-filter API
// the webmail app calls. The caller is a trusted co-located service, so
// the email account is addressed directly by id from the URL with no
// user/account scope. Writes reuse the same validation and
// EventEmailUpdated reprovision path as the account-facing UI, keeping a
// single source of truth for what a valid filter set is and ensuring the
// managed Sieve script is regenerated.
type InternalFilterHandler struct {
	emails emailFilterStore
	events filterEventEmitter
}

// NewInternalFilterHandler builds the handler from the email store and
// the event dispatcher.
func NewInternalFilterHandler(emails emailFilterStore, events filterEventEmitter) *InternalFilterHandler {
	return &InternalFilterHandler{emails: emails, events: events}
}

// Routes mounts the read and write endpoints onto an already
// service-token-guarded router.
func (h *InternalFilterHandler) Routes(r chi.Router) {
	r.Get("/email-accounts/{emailID}/filters", h.Get)
	r.Put("/email-accounts/{emailID}/filters", h.Update)
}

type filtersResponse struct {
	Filters []models.EmailFilter `json:"filters"`
}

func (h *InternalFilterHandler) lookup(w http.ResponseWriter, r *http.Request) (*models.EmailAccount, bool) {
	emailID, err := uuid.Parse(chi.URLParam(r, "emailID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_email_id")
		return nil, false
	}
	email, err := h.emails.FindByID(r.Context(), emailID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_lookup_failed")
		return nil, false
	}
	// The service-token caller names the mailbox; it does not vouch for
	// its status. Only an active mailbox whose login is not suspended may
	// read or change filters: webmail acts for that login.
	if email == nil || email.Status != models.EmailStatusActive || email.LoginSuspended {
		httputil.RespondError(w, http.StatusNotFound, "email_account_not_found")
		return nil, false
	}
	return email, true
}

// Get returns the account's current filter set.
func (h *InternalFilterHandler) Get(w http.ResponseWriter, r *http.Request) {
	email, ok := h.lookup(w, r)
	if !ok {
		return
	}
	filters := email.Filters
	if filters == nil {
		filters = []models.EmailFilter{}
	}
	httputil.RespondJSON(w, http.StatusOK, filtersResponse{Filters: filters})
}

// Update validates and persists the filter set, then emits
// EventEmailUpdated so the agent reprovisions the managed Sieve script.
func (h *InternalFilterHandler) Update(w http.ResponseWriter, r *http.Request) {
	email, ok := h.lookup(w, r)
	if !ok {
		return
	}
	var req struct {
		Filters *[]models.EmailFilter `json:"filters"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Filters == nil {
		httputil.RespondError(w, http.StatusBadRequest, "filters_required")
		return
	}
	filters, errCode := normalizeEmailFilters(*req.Filters)
	if errCode != "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, errCode)
		return
	}
	if err := h.emails.UpdateFilters(r.Context(), email.ID, filters); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_filters_update_failed")
		return
	}
	email.Filters = filters
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventEmailUpdated, AccountID: email.AccountID, Email: email,
	})
	slog.Info("internal mail-filter update", "email_id", email.ID, "count", len(filters))
	httputil.RespondJSON(w, http.StatusOK, email)
}
