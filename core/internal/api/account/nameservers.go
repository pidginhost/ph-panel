package account

import (
	"errors"
	"math"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type nameserversResponse struct {
	Configured  bool                     `json:"configured"`
	Nameservers []string                 `json:"nameservers"`
	Domains     []service.DelegationView `json:"domains"`
}

// WithDelegation attaches the delegation service. main.go owns it so one
// worker pool serves the process and shutdown can stop it.
func (h *Handler) WithDelegation(d *service.DelegationService) *Handler {
	h.delegation = d
	return h
}

// ListNameservers returns the fleet nameserver names to set at the
// registrar and the delegation status of each of the account's domains.
// It carries names only: never node IDs or addresses.
func (h *Handler) ListNameservers(w http.ResponseWriter, r *http.Request) {
	if h.delegation == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "delegation_unavailable")
		return
	}
	resp := nameserversResponse{Nameservers: []string{}, Domains: []service.DelegationView{}}
	fleet, err := h.fleetNS.Load(r.Context())
	if errors.Is(err, service.ErrFleetNameserversUnset) {
		httputil.RespondJSON(w, http.StatusOK, resp)
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "nameservers_load_failed")
		return
	}
	views, err := h.delegation.ListForAccount(r.Context(), mw.AccountIDFromCtx(r.Context()))
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "delegation_list_failed")
		return
	}
	resp.Configured = true
	for _, e := range fleet.Entries {
		resp.Nameservers = append(resp.Nameservers, e.Name)
	}
	for _, v := range views {
		if mw.HasDomainScope(r.Context(), v.DomainID, false) {
			resp.Domains = append(resp.Domains, v)
		}
	}
	httputil.RespondJSON(w, http.StatusOK, resp)
}

// GetDomainDelegation returns one domain's last delegation check.
func (h *Handler) GetDomainDelegation(w http.ResponseWriter, r *http.Request) {
	h.serveDelegation(w, r, false)
}

// CheckDomainDelegation checks one domain now. A refused check answers 429
// with Retry-After and the last cached result.
func (h *Handler) CheckDomainDelegation(w http.ResponseWriter, r *http.Request) {
	h.serveDelegation(w, r, true)
}

func (h *Handler) serveDelegation(w http.ResponseWriter, r *http.Request, now bool) {
	if h.delegation == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "delegation_unavailable")
		return
	}
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	if !h.requireStaticZone(w, r, domainID) {
		return
	}
	accountID := mw.AccountIDFromCtx(r.Context())
	var view service.DelegationView
	if now {
		view, err = h.delegation.CheckNow(r.Context(), accountID, domainID)
	} else {
		view, err = h.delegation.Get(r.Context(), accountID, domainID)
	}
	var limited service.ErrRateLimited
	switch {
	case err == nil:
		httputil.RespondJSON(w, http.StatusOK, view)
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(limited.RetryAfter.Seconds()))))
		httputil.RespondJSON(w, http.StatusTooManyRequests, view)
	case errors.Is(err, service.ErrDelegationDomainNotFound):
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
	case errors.Is(err, service.ErrFleetNameserversUnset):
		httputil.RespondError(w, http.StatusServiceUnavailable, "dns_setup_required")
	default:
		httputil.RespondError(w, http.StatusInternalServerError, "delegation_check_failed")
	}
}
