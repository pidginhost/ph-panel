package admin

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type caaIssuersView struct {
	// Issuers are the operator's extra CA domains.
	Issuers []string `json:"issuers"`
	// Defaults are published on every domain whatever the list holds.
	Defaults []string `json:"defaults"`
}

// GetDNSCAAIssuers returns the extra CAA issuers published next to the
// built-in ones.
func (h *Handler) GetDNSCAAIssuers(w http.ResponseWriter, r *http.Request) {
	issuers, err := h.caa.ExtraIssuers(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "caa_issuers_load_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, caaIssuersView{Issuers: issuers, Defaults: service.DefaultCAAIssuers})
}

// PutDNSCAAIssuers replaces the extra issuer list and republishes the CAA
// records of every domain in the background.
func (h *Handler) PutDNSCAAIssuers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Issuers []string `json:"issuers"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Issuers == nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	issuers, err := h.caa.SetExtraIssuers(r.Context(), req.Issuers)
	switch {
	case errors.Is(err, service.ErrInvalidCAAIssuers):
		httputil.RespondErrorDetail(w, http.StatusBadRequest, "invalid_caa_issuers", err.Error())
		return
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "caa_issuers_save_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "dns_caa_issuers", service.CAAIssuersKey, map[string]any{"issuers": issuers})
	h.caaReconcile()
	httputil.RespondJSON(w, http.StatusOK, caaIssuersView{Issuers: issuers, Defaults: service.DefaultCAAIssuers})
}
