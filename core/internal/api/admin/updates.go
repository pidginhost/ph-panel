package admin

import (
	"errors"
	"log/slog"
	"net/http"
	"sort"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// updatesResponse is what GET /admin/updates returns. The SPA
// renders three sections from this payload:
//
//   - Available versions (newest-first per channel) → operator
//     promotes one to be the panel-wide pin
//   - Currently pinned version + channel
//   - Per-node running version (read from node_health.agent_version,
//     populated by the heartbeat)
type updatesResponse struct {
	PinnedVersion string                  `json:"pinned_version"`
	Channel       string                  `json:"channel"`
	ListedChannel string                  `json:"listed_channel"`
	LastFetchedAt string                  `json:"last_fetched_at"`
	AptAvailable  []service.MirrorVersion `json:"apt_available"`
	RPMAvailable  []service.MirrorVersion `json:"rpm_available"`
	NodeVersions  []nodeVersionRow        `json:"node_versions"`
}

// nodeVersionRow is one row in the per-node running-version table.
// The SPA highlights rows where running != pinned so the operator
// can spot stragglers.
type nodeVersionRow struct {
	NodeID         string `json:"node_id"`
	NodeName       string `json:"node_name"`
	RunningVersion string `json:"running_version"`
}

// GetUpdates returns the current pin, the cached available
// versions per channel, and per-node running versions. The
// per-channel mirror lookup is cached (MirrorService polls the
// CDN on its own schedule); this handler is a cheap read.
//
// ?channel=stable|beta lists that channel instead of the saved one, so
// the operator can look at a channel before switching the fleet to it.
// channel in the response stays the saved setting; listed_channel names
// the channel the version lists are from.
func (h *Handler) GetUpdates(w http.ResponseWriter, r *http.Request) {
	pinned, _ := h.settings.Get(r.Context(), "agent.update.target_version")
	channel, _ := h.settings.Get(r.Context(), "agent.update.channel")
	if channel == "" {
		channel = "stable"
	}
	listed := channel
	if values, ok := r.URL.Query()["channel"]; ok {
		listed = values[0]
		if listed != "stable" && listed != "beta" {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_update_channel")
			return
		}
	}

	resp := updatesResponse{
		PinnedVersion: pinned,
		Channel:       channel,
		ListedChannel: listed,
		AptAvailable:  []service.MirrorVersion{},
		RPMAvailable:  []service.MirrorVersion{},
		NodeVersions:  []nodeVersionRow{},
	}

	if h.mirrorApt != nil {
		if ch, err := h.mirrorApt.List(listed); err == nil && ch != nil {
			resp.AptAvailable = ch.Versions
		} else if err != nil && !errors.Is(err, service.ErrChannelNotFound) {
			// Defensive: an unexpected error type from the mirror
			// shouldn't 500 the handler — the SPA renders an
			// empty list and the operator is no worse off than
			// they were before.
			slog.Warn("admin updates: apt mirror lookup failed", "error", err)
		}
		resp.LastFetchedAt = h.mirrorApt.LastFetchedAt().UTC().Format("2006-01-02T15:04:05Z")
	}
	if h.mirrorRPM != nil {
		if ch, err := h.mirrorRPM.List(listed); err == nil && ch != nil {
			resp.RPMAvailable = ch.Versions
		}
	}

	// Per-node running version table. Reads node_health for every
	// active node — that table holds agent_version straight from
	// the most recent heartbeat. Nodes that never heartbeated
	// surface as empty running_version so the SPA can flag them.
	nodes, _, _ := h.nodes.List(r.Context(), 1000, 0)
	rows := make([]nodeVersionRow, 0, len(nodes))
	for i := range nodes {
		n := &nodes[i]
		if n.Status != models.NodeStatusActive {
			continue
		}
		row := nodeVersionRow{
			NodeID:   n.ID.String(),
			NodeName: n.Name,
		}
		if hRow, _ := h.nodeHealth.Get(r.Context(), n.ID); hRow != nil {
			row.RunningVersion = hRow.AgentVersion
		}
		rows = append(rows, row)
	}
	// Stable order so the SPA table doesn't reshuffle on each load.
	sort.Slice(rows, func(i, j int) bool { return rows[i].NodeName < rows[j].NodeName })
	resp.NodeVersions = rows

	httputil.RespondJSON(w, http.StatusOK, resp)
}
