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

// GetDomainOwnership returns whether the account's ownership of a domain
// is verified and the TXT record that verifies it.
func (h *Handler) GetDomainOwnership(w http.ResponseWriter, r *http.Request) {
	h.serveOwnership(w, r, false)
}

// CheckDomainOwnership checks a domain's delegation and TXT record now. A
// refused check answers 429 with Retry-After and the current state.
func (h *Handler) CheckDomainOwnership(w http.ResponseWriter, r *http.Request) {
	h.serveOwnership(w, r, true)
}

func (h *Handler) serveOwnership(w http.ResponseWriter, r *http.Request, now bool) {
	if h.delegation == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "delegation_unavailable")
		return
	}
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	accountID := mw.AccountIDFromCtx(r.Context())
	var view service.OwnershipView
	if now {
		view, err = h.delegation.VerifyNow(r.Context(), accountID, domainID)
	} else {
		view, err = h.delegation.Ownership(r.Context(), accountID, domainID)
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
	default:
		httputil.RespondError(w, http.StatusInternalServerError, "ownership_check_failed")
	}
}
