package admin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type dnsPrerequisitesView struct {
	Met     bool     `json:"met"`
	Reasons []string `json:"reasons"`
}

// nodeDNSClusterStatus is the node's DNS cluster status. Identity is nil
// until the node first heartbeats. Later sections (apply results,
// deletions, health samples) are added by dnsClusterStatusContributors.
type nodeDNSClusterStatus struct {
	Identity      *models.NodeDNSIdentity `json:"identity"`
	Prerequisites dnsPrerequisitesView    `json:"prerequisites"`
	// PendingDeletions counts zone deletions this node has not confirmed.
	PendingDeletions int `json:"pending_deletions"`
}

// dnsClusterStatusContributor fills one section of the status from a
// store that later DNS cluster features own.
type dnsClusterStatusContributor func(ctx context.Context, nodeID uuid.UUID, st *nodeDNSClusterStatus) error

type approveDNSPinRequest struct {
	// Pin is the base64 pending pin the operator reviewed.
	Pin string `json:"pin"`
}

// GetNodeDNSCluster returns the node's reported DNS identity and whether
// it meets the cluster prerequisites, with every reason it does not.
func (h *Handler) GetNodeDNSCluster(w http.ResponseWriter, r *http.Request) {
	node, ok := h.dnsClusterNode(w, r)
	if !ok {
		return
	}
	h.respondDNSClusterStatus(w, r, node)
}

// ApproveNodeDNSPin makes the node's pending transfer identity the one
// its peers trust. The body names the pin the operator reviewed; when a
// later heartbeat has replaced it, or nothing is pending, it is refused
// with 409 so a pin nobody saw is never approved.
func (h *Handler) ApproveNodeDNSPin(w http.ResponseWriter, r *http.Request) {
	node, ok := h.dnsClusterNode(w, r)
	if !ok {
		return
	}
	var req approveDNSPinRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	pin, err := base64.StdEncoding.DecodeString(req.Pin)
	if err != nil || len(pin) != 32 {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_pin")
		return
	}
	err = h.dnsIdentities.ApprovePendingPin(r.Context(), node.ID, mw.UserIDFromCtx(r.Context()), pin)
	switch {
	case errors.Is(err, repo.ErrDNSPinNotPending):
		httputil.RespondError(w, http.StatusConflict, "dns_pin_not_pending")
		return
	case err != nil:
		slog.ErrorContext(r.Context(), "approve dns pin", "node_id", node.ID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "dns_pin_approve_failed")
		return
	}
	h.respondDNSClusterStatus(w, r, node)
}

func (h *Handler) dnsClusterNode(w http.ResponseWriter, r *http.Request) (*models.Node, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return nil, false
	}
	node, err := h.nodes.FindByID(r.Context(), id)
	switch {
	case err != nil:
		slog.ErrorContext(r.Context(), "load node", "node_id", id, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "node_load_failed")
		return nil, false
	case node == nil:
		httputil.RespondError(w, http.StatusNotFound, "node_not_found")
		return nil, false
	}
	return node, true
}

func (h *Handler) respondDNSClusterStatus(w http.ResponseWriter, r *http.Request, node *models.Node) {
	ctx := r.Context()
	identity, err := h.dnsIdentities.Get(ctx, node.ID)
	if err != nil {
		slog.ErrorContext(ctx, "load dns identity", "node_id", node.ID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "dns_cluster_status_failed")
		return
	}
	health, err := h.nodeHealth.Get(ctx, node.ID)
	if err != nil {
		slog.ErrorContext(ctx, "load node health", "node_id", node.ID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "dns_cluster_status_failed")
		return
	}
	pending, err := repo.PendingZoneDeletions(ctx, h.db, node.ID)
	if err != nil {
		slog.ErrorContext(ctx, "count pending dns zone deletions", "node_id", node.ID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "dns_cluster_status_failed")
		return
	}
	st := nodeDNSClusterStatus{Identity: identity, PendingDeletions: pending}
	st.Prerequisites.Met, st.Prerequisites.Reasons = identity.PrerequisitesMet(node, health, time.Now(), h.config.HeartbeatStaleAfter)
	for _, contribute := range h.dnsClusterContributors {
		if err := contribute(ctx, node.ID, &st); err != nil {
			slog.ErrorContext(ctx, "build dns cluster status", "node_id", node.ID, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "dns_cluster_status_failed")
			return
		}
	}
	httputil.RespondJSON(w, http.StatusOK, st)
}
