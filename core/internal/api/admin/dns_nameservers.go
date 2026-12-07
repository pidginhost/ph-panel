package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// respondClusterRefusal answers the DNS cluster guard refusals with 409
// and reports whether err was one of them.
func respondClusterRefusal(w http.ResponseWriter, err error) bool {
	for _, refusal := range []struct {
		err  error
		code string
	}{
		{service.ErrClusterMoveUnavailable, "dns_cluster_move_unavailable"},
		{service.ErrClusterNodeInUse, "dns_cluster_node_in_use"},
		{service.ErrSignedZoneMove, "dnssec_move_unavailable"},
		{service.ErrDNSSECStatusUnreadable, "dnssec_status_unreadable"},
		{service.ErrZoneDeletionPending, "dns_zone_deletion_pending"},
		{service.ErrNodeZoneDeletionPending, "dns_zone_deletion_pending"},
		{service.ErrPublisherRetirementUnavailable, "publisher_retirement_unavailable"},
	} {
		if errors.Is(err, refusal.err) {
			httputil.RespondErrorDetail(w, http.StatusConflict, refusal.code, err.Error())
			return true
		}
	}
	return false
}

// nameserverLookupTimeout bounds each A/AAAA lookup so a slow resolver
// cannot stall the settings page.
const nameserverLookupTimeout = 2 * time.Second

// nameserverLookup resolves a hostname to its A and AAAA addresses.
type nameserverLookup func(ctx context.Context, host string) ([]netip.Addr, error)

func defaultNameserverLookup(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

type nameserverEntryView struct {
	Name     string   `json:"name"`
	NodeID   string   `json:"node_id"`
	NodeName string   `json:"node_name"`
	Warnings []string `json:"warnings"`
}

type nameserversView struct {
	Revision int64                 `json:"revision"`
	Entries  []nameserverEntryView `json:"entries"`
	// Stage is set when the edit was staged instead of written.
	Stage *service.StageJob `json:"stage,omitempty"`
}

type putNameserversRequest struct {
	Revision int64                     `json:"revision"`
	Entries  []service.FleetNameserver `json:"entries"`
}

// GetDNSNameservers returns the fleet nameserver list with per-entry
// warnings. Revision 0 and no entries means it is not configured.
func (h *Handler) GetDNSNameservers(w http.ResponseWriter, r *http.Request) {
	cur, err := h.fleetNS.Load(r.Context())
	if err != nil && !errors.Is(err, service.ErrFleetNameserversUnset) {
		httputil.RespondError(w, http.StatusInternalServerError, "nameservers_load_failed")
		return
	}
	view := nameserversView{Revision: cur.Revision, Entries: []nameserverEntryView{}}
	for _, e := range cur.Entries {
		entry := nameserverEntryView{Name: e.Name, NodeID: e.NodeID.String(), Warnings: []string{}}
		node, err := h.nodes.FindByID(r.Context(), e.NodeID)
		switch {
		case err != nil:
			httputil.RespondError(w, http.StatusInternalServerError, "nameservers_load_failed")
			return
		case node == nil:
			entry.Warnings = append(entry.Warnings, "node not found")
		default:
			entry.NodeName = node.Name
			entry.Warnings = append(entry.Warnings, h.nameserverWarnings(r.Context(), e.Name, node)...)
		}
		view.Entries = append(view.Entries, entry)
	}
	httputil.RespondJSON(w, http.StatusOK, view)
}

// PutDNSNameservers replaces the list. The body's revision must match the
// stored one so two operators editing at once cannot overwrite each other.
func (h *Handler) PutDNSNameservers(w http.ResponseWriter, r *http.Request) {
	var req putNameserversRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	saved, stage, err := h.fleetNS.SaveAtRevision(r.Context(), req.Revision, req.Entries)
	switch {
	case errors.Is(err, service.ErrInvalidFleetNameservers):
		httputil.RespondErrorDetail(w, http.StatusBadRequest, "invalid_nameservers", err.Error())
		return
	case errors.Is(err, service.ErrFleetNameserversConflict):
		httputil.RespondError(w, http.StatusConflict, "nameservers_revision_conflict")
		return
	case errors.Is(err, service.ErrDNSClusterCapacity):
		httputil.RespondErrorDetail(w, http.StatusConflict, "dns_cluster_capacity", err.Error())
		return
	case errors.Is(err, service.ErrNSStageInProgress):
		httputil.RespondErrorDetail(w, http.StatusConflict, "nameserver_stage_in_progress", err.Error())
		return
	case errors.Is(err, service.ErrPublisherRetirementUnavailable):
		httputil.RespondErrorDetail(w, http.StatusConflict, "publisher_retirement_unavailable", err.Error())
		return
	case errors.Is(err, service.ErrNameserverAddresses):
		httputil.RespondErrorDetail(w, http.StatusConflict, "nameserver_addresses_mismatch", err.Error())
		return
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "nameservers_save_failed")
		return
	}
	details := map[string]any{"revision": saved.Revision, "entries": saved.Entries}
	status := http.StatusOK
	if stage != nil {
		details = map[string]any{"base_revision": stage.BaseRevision, "entries": stage.Entries, "stage_id": stage.ID}
		status = http.StatusAccepted
	}
	h.audit.Log(r, models.AuditUpdate, "dns_nameservers", service.FleetNameserversKey, details)
	view := nameserversView{Revision: saved.Revision, Entries: make([]nameserverEntryView, len(saved.Entries)), Stage: stage}
	for i, e := range saved.Entries {
		view.Entries[i] = nameserverEntryView{Name: e.Name, NodeID: e.NodeID.String(), Warnings: []string{}}
	}
	httputil.RespondJSON(w, status, view)
}

type nameserverStageView struct {
	// Stage is the latest stage, or null when none ran.
	Stage *service.StageJob `json:"stage"`
}

type nameserverStageRequest struct {
	Action string `json:"action"`
}

// GetDNSNameserverStage returns the latest fleet nameserver stage with its
// phase, blocking reason and zone progress.
func (h *Handler) GetDNSNameserverStage(w http.ResponseWriter, r *http.Request) {
	stage, err := h.nsStage.Status(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "nameserver_stage_load_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, nameserverStageView{Stage: stage})
}

// PostDNSNameserverStage acts on the stage; {"action":"cancel"} withdraws
// an unpublished stage. The service records the audit entry with the
// cancellation.
func (h *Handler) PostDNSNameserverStage(w http.ResponseWriter, r *http.Request) {
	var req nameserverStageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Action != "cancel" {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	err := h.nsStage.Cancel(r.Context(), mw.UserIDFromCtx(r.Context()))
	switch {
	case errors.Is(err, service.ErrNSStageNotFound):
		httputil.RespondError(w, http.StatusNotFound, "nameserver_stage_not_found")
		return
	case errors.Is(err, service.ErrNSStageActivated):
		httputil.RespondErrorDetail(w, http.StatusConflict, "nameserver_stage_activated", err.Error())
		return
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "nameserver_stage_cancel_failed")
		return
	}
	h.GetDNSNameserverStage(w, r)
}

// nameserverWarnings reports node state that would stop the name from
// serving and whether its A/AAAA records match the node's literal
// addresses. Non-literal legacy address values are not compared.
func (h *Handler) nameserverWarnings(ctx context.Context, name string, node *models.Node) []string {
	var warnings []string
	if node.Status != models.NodeStatusActive {
		warnings = append(warnings, "node is not active")
	}
	if !node.DNSEnabled {
		warnings = append(warnings, "node is not DNS-enabled")
	}
	want := map[netip.Addr]bool{}
	for _, s := range []string{node.IPAddress, node.IPv6Address} {
		if a, err := netip.ParseAddr(s); err == nil {
			want[a.Unmap()] = true
		}
	}
	if len(want) == 0 {
		return warnings
	}
	lookupCtx, cancel := context.WithTimeout(ctx, nameserverLookupTimeout)
	defer cancel()
	addrs, err := h.nsLookup(lookupCtx, name)
	if err != nil {
		return append(warnings, "lookup failed: "+err.Error())
	}
	got := map[netip.Addr]bool{}
	for _, a := range addrs {
		got[a.Unmap()] = true
	}
	if len(got) != len(want) {
		return append(warnings, "does not resolve to node address")
	}
	for a := range want {
		if !got[a] {
			return append(warnings, "does not resolve to node address")
		}
	}
	return warnings
}

type nameserverApplyView struct {
	Job               *models.NSApplyJob          `json:"job"`
	PendingZones      []models.NSApplyPendingZone `json:"pending_zones"`
	PendingZonesTotal int                         `json:"pending_zones_total"`
}

// StartDNSNameserverApply starts the job that rewrites every zone's apex
// NS to the committed fleet nameservers and then checks what each node
// serves.
func (h *Handler) StartDNSNameserverApply(w http.ResponseWriter, r *http.Request) {
	job, err := h.nsApply.Start(r.Context(), mw.UsernameFromCtx(r.Context()))
	switch {
	case errors.Is(err, service.ErrFleetNameserversUnset):
		httputil.RespondError(w, http.StatusConflict, "nameservers_not_configured")
		return
	case errors.Is(err, service.ErrNSApplyRunning):
		httputil.RespondError(w, http.StatusConflict, "nameserver_apply_running")
		return
	case errors.Is(err, service.ErrNSApplyRevisionChanged):
		httputil.RespondError(w, http.StatusConflict, "nameservers_revision_conflict")
		return
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "nameserver_apply_start_failed")
		return
	}
	h.audit.Log(r, models.AuditCreate, "dns_nameserver_apply", job.ID.String(), map[string]any{
		"revision":    job.SettingsRevision,
		"nameservers": job.Nameservers,
	})
	httputil.RespondJSON(w, http.StatusAccepted, nameserverApplyView{Job: job, PendingZones: []models.NSApplyPendingZone{}})
}

// GetDNSNameserverApply returns the latest job with its counts and up to
// service.NSApplyPendingListLimit zones its last check found wrong. job is
// null when none has run.
func (h *Handler) GetDNSNameserverApply(w http.ResponseWriter, r *http.Request) {
	job, pending, total, err := h.nsApply.Status(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "nameserver_apply_load_failed")
		return
	}
	if pending == nil {
		pending = []models.NSApplyPendingZone{}
	}
	httputil.RespondJSON(w, http.StatusOK, nameserverApplyView{Job: job, PendingZones: pending, PendingZonesTotal: total})
}

// CancelDNSNameserverApply stops the unfinished job. Zones it already
// rewrote stay rewritten.
func (h *Handler) CancelDNSNameserverApply(w http.ResponseWriter, r *http.Request) {
	job, err := h.nsApply.Cancel(r.Context())
	switch {
	case errors.Is(err, service.ErrNSApplyNotRunning):
		httputil.RespondError(w, http.StatusConflict, "nameserver_apply_not_running")
		return
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "nameserver_apply_cancel_failed")
		return
	}
	h.audit.Log(r, models.AuditUpdate, "dns_nameserver_apply", job.ID.String(), map[string]any{"phase": job.Phase})
	httputil.RespondJSON(w, http.StatusOK, nameserverApplyView{Job: job, PendingZones: []models.NSApplyPendingZone{}})
}
