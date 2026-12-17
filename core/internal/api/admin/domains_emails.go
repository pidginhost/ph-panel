package admin

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func (h *Handler) ListAllDomains(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	domains, total, err := h.domains.ListAll(r.Context(), pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domains_list_failed")
		return
	}
	httputil.RespondList(w, domains, pg.Page, pg.PerPage, total)
}

func (h *Handler) ListAllEmails(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	emails, total, err := h.emails.ListAll(r.Context(), pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_accounts_list_failed")
		return
	}
	httputil.RespondList(w, emails, pg.Page, pg.PerPage, total)
}

// VerifyDomainOwnership marks a domain as owned by its account on the
// owner's word, the only way to verify a name the automatic checks refuse,
// such as one under the panel's or the fleet's own names. The first
// verification turns the domain's mail on; repeating it changes nothing.
func (h *Handler) VerifyDomainOwnership(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	d, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if d == nil || d.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	marked, err := h.domains.MarkOwnershipVerified(r.Context(), d.ID, models.OwnershipViaOwner)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ownership_verify_failed")
		return
	}
	if marked {
		h.audit.Log(r, models.AuditUpdate, "domain", d.ID.String(), map[string]string{
			"domain": d.Name, "ownership_verified_via": models.OwnershipViaOwner,
		})
		h.events.Emit(r.Context(), service.Event{
			Type: service.EventDomainOwnershipVerified, AccountID: d.AccountID, Domain: &models.Domain{ID: d.ID},
		})
	}
	if d, err = h.domains.FindByID(r.Context(), domainID); err != nil || d == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, d)
}
