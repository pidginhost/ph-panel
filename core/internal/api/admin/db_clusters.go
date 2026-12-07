package admin

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// --- Database HA clusters (Patroni) ---

func validDbClusterEngine(e string) bool {
	return e == models.DbClusterEnginePostgreSQL || e == models.DbClusterEngineMariaDB
}

func validDbClusterSyncMode(m string) bool {
	switch m {
	case models.DbClusterSyncModeOff, models.DbClusterSyncModeOn, models.DbClusterSyncModeStrict:
		return true
	}
	return false
}

func validDbClusterEtcdTopology(t string) bool {
	return t == models.DbClusterEtcdDedicated || t == models.DbClusterEtcdColocated
}

func validDbClusterStatus(s string) bool {
	return s == models.DbClusterStatusActive || s == models.DbClusterStatusDisabled
}

func dbClusterNodeSupportsEngine(node *models.Node, engine string) bool {
	switch engine {
	case models.DbClusterEnginePostgreSQL:
		return node.PostgresqlEnabled
	case models.DbClusterEngineMariaDB:
		return node.MysqlEnabled
	default:
		return false
	}
}

func (h *Handler) ListDbClusters(w http.ResponseWriter, r *http.Request) {
	clusters, err := h.dbClusters.List(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "db_clusters_list_failed")
		return
	}
	if clusters == nil {
		clusters = []models.DbCluster{}
	}
	httputil.RespondJSON(w, http.StatusOK, clusters)
}

type createDbClusterRequest struct {
	Name         string `json:"name"`
	Engine       string `json:"engine"`
	EndpointHost string `json:"endpoint_host"`
	WritePort    int    `json:"write_port"`
	ReadPort     int    `json:"read_port"`
	MaxDatabases int    `json:"max_databases"`
	SyncMode     string `json:"sync_mode"`
	EtcdTopology string `json:"etcd_topology"`
	Status       string `json:"status"`
}

func (h *Handler) CreateDbCluster(w http.ResponseWriter, r *http.Request) {
	var req createDbClusterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	errs := make(httputil.FieldErrors)
	httputil.ValidateRequired(errs, "name", req.Name)
	httputil.ValidateRequired(errs, "engine", req.Engine)
	httputil.ValidateRequired(errs, "endpoint_host", req.EndpointHost)
	if req.Engine != "" && !validDbClusterEngine(req.Engine) {
		errs["engine"] = "Engine must be postgresql or mariadb"
	}
	if req.SyncMode != "" && !validDbClusterSyncMode(req.SyncMode) {
		errs["sync_mode"] = "Sync mode must be off, on or strict"
	}
	if req.EtcdTopology != "" && !validDbClusterEtcdTopology(req.EtcdTopology) {
		errs["etcd_topology"] = "Etcd topology must be dedicated or colocated"
	}
	if req.Status != "" && !validDbClusterStatus(req.Status) {
		errs["status"] = "Status must be active or disabled"
	}
	if req.WritePort < 0 || req.WritePort > 65535 {
		errs["write_port"] = "Write port must be between 0 and 65535"
	}
	if req.ReadPort < 0 || req.ReadPort > 65535 {
		errs["read_port"] = "Read port must be between 0 and 65535"
	}
	if req.MaxDatabases < 0 {
		errs["max_databases"] = "Max databases must be zero or positive"
	}
	if errs.HasErrors() {
		errs.Respond(w)
		return
	}

	cluster := &models.DbCluster{
		Name:         req.Name,
		Engine:       req.Engine,
		EndpointHost: req.EndpointHost,
		WritePort:    req.WritePort,
		ReadPort:     req.ReadPort,
		MaxDatabases: req.MaxDatabases,
		SyncMode:     req.SyncMode,
		EtcdTopology: req.EtcdTopology,
		Status:       req.Status,
	}
	if err := h.dbClusters.Create(r.Context(), cluster); err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "db_cluster_already_exists")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "db_cluster_create_failed")
		return
	}

	h.audit.Log(r, models.AuditCreate, "db_cluster", cluster.ID.String(), map[string]string{"name": cluster.Name, "engine": cluster.Engine})
	httputil.RespondJSON(w, http.StatusCreated, cluster)
}

func (h *Handler) GetDbCluster(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_db_cluster_id")
		return
	}

	cluster, err := h.dbClusters.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "db_cluster_find_failed")
		return
	}
	if cluster == nil {
		httputil.RespondError(w, http.StatusNotFound, "db_cluster_not_found")
		return
	}

	members, err := h.dbClusters.ListMembers(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "db_cluster_members_failed")
		return
	}
	if members == nil {
		members = []models.DbClusterMember{}
	}

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"cluster": cluster,
		"members": members,
	})
}

type addDbClusterMemberRequest struct {
	NodeID      string `json:"node_id"`
	PatroniName string `json:"patroni_name"`
	RestURL     string `json:"rest_url"`
	Role        string `json:"role"`
}

func (h *Handler) AddDbClusterMember(w http.ResponseWriter, r *http.Request) {
	clusterID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_db_cluster_id")
		return
	}

	cluster, err := h.dbClusters.FindByID(r.Context(), clusterID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "db_cluster_find_failed")
		return
	}
	if cluster == nil {
		httputil.RespondError(w, http.StatusNotFound, "db_cluster_not_found")
		return
	}

	var req addDbClusterMemberRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	errs := make(httputil.FieldErrors)
	httputil.ValidateRequired(errs, "node_id", req.NodeID)
	httputil.ValidateRequired(errs, "patroni_name", req.PatroniName)
	httputil.ValidateRequired(errs, "rest_url", req.RestURL)
	if req.Role != "" && req.Role != models.DbClusterMemberRoleLeader && req.Role != models.DbClusterMemberRoleReplica {
		errs["role"] = "Role must be leader or replica"
	}
	nodeID, parseErr := uuid.Parse(req.NodeID)
	if req.NodeID != "" && parseErr != nil {
		errs["node_id"] = "Node id must be a valid UUID"
	}
	if errs.HasErrors() {
		errs.Respond(w)
		return
	}

	node, err := h.nodes.FindByID(r.Context(), nodeID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "node_find_failed")
		return
	}
	if node == nil {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "node_not_found")
		return
	}
	if !dbClusterNodeSupportsEngine(node, cluster.Engine) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "node_database_engine_not_enabled")
		return
	}

	member := &models.DbClusterMember{
		ClusterID:   clusterID,
		NodeID:      nodeID,
		PatroniName: req.PatroniName,
		RestURL:     req.RestURL,
		Role:        req.Role,
	}
	if err := h.dbClusters.AddMember(r.Context(), member); err != nil {
		if isUniqueViolation(err) {
			httputil.RespondError(w, http.StatusConflict, "db_cluster_member_already_exists")
			return
		}
		if errors.Is(err, sql.ErrNoRows) {
			httputil.RespondError(w, http.StatusUnprocessableEntity, "node_database_engine_not_enabled")
			return
		}
		httputil.RespondError(w, http.StatusInternalServerError, "db_cluster_member_add_failed")
		return
	}

	h.audit.Log(r, models.AuditUpdate, "db_cluster", clusterID.String(), map[string]string{"add_member_node": nodeID.String(), "patroni_name": member.PatroniName})
	httputil.RespondJSON(w, http.StatusCreated, member)
}
