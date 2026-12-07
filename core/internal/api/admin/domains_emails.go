package admin

import (
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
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
