package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// --- Nodes ---

func (h *Handler) ListNodes(w http.ResponseWriter, r *http.Request) {
	pg := httputil.ParsePagination(r)
	nodes, total, err := h.nodes.List(r.Context(), pg.PerPage, pg.Offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "nodes_list_failed")
		return
	}

	type nodeWithCount struct {
		models.Node
		AccountCount int `json:"account_count"`
	}
	result := make([]nodeWithCount, 0, len(nodes))
	for _, n := range nodes {
		count, _ := h.nodes.AccountCount(r.Context(), n.ID)
		result = append(result, nodeWithCount{Node: n, AccountCount: count})
	}

	httputil.RespondList(w, result, pg.Page, pg.PerPage, total)
}

type createNodeRequest struct {
	Name              string  `json:"name"`
	Hostname          string  `json:"hostname"`
	IPAddress         string  `json:"ip_address"`
	IPv6Address       *string `json:"ipv6_address"`
	NodeType          string  `json:"node_type"`
	Mode              string  `json:"mode"`
	Status            string  `json:"status"`
	MaxAccounts       int     `json:"max_accounts"`
	Notes             string  `json:"notes"`
	AgentURL          *string `json:"agent_url"`
	AgentToken        string  `json:"agent_token"`
	DNSEnabled        bool    `json:"dns_enabled"`
	MailEnabled       bool    `json:"mail_enabled"`
	AppsEnabled       bool    `json:"apps_enabled"`
	RedisEnabled      bool    `json:"redis_enabled"`
	PostgresqlEnabled bool    `json:"postgresql_enabled"`
	MysqlEnabled      bool    `json:"mysql_enabled"`
}

func validNodeType(t string) bool {
	return t == models.NodeTypeHosting || t == models.NodeTypeDNSOnly || t == models.NodeTypeStatic
}

// defaultAgentURL fills in the control-plane dial URL from the node's IP
// when the caller did not supply one.
//
// The panel dials this URL to complete mTLS bootstrap, so a node created
// without it can never be bootstrapped — and the failure surfaces only
// later, as "agent_url is empty", once the operator has already run the
// installer on the target host. The cloud provisioner derives exactly
// this value from the address it allocates; deriving it here keeps the
// manually-registered node on the same footing. An explicit value always
// wins, so a node reachable on some other host or port stays reachable.
func defaultAgentURL(explicit, ipAddress string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	return service.DefaultAgentURL(ipAddress)
}

func updatedAgentURL(node *models.Node, requested *string) string {
	if requested != nil {
		return strings.TrimSpace(*requested)
	}
	if strings.TrimSpace(node.AgentURL) != "" {
		return node.AgentURL
	}
	return service.DefaultAgentURL(node.IPAddress)
}

func (h *Handler) CreateNode(w http.ResponseWriter, r *http.Request) {
	var req createNodeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	// name and hostname are optional — auto-detected from agent later

	if req.Mode == "" {
		req.Mode = models.NodeModeAllInOne
	}
	if req.NodeType == "" {
		req.NodeType = models.NodeTypeHosting
	}
	if !validNodeType(req.NodeType) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_type")
		return
	}
	if !h.allowInstaller(w, req.NodeType) {
		return
	}
	ipv6 := ""
	if req.IPv6Address != nil {
		var err error
		if ipv6, err = models.ValidateNodeIPv6(*req.IPv6Address); err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_ipv6_address")
			return
		}
	}
	agentURL := ""
	if req.AgentURL != nil {
		agentURL = *req.AgentURL
	}

	node := &models.Node{
		Name:              req.Name,
		Hostname:          req.Hostname,
		IPAddress:         req.IPAddress,
		IPv6Address:       ipv6,
		NodeType:          req.NodeType,
		Mode:              req.Mode,
		Status:            models.NodeStatusProvisioning,
		MaxAccounts:       req.MaxAccounts,
		Notes:             req.Notes,
		AgentURL:          defaultAgentURL(agentURL, req.IPAddress),
		AgentToken:        req.AgentToken,
		DNSEnabled:        req.DNSEnabled,
		MailEnabled:       req.MailEnabled,
		AppsEnabled:       req.AppsEnabled,
		RedisEnabled:      req.RedisEnabled,
		PostgresqlEnabled: req.PostgresqlEnabled,
		MysqlEnabled:      req.MysqlEnabled,
	}

	clearStaticServices(node)
	// No agent has reported for this node, so nothing says it can serve DNS.
	if node.NodeType == models.NodeTypeStatic {
		node.DNSEnabled = false
	}
	if err := h.nodes.Create(r.Context(), node); err != nil {
		if errors.Is(err, repo.ErrIPAddressExists) {
			httputil.RespondError(w, http.StatusConflict, "ip_address_in_use")
			return
		}
		httputil.RespondError(w, http.StatusConflict, "node_create_failed")
		return
	}

	h.audit.Log(r, models.AuditCreate, "node", node.ID.String(), map[string]string{"name": req.Name, "node_type": req.NodeType})
	httputil.RespondJSON(w, http.StatusCreated, node)
}

func (h *Handler) GetNode(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}

	node, err := h.nodes.FindByID(r.Context(), id)
	if err != nil || node == nil {
		httputil.RespondError(w, http.StatusNotFound, "node_not_found")
		return
	}

	services, _ := h.nodeServices.ListByNode(r.Context(), id)
	count, _ := h.nodes.AccountCount(r.Context(), id)

	httputil.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"node":          node,
		"services":      services,
		"account_count": count,
	})
}

func (h *Handler) UpdateNode(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}

	var req createNodeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.NodeType != "" && !validNodeType(req.NodeType) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_type")
		return
	}
	var ipv6 string
	if req.IPv6Address != nil {
		ipv6, err = models.ValidateNodeIPv6(*req.IPv6Address)
		if err != nil {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_ipv6_address")
			return
		}
	}

	errAgentTooOld := errors.New("agent_too_old")
	var node *models.Node
	changes := map[string]string{}
	// Apply the request to the locked row so omitted fields cannot revert a
	// concurrent type or address change.
	err = h.nodes.WithLocked(r.Context(), id, func(db repo.DBTX, current *models.Node) error {
		node = current
		before := *current
		if req.NodeType != "" && req.NodeType != node.NodeType {
			if req.NodeType == models.NodeTypeStatic && !service.SupportsStaticAgent(h.agentBinaryPath) {
				return errAgentTooOld
			}
			node.NodeType = req.NodeType
			changes["node_type"] = req.NodeType
		}
		if req.IPv6Address != nil && ipv6 != node.IPv6Address {
			node.IPv6Address = ipv6
			changes["ipv6_address"] = ipv6
		}

		if req.Name != "" {
			node.Name = req.Name
		}
		if req.Hostname != "" {
			node.Hostname = req.Hostname
		}
		node.IPAddress = req.IPAddress
		if req.Status != "" {
			node.Status = req.Status
		}
		node.Notes = req.Notes
		// An omitted value heals legacy rows that have no URL while preserving
		// existing overrides. An explicit empty string remains an operator's
		// way to disconnect a node without discarding its inventory address.
		node.AgentURL = updatedAgentURL(node, req.AgentURL)
		if req.AgentToken != "" {
			node.AgentToken = req.AgentToken
		}
		node.DNSEnabled = req.DNSEnabled
		node.MailEnabled = req.MailEnabled
		node.AppsEnabled = req.AppsEnabled
		node.RedisEnabled = req.RedisEnabled
		node.PostgresqlEnabled = req.PostgresqlEnabled
		node.MysqlEnabled = req.MysqlEnabled
		clearStaticServices(node)
		// An older agent keeps DNS off on a static node, so the panel would
		// publish zones that nothing serves.
		staticDNS := func(n *models.Node) bool { return n.NodeType == models.NodeTypeStatic && n.DNSEnabled }
		if staticDNS(node) && !staticDNS(&before) {
			health, err := h.nodeHealth.GetTx(r.Context(), db, id)
			if err != nil {
				return err
			}
			if health.IsStale(time.Now(), h.config.HeartbeatStaleAfter) || !health.HasCapability(models.DNSClusterCapability) {
				return errAgentTooOld
			}
		}

		tx, ok := db.(*sql.Tx)
		if !ok {
			return errors.New("node update is not transactional")
		}
		if err := h.clusterGuard.CheckNodeChange(r.Context(), tx, &before, node); err != nil {
			return err
		}
		locked := repo.NewNodeRepo(db)
		if node.NodeType == models.NodeTypeDNSOnly {
			if err := locked.DNSOnlyConflict(r.Context(), id); err != nil {
				return err
			}
		}
		if err := locked.Update(r.Context(), node); err != nil {
			return err
		}
		return h.clusterCapacity.CheckNodeDNSUpdate(r.Context(), tx, &before, node)
	})
	if errors.Is(err, sql.ErrNoRows) {
		httputil.RespondError(w, http.StatusNotFound, "node_not_found")
		return
	}

	if errors.Is(err, repo.ErrIPAddressExists) {
		httputil.RespondError(w, http.StatusConflict, "ip_address_in_use")
		return
	}
	if errors.Is(err, service.ErrDNSClusterCapacity) {
		httputil.RespondErrorDetail(w, http.StatusConflict, "dns_cluster_capacity", err.Error())
		return
	}
	if respondClusterRefusal(w, err) {
		return
	}
	for _, reason := range []error{errAgentTooOld, repo.ErrNodeHasAccounts, repo.ErrNodeInAllowList, repo.ErrNodeHasMigration} {
		if errors.Is(err, reason) {
			httputil.RespondError(w, http.StatusConflict, reason.Error())
			return
		}
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "update node", "node_id", id, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "node_update_failed")
		return
	}

	var auditDetails any
	if len(changes) > 0 {
		auditDetails = changes
	}
	h.audit.Log(r, models.AuditUpdate, "node", id.String(), auditDetails)
	httputil.RespondJSON(w, http.StatusOK, node)
}

func (h *Handler) DeleteNode(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}

	if h.backupSvc == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "backups_not_configured")
		return
	}
	orphaned, err := h.backupSvc.DeleteNode(r.Context(), id, func(ctx context.Context, node *models.Node) error {
		if h.provisioner != nil {
			return h.provisioner.DestroyNodeVM(ctx, node)
		}
		return nil
	})
	if err != nil {
		switch {
		case respondClusterRefusal(w, err):
		case errors.Is(err, repo.ErrNodeInUse):
			httputil.RespondError(w, http.StatusConflict, "node_in_use")
		case errors.Is(err, repo.ErrNodeMigrationInProgress):
			httputil.RespondError(w, http.StatusConflict, "node_migration_in_progress")
		case errors.Is(err, repo.ErrNodeCpanelMigrationInProgress):
			httputil.RespondError(w, http.StatusConflict, "node_cpanel_migration_in_progress")
		default:
			httputil.RespondError(w, http.StatusInternalServerError, "node_delete_failed: "+err.Error())
		}
		return
	}
	var auditDetails any
	if orphaned > 0 {
		slog.WarnContext(r.Context(), "deleted a node whose backup repository no other node uses; remove the repository from storage",
			"node_id", id, "snapshots", orphaned)
		auditDetails = map[string]string{"orphaned_backup_snapshots": strconv.Itoa(orphaned)}
	}

	h.audit.Log(r, models.AuditDelete, "node", id.String(), auditDetails)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// PushNodeConfig manually triggers a config push to the node's agent.
func (h *Handler) PushNodeConfig(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}

	if err := h.nodePush.PushNodeState(r.Context(), id); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, err.Error())
		return
	}

	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "pushed"})
}

// --- Node Services ---

type nodeServiceRequest struct {
	ServiceType string          `json:"service_type"`
	Engine      *string         `json:"engine"`
	Protocol    string          `json:"protocol"`
	Host        string          `json:"host"`
	Port        int             `json:"port"`
	RootPath    string          `json:"root_path"`
	ExtraConfig json.RawMessage `json:"extra_config"`
	IsDefault   bool            `json:"is_default"`
}

func (h *Handler) CreateNodeService(w http.ResponseWriter, r *http.Request) {
	nodeID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}

	node, err := h.nodes.FindByID(r.Context(), nodeID)
	if err != nil || node == nil {
		httputil.RespondError(w, http.StatusNotFound, "node_not_found")
		return
	}

	var req nodeServiceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	errors := make(httputil.FieldErrors)
	httputil.ValidateRequired(errors, "service_type", req.ServiceType)
	httputil.ValidateRequired(errors, "protocol", req.Protocol)
	httputil.ValidateRequired(errors, "host", req.Host)
	if req.Port == 0 {
		errors["port"] = "Port is required"
	}
	validateNodeServiceProtocol(errors, req.ServiceType, req.Protocol)
	if errors.HasErrors() {
		errors.Respond(w)
		return
	}

	if req.ExtraConfig == nil {
		req.ExtraConfig = json.RawMessage("{}")
	}

	svc := &models.NodeService{
		NodeID:      nodeID,
		ServiceType: req.ServiceType,
		Engine:      req.Engine,
		Protocol:    req.Protocol,
		Host:        req.Host,
		Port:        req.Port,
		RootPath:    req.RootPath,
		ExtraConfig: req.ExtraConfig,
		IsDefault:   req.IsDefault,
	}

	if err := h.nodeServices.Create(r.Context(), svc); err != nil {
		httputil.RespondError(w, http.StatusConflict, "node_service_create_failed")
		return
	}

	h.audit.Log(r, models.AuditCreate, "node_service", svc.ID.String(), map[string]string{"node": nodeID.String(), "type": req.ServiceType})
	httputil.RespondJSON(w, http.StatusCreated, svc)
}

func (h *Handler) UpdateNodeService(w http.ResponseWriter, r *http.Request) {
	serviceID, err := uuid.Parse(chi.URLParam(r, "serviceID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}

	svc, err := h.nodeServices.FindByID(r.Context(), serviceID)
	if err != nil || svc == nil {
		httputil.RespondError(w, http.StatusNotFound, "node_service_not_found")
		return
	}

	var req nodeServiceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	if req.ServiceType != "" {
		svc.ServiceType = req.ServiceType
	}
	svc.Engine = req.Engine
	if req.Protocol != "" {
		svc.Protocol = req.Protocol
	}
	if req.Host != "" {
		svc.Host = req.Host
	}
	if req.Port != 0 {
		svc.Port = req.Port
	}
	svc.RootPath = req.RootPath
	if req.ExtraConfig != nil {
		svc.ExtraConfig = req.ExtraConfig
	}
	svc.IsDefault = req.IsDefault

	errors := make(httputil.FieldErrors)
	validateNodeServiceProtocol(errors, svc.ServiceType, svc.Protocol)
	if errors.HasErrors() {
		errors.Respond(w)
		return
	}

	if err := h.nodeServices.Update(r.Context(), svc); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "node_service_update_failed")
		return
	}

	h.audit.Log(r, models.AuditUpdate, "node_service", serviceID.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, svc)
}

// validateNodeServiceProtocol applies the stored app connection protocol
// allowlist to a node service template. Provisioning copies the template into
// the app connection of every account placed on the node. Service types with
// no app are never provisioned and are left alone.
func validateNodeServiceProtocol(errors httputil.FieldErrors, serviceType, protocol string) {
	if _, missing := errors["protocol"]; missing {
		return
	}
	app, ok := models.ServiceTypeToApp[serviceType]
	if ok && !models.ValidAppConnectionProtocol(app, protocol) {
		errors["protocol"] = "not supported for this service type"
	}
}

func (h *Handler) DeleteNodeService(w http.ResponseWriter, r *http.Request) {
	serviceID, err := uuid.Parse(chi.URLParam(r, "serviceID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}

	if err := h.nodeServices.Delete(r.Context(), serviceID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "node_service_delete_failed")
		return
	}

	h.audit.Log(r, models.AuditDelete, "node_service", serviceID.String(), nil)
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (h *Handler) WithAgentBinary(path string) *Handler {
	h.agentBinaryPath = path
	return h
}

func (h *Handler) NodeInstaller(w http.ResponseWriter, _ *http.Request) {
	httputil.RespondJSON(w, http.StatusOK, map[string]bool{"static": service.SupportsStaticAgent(h.agentBinaryPath)})
}

func (h *Handler) allowInstaller(w http.ResponseWriter, kind string) bool {
	if kind == models.NodeTypeStatic && !service.SupportsStaticAgent(h.agentBinaryPath) {
		httputil.RespondError(w, http.StatusConflict, "agent_too_old")
		return false
	}
	return true
}

func clearStaticServices(n *models.Node) {
	if n.NodeType == models.NodeTypeStatic {
		n.MailEnabled, n.AppsEnabled = false, false
		n.RedisEnabled, n.PostgresqlEnabled, n.MysqlEnabled = false, false, false
	}
}
