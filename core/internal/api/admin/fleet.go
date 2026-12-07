package admin

import (
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// FleetHealthEntry is one row in the admin fleet-health dashboard
// response. Merges the node's static config with its latest heartbeat
// snapshot — both are nullable at the field level because a node that
// has never checked in has no health row, and an agent that cannot
// gather load readings on its host omits the Load sub-message.
//
// IsFresh is computed server-side from Config.HeartbeatStaleAfter so
// the frontend does not need to know the stale window (and so the
// dashboard stays consistent if the window is later tuned).
type FleetHealthEntry struct {
	NodeID       string `json:"node_id"`
	Name         string `json:"name"`
	Hostname     string `json:"hostname"`
	IPAddress    string `json:"ip_address"`
	Status       string `json:"status"`
	AgentVersion string `json:"agent_version,omitempty"`
	BuildHash    string `json:"build_hash,omitempty"`
	Bootstrapped bool   `json:"bootstrapped"`
	Revoked      bool   `json:"revoked"`

	// Time fields are optional — a never-seen node has ReceivedAt unset.
	ReceivedAt  *time.Time `json:"received_at,omitempty"`
	AgentSentAt *time.Time `json:"agent_sent_at,omitempty"`
	RevokedAt   *time.Time `json:"revoked_at,omitempty"`

	// UptimeSeconds and TenantCount are scalar from the agent; zero
	// means "not reported yet" for a never-seen node and "really zero"
	// for a fresh agent with no tenants — the frontend distinguishes
	// by looking at ReceivedAt.
	UptimeSeconds int64 `json:"uptime_seconds"`
	TenantCount   int32 `json:"tenant_count"`

	// Load fields are nullable (pointers) to distinguish "unknown"
	// from zero. A nil CPUPct means the agent did not report load;
	// a non-nil zero is genuinely idle.
	CPUPct         *float64 `json:"cpu_pct,omitempty"`
	MemPct         *float64 `json:"mem_pct,omitempty"`
	DiskPct        *float64 `json:"disk_pct,omitempty"`
	CPUCount       *int32   `json:"cpu_count,omitempty"`
	MemTotalBytes  *int64   `json:"mem_total_bytes,omitempty"`
	DiskTotalBytes *int64   `json:"disk_total_bytes,omitempty"`

	// IsFresh reports whether the node's last heartbeat is within the
	// configured staleness window. Never-seen nodes are never fresh.
	// Revoked nodes are never fresh either — we deliberately surface
	// revoked hosts as "offline" on the dashboard so operators see
	// the effect of phpanelctl revoke at a glance.
	IsFresh bool `json:"is_fresh"`
}

// FleetHealth lists every node with its latest heartbeat snapshot.
// Used by the admin fleet-health dashboard. The response is
// intentionally non-paginated — fleet sizes are O(100) and the
// dashboard wants the full picture; we can add pagination when a
// real operator hits latency on this endpoint.
func (h *Handler) FleetHealth(w http.ResponseWriter, r *http.Request) {
	// Cap is generous because fleets are small; paying for a second
	// round-trip on a hypothetical 10k-node fleet would be premature.
	nodes, _, err := h.nodes.List(r.Context(), 10_000, 0)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "fleet_list_failed")
		return
	}

	window := h.config.HeartbeatStaleAfter
	out := make([]FleetHealthEntry, 0, len(nodes))
	now := time.Now()

	for _, n := range nodes {
		entry := FleetHealthEntry{
			NodeID:       n.ID.String(),
			Name:         n.Name,
			Hostname:     n.Hostname,
			IPAddress:    n.IPAddress,
			Status:       n.Status,
			Bootstrapped: n.BootstrappedAt != nil,
			Revoked:      n.RevokedAt != nil,
			RevokedAt:    n.RevokedAt,
		}
		// health lookup is per-node; error here is surfaced as a row
		// with no health data rather than failing the whole fleet
		// response (one flaky lookup should not blank the dashboard).
		hs, err := h.nodeHealth.Get(r.Context(), n.ID)
		if err == nil && hs != nil {
			rx := hs.ReceivedAt
			entry.ReceivedAt = &rx
			if hs.AgentSentAt.Valid {
				t := hs.AgentSentAt.Time
				entry.AgentSentAt = &t
			}
			entry.AgentVersion = hs.AgentVersion
			entry.BuildHash = hs.BuildHash
			entry.UptimeSeconds = hs.UptimeSeconds
			entry.TenantCount = hs.TenantCount
			if hs.CPUPct.Valid {
				v := hs.CPUPct.Float64
				entry.CPUPct = &v
			}
			if hs.MemPct.Valid {
				v := hs.MemPct.Float64
				entry.MemPct = &v
			}
			if hs.DiskPct.Valid {
				v := hs.DiskPct.Float64
				entry.DiskPct = &v
			}
			if hs.CPUCount.Valid {
				v := hs.CPUCount.Int32
				entry.CPUCount = &v
			}
			if hs.MemTotalBytes.Valid {
				v := hs.MemTotalBytes.Int64
				entry.MemTotalBytes = &v
			}
			if hs.DiskTotalBytes.Valid {
				v := hs.DiskTotalBytes.Int64
				entry.DiskTotalBytes = &v
			}
			// Fresh iff non-zero received_at within window AND not
			// revoked. A revoked node whose agent is still alive will
			// keep heartbeating, but operators need to see it as
			// "offline" in the dashboard — the handshake check is the
			// authoritative enforcement and the dashboard should
			// reflect that posture.
			entry.IsFresh = !entry.Revoked && !hs.IsStale(now, window)
		}
		out = append(out, entry)
	}

	httputil.RespondJSON(w, http.StatusOK, out)
}

// FleetEvents returns a filtered slice of node_events for the admin
// event-drill-down UI. All filter parameters are optional query
// string knobs; zero means "any". Response is paginated — the UI
// feeds limit + offset back through on scroll / page change.
//
// The limit is capped at 1_000 server-side (also enforced in the
// repo) so a careless `?limit=1000000` still returns in bounded time.
func (h *Handler) FleetEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	filter := repo.EventFilter{
		EventType:    q.Get("event_type"),
		Severity:     q.Get("severity"),
		ResourceType: q.Get("resource_type"),
		ResourceID:   q.Get("resource_id"),
	}
	if raw := q.Get("node_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
			return
		}
		filter.NodeID = id
	}
	if raw := q.Get("since"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_since")
			return
		}
		filter.Since = t
	}
	if raw := q.Get("until"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_until")
			return
		}
		filter.Until = t
	}
	if q.Get("hide_routine") == "true" {
		filter.HideRoutine = true
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_limit")
			return
		}
		filter.Limit = n
	}
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_offset")
			return
		}
		filter.Offset = n
	}

	events, total, err := h.nodeEvents.ListFiltered(r.Context(), filter)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "events_list_failed")
		return
	}
	if events == nil {
		events = nil // keep nil → null in JSON; frontend treats as empty
	}

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"events": events,
		"total":  total,
		"limit":  clampLimit(filter.Limit),
		"offset": filter.Offset,
	})
}

// clampLimit mirrors the repo's limit normalisation so the response's
// limit field reflects the value actually applied rather than echoing
// whatever the caller asked for.
func clampLimit(n int) int {
	if n <= 0 {
		return 100
	}
	if n > 1000 {
		return 1000
	}
	return n
}

// FleetMetrics returns the latest sample per node for one metric type.
// The samples live in node_metrics rather than node_events: they are
// periodic telemetry, and at fleet scale they would bury the events an
// operator opened the page to read.
func (h *Handler) FleetMetrics(w http.ResponseWriter, r *http.Request) {
	metricType := r.URL.Query().Get("metric_type")
	if metricType == "" {
		httputil.RespondError(w, http.StatusBadRequest, "metric_type_required")
		return
	}
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_limit")
			return
		}
		limit = n
	}

	metrics, err := h.nodeMetrics.ListLatest(r.Context(), metricType, limit)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "metrics_list_failed")
		return
	}
	if metrics == nil {
		metrics = []models.NodeMetric{}
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"metrics":     metrics,
		"metric_type": metricType,
	})
}
