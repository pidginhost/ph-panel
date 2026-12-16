package account

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// SetDomainCAA turns the panel's CAA records on or off for a domain and
// pushes the zone when its records change. Body: {"enabled": bool}.
func (h *Handler) SetDomainCAA(w http.ResponseWriter, r *http.Request) {
	accountID := mw.AccountIDFromCtx(r.Context())
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	if domain == nil || domain.AccountID != accountID || domain.Status == models.DomainStatusDeleted {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if domain.CAAEnabled != *req.Enabled {
		if err := h.domains.SetCAAEnabled(r.Context(), domain.ID, *req.Enabled); err != nil {
			httputil.RespondError(w, http.StatusInternalServerError, "caa_update_failed")
			return
		}
		domain.CAAEnabled = *req.Enabled
		h.audit.Log(r, models.AuditUpdate, "domain", domain.ID.String(), map[string]any{
			"field":       "caa_enabled",
			"caa_enabled": domain.CAAEnabled,
		})
	}
	// Reconciled even when the setting did not change, so repeating a
	// request whose reconcile failed applies it.
	_, changed, err := h.caa.ReconcileDomain(r.Context(), domain.ID)
	if err != nil {
		slog.Error("caa: zone reconcile failed", "domain_id", domain.ID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "caa_update_failed")
		return
	}
	if changed {
		h.emitDnsChanged(r.Context(), domain)
	}
	httputil.RespondJSON(w, http.StatusOK, domain)
}

// validateCAARecord answers 422 invalid_caa_record, with the reason as the
// detail, when a CAA record's data is one the node would refuse.
func validateCAARecord(w http.ResponseWriter, recType, content string) bool {
	if !strings.EqualFold(recType, "CAA") {
		return true
	}
	if err := service.ValidateCAA(content); err != nil {
		httputil.RespondErrorDetail(w, http.StatusUnprocessableEntity, "invalid_caa_record", err.Error())
		return false
	}
	return true
}

// reconcileCAA re-applies the panel's CAA rule after a tenant changed a
// CAA record: a tenant apex CAA replaces the panel's rows, and they come
// back once the tenant has none. The record change is already saved, so a
// failure is logged and the next reconcile catches up.
func (h *Handler) reconcileCAA(ctx context.Context, zoneID uuid.UUID) {
	if h.caa == nil {
		return
	}
	if _, _, err := h.caa.Reconcile(ctx, zoneID); err != nil {
		slog.Error("caa: zone reconcile after a record change failed", "zone_id", zoneID, "error", err)
	}
}
