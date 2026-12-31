package admin

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// EnableStaticZone turns DNS on for one static site: the panel creates the
// site's zone, with the addresses of its names and of the fleet nameservers
// inside it, and sends it to the node. Repeating the request changes no
// records; it completes a request that was cut short and sends the zone again.
func (h *Handler) EnableStaticZone(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	zone, created, err := h.zoneCreator.EnableStaticZone(r.Context(), domainID)
	if err != nil {
		respondStaticZoneError(w, domainID, err)
		return
	}
	if created {
		h.audit.Log(r, models.AuditCreate, "dns_zone", zone.ID.String(), map[string]string{"domain_id": domainID.String()})
	}
	// As for a hosting domain, the zone is served without CAA records if
	// this fails, and the CAA worker or a repeated request adds them.
	_, changed, err := h.caa.Reconcile(r.Context(), zone.ID)
	if err != nil {
		slog.Warn("enable static zone: CAA records failed", "zone_id", zone.ID, "error", err)
	}
	if changed {
		// The records raised the serial.
		if zone, err = h.dnsZones.FindByDomainID(r.Context(), domainID); err != nil || zone == nil {
			httputil.RespondError(w, http.StatusInternalServerError, "zone_lookup_failed")
			return
		}
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil {
		httputil.RespondError(w, http.StatusInternalServerError, "domain_lookup_failed")
		return
	}
	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainDnsChanged, AccountID: domain.AccountID, Domain: domain,
		Replay: !created && !changed,
	})
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	h.respondDomainDNSZone(w, r, status, domain, zone)
}

func respondStaticZoneError(w http.ResponseWriter, domainID uuid.UUID, err error) {
	for _, refusal := range []struct {
		err    error
		status int
		code   string
	}{
		{service.ErrNotStaticAccount, http.StatusConflict, "not_static_account"},
		{service.ErrDomainIsAlias, http.StatusConflict, "domain_is_alias"},
		{service.ErrDomainNotRegistrable, http.StatusConflict, "domain_not_registrable"},
		{service.ErrNodeDNSDisabled, http.StatusConflict, "node_dns_disabled"},
		{service.ErrZoneDeletionPending, http.StatusConflict, "dns_zone_deletion_pending"},
		{service.ErrDNSClusterCapacity, http.StatusConflict, "dns_cluster_capacity"},
		{service.ErrFleetNameserversUnset, http.StatusServiceUnavailable, "dns_setup_required"},
		{service.ErrNodeAddressMissing, http.StatusServiceUnavailable, "dns_setup_required"},
		{service.ErrDomainRemoved, http.StatusNotFound, "domain_not_found"},
	} {
		if errors.Is(err, refusal.err) {
			httputil.RespondErrorDetail(w, refusal.status, refusal.code, err.Error())
			return
		}
	}
	if status, code := service.DomainNameErrorResponse(err); status != http.StatusInternalServerError {
		httputil.RespondErrorDetail(w, status, code, err.Error())
		return
	}
	slog.Error("enable static zone failed", "domain_id", domainID, "error", err)
	httputil.RespondError(w, http.StatusInternalServerError, "zone_create_failed")
}
