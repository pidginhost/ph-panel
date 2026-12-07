package reseller

import (
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
)

func (h *Handler) ListDomains(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	resellerID := mw.UserIDFromCtx(r.Context())

	domains, total, err := h.domains.ListByReseller(r.Context(), resellerID, pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domains_list_failed")
		return
	}
	httputil.RespondList(w, domains, pg.Page, pg.PerPage, total)
}

func (h *Handler) ListEmails(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	resellerID := mw.UserIDFromCtx(r.Context())

	emails, total, err := h.emails.ListByReseller(r.Context(), resellerID, pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "email_accounts_list_failed")
		return
	}
	httputil.RespondList(w, emails, pg.Page, pg.PerPage, total)
}
