package account

import (
	"context"
	"net/http"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/service/deliverability"
)

// GetDomainDeliverability checks whether the domain's published mail
// DNS records (MX, SPF, DKIM, DMARC, MTA-STS) are actually resolvable
// in public DNS and match what the panel wrote into the zone. It is a
// read-only diagnostic so a tenant on external DNS, or mid-propagation,
// can see exactly which record is missing or stale rather than debug
// silent mail failures.
func (h *Handler) GetDomainDeliverability(w http.ResponseWriter, r *http.Request) {
	domain, ok := h.accountDomainFromParam(w, r)
	if !ok {
		return
	}
	if !mw.HasDomainScope(r.Context(), domain.ID, false) {
		httputil.RespondError(w, http.StatusForbidden, "insufficient_scope")
		return
	}

	zone, err := h.dnsZones.FindByDomainID(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "zone_lookup_failed")
		return
	}
	if zone == nil {
		// No panel-managed zone for this domain: the panel has no
		// expected records to check against (the domain uses external
		// DNS end to end). Report that plainly rather than 404.
		httputil.RespondJSON(w, http.StatusOK, deliverabilityResponse{
			Domain:      domain.Name,
			ZoneManaged: false,
			Checks:      []deliverability.Check{},
		})
		return
	}

	records, err := h.dnsRecords.ListByZone(r.Context(), zone.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "record_lookup_failed")
		return
	}

	recs := make([]deliverability.Record, 0, len(records))
	for _, rec := range records {
		recs = append(recs, deliverability.Record{
			Type: rec.Type, Name: rec.Name, Content: rec.Content, Priority: rec.Priority,
		})
	}
	expected := deliverability.ExpectedFromRecords(domain.Name, recs)

	// Public DNS lookups are network-bound; cap the whole check so a
	// slow or unresponsive authoritative server cannot hang the request.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	checks := deliverability.CheckDomain(ctx, h.dnsResolver, domain.Name, expected)

	httputil.RespondJSON(w, http.StatusOK, deliverabilityResponse{
		Domain:      domain.Name,
		ZoneManaged: true,
		Checks:      checks,
	})
}

type deliverabilityResponse struct {
	Domain      string                 `json:"domain"`
	ZoneManaged bool                   `json:"zone_managed"`
	Checks      []deliverability.Check `json:"checks"`
}
