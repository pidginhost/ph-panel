package account

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// maxErrorPageRequestBytes allows JSON escaping overhead while bounding
// the decoder allocation before the stored 64 KiB content cap is checked.
const maxErrorPageRequestBytes = models.DomainErrorPageMaxContentBytes*6 + 1024

// ListDomainErrorPages returns the custom error pages for a domain.
func (h *Handler) ListDomainErrorPages(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	pages, err := h.errorPages.ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "error_pages_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, pages)
}

// SetDomainErrorPage upserts the custom HTML for one status code.
func (h *Handler) SetDomainErrorPage(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	code, ok := parseErrorPageStatusCode(w, r)
	if !ok {
		return
	}

	var req struct {
		ContentHTML string `json:"content_html"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxErrorPageRequestBytes)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			httputil.RespondError(w, http.StatusRequestEntityTooLarge, "error_page_content_too_large")
			return
		}
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.ContentHTML == "" {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "error_page_content_empty")
		return
	}
	if len(req.ContentHTML) > models.DomainErrorPageMaxContentBytes {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "error_page_content_too_large")
		return
	}
	if !models.ValidDomainErrorPageContent(req.ContentHTML) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "error_page_content_invalid")
		return
	}

	page := &models.DomainErrorPage{
		AccountID:   accountID,
		DomainID:    domain.ID,
		StatusCode:  code,
		ContentHTML: req.ContentHTML,
	}
	if err := h.errorPages.Upsert(r.Context(), page); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "error_page_save_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditUpdate, "domain_error_page", page.ID.String(), map[string]string{
		"domain":      domain.Name,
		"status_code": strconv.Itoa(code),
	})
	httputil.RespondJSON(w, http.StatusOK, page)
}

// DeleteDomainErrorPage removes the override for one status code.
func (h *Handler) DeleteDomainErrorPage(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domain, ok := h.errorPageDomainFromParam(w, r, accountID)
	if !ok {
		return
	}
	code, ok := parseErrorPageStatusCode(w, r)
	if !ok {
		return
	}
	if err := h.errorPages.DeleteByDomainAndCode(r.Context(), domain.ID, code); err != nil {
		httputil.RespondError(w, http.StatusNotFound, "error_page_not_found")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainUpdated, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditDelete, "domain_error_page", domain.ID.String(), map[string]string{
		"domain":      domain.Name,
		"status_code": strconv.Itoa(code),
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// errorPageDomainFromParam resolves and account-scopes the {domainID}
// path param, writing the error response itself on failure.
func (h *Handler) errorPageDomainFromParam(w http.ResponseWriter, r *http.Request, accountID uuid.UUID) (*models.Domain, bool) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return nil, false
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return nil, false
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return nil, false
	}
	return domain, true
}

func parseErrorPageStatusCode(w http.ResponseWriter, r *http.Request) (int, bool) {
	code, err := strconv.Atoi(chi.URLParam(r, "code"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_error_page_status_code")
		return 0, false
	}
	if !models.ValidDomainErrorPageStatusCode(code) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_error_page_status_code")
		return 0, false
	}
	return code, true
}
