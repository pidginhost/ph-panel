package account

import (
	"errors"
	"net/http"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// respondLimitError answers an error from a LimitChecker Add call when the
// plan-limit guard produced it: 403 with the limit message when the account
// is at its limit, 500 when the guard itself failed. It reports false for an
// error from the insert, which the caller maps as it always has.
func respondLimitError(w http.ResponseWriter, err error) bool {
	var limitErr *service.LimitError
	switch {
	case errors.As(err, &limitErr):
		httputil.RespondError(w, http.StatusForbidden, limitErr.Error())
	case errors.Is(err, service.ErrLimitGuard):
		httputil.RespondError(w, http.StatusInternalServerError, "limit_check_failed")
	default:
		return false
	}
	return true
}

// respondZoneAdmission answers the refusals to add or remove a zone with 409 and
// reports whether err was one of them.
func respondZoneAdmission(w http.ResponseWriter, err error) bool {
	for _, refusal := range []struct {
		err  error
		code string
	}{
		{service.ErrDNSClusterCapacity, "dns_cluster_capacity"},
		{service.ErrZoneDeletionPending, "dns_zone_deletion_pending"},
		{repo.ErrZoneHoldsNameservers, "zone_holds_nameservers"},
	} {
		if errors.Is(err, refusal.err) {
			httputil.RespondErrorDetail(w, http.StatusConflict, refusal.code, refusal.err.Error())
			return true
		}
	}
	return false
}
