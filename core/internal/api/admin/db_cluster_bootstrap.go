package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type bootstrapDbClusterRequest struct {
	// AllowSingleNode is an explicit dev-only override that lets bootstrap
	// proceed with fewer than the etcd quorum minimum of three members.
	AllowSingleNode bool `json:"allow_single_node"`
}

// BootstrapDbCluster triggers agent-driven cluster bootstrap. It mints + seals
// the cluster's etcd PKI and Patroni credentials once, then pushes each member
// its bootstrap desired state over mTLS, returning the per-member phase.
func (h *Handler) BootstrapDbCluster(w http.ResponseWriter, r *http.Request) {
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "bootstrap_not_configured")
		return
	}
	if h.agentDialTLS == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "ca_not_configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_db_cluster_id")
		return
	}
	var req bootstrapDbClusterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	svc := service.NewDbClusterBootstrapService(
		h.dbClusters,
		h.encKeyring,
		service.NewEtcdBootstrapDialer(h.applyPusher),
		"",
		nil,
	)
	result, err := svc.Bootstrap(r.Context(), id, service.BootstrapOptions{AllowSingleNode: req.AllowSingleNode})
	if err != nil {
		status, code := dbClusterBootstrapError(err)
		httputil.RespondError(w, status, code)
		return
	}

	h.audit.Log(r, models.AuditUpdate, "db_cluster_bootstrap", id.String(), map[string]string{
		"cluster_id":        id.String(),
		"allow_single_node": boolString(req.AllowSingleNode),
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]any{"bootstrap": result})
}

func dbClusterBootstrapError(err error) (int, string) {
	switch {
	case errors.Is(err, service.ErrClusterNotFound):
		return http.StatusNotFound, "db_cluster_not_found"
	case errors.Is(err, service.ErrInsufficientQuorum):
		return http.StatusUnprocessableEntity, "db_cluster_insufficient_quorum"
	case errors.Is(err, service.ErrNoPrimary):
		return http.StatusUnprocessableEntity, "db_cluster_no_primary"
	case errors.Is(err, service.ErrClusterNotBootstrappable):
		return http.StatusUnprocessableEntity, "db_cluster_not_bootstrappable"
	default:
		return http.StatusInternalServerError, "db_cluster_bootstrap_failed"
	}
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}
