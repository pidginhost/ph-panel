package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

var (
	adminDNSZoneNameRe  = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]{0,253}[a-zA-Z0-9])?$`)
	adminDNSClusterIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
)

// DNSClusterHealthResponse is the DNS health page: the latest persisted
// poll of every zone copy, grouped by DNS node, with each node's last
// cluster apply result and pending deletions.
type DNSClusterHealthResponse struct {
	// CheckedAt is when this response was built; LastPollAt is the last
	// complete health sample and each zone row has its own checked_at.
	CheckedAt  time.Time  `json:"checked_at"`
	LastPollAt *time.Time `json:"last_poll_at"`
	NextPollAt *time.Time `json:"next_poll_at"`
	// PollError says why the latest poll wrote nothing.
	PollError    string `json:"poll_error,omitempty"`
	ClusterError string `json:"cluster_error,omitempty"`
	// Clustered is set while two or more nodes publish or are staged now.
	Clustered    bool                                  `json:"clustered"`
	Nodes        []DNSNodeHealth                       `json:"nodes"`
	Publications []service.DNSClusterPublicationStatus `json:"publications"`
}

// DNSNodeHealth is one DNS node. Status is, worst first, "error" (agent
// URL missing, no recent heartbeat or cluster identity, an apply failed or
// blocked, a cluster node reporting blocked, missing prerequisites or no
// valid identity, a zone missing or expired), "degraded" (a cluster node
// reporting degraded, a zone differs or is unknown, conflicts, interrupted
// transfers or a failing deletion), "configuring" (a cluster node reporting configuring),
// "empty" (no zone copies) or "healthy". Error names the problem for every
// status but empty and healthy.
type DNSNodeHealth struct {
	Node   models.Node                    `json:"node"`
	Status string                         `json:"status"`
	Error  string                         `json:"error,omitempty"`
	Apply  *service.DNSClusterApplyStatus `json:"apply"`
	// TransfersInterruptedBy lists the peers that have not applied a
	// configuration since this node's new transfer pin was approved.
	TransfersInterruptedBy []uuid.UUID                         `json:"transfers_interrupted_by"`
	PendingDeletions       []service.DNSClusterPendingDeletion `json:"pending_deletions"`
	Zones                  []service.DNSClusterZoneHealth      `json:"zones"`
}

type DNSPromoteZoneRequest struct {
	NodeID        string   `json:"node_id"`
	Zone          string   `json:"zone"`
	NotifyRemotes []string `json:"notify_remotes"`
	ACL           string   `json:"acl"`
}

type DNSPromoteZoneResponse struct {
	NodeID  string `json:"node_id"`
	Zone    string `json:"zone"`
	Success bool   `json:"success"`
	Message string `json:"message"`
	Serial  uint32 `json:"serial"`
}

type DNSSECStatusResult struct {
	NodeID     string   `json:"node_id"`
	Zone       string   `json:"zone"`
	Enabled    bool     `json:"enabled"`
	Policy     string   `json:"policy,omitempty"`
	DSRecords  []string `json:"ds_records"`
	KeySummary []string `json:"key_summary"`
}

type setDNSSECRequest struct {
	NodeID  string `json:"node_id"`
	Zone    string `json:"zone"`
	Enabled bool   `json:"enabled"`
	Policy  string `json:"policy"`
}

type rotateDNSSECKeyRequest struct {
	NodeID  string `json:"node_id"`
	Zone    string `json:"zone"`
	KeyType string `json:"key_type"`
}

type confirmDNSSECKSKSubmittedRequest struct {
	NodeID             string `json:"node_id"`
	Zone               string `json:"zone"`
	ParentDSTTLSeconds uint32 `json:"parent_ds_ttl_seconds"`
}

// DNSClusterHealth returns the persisted DNS cluster health of every
// DNS-enabled node. It calls no agent: the health poller samples every
// publisher and primary every five minutes.
func (h *Handler) DNSClusterHealth(w http.ResponseWriter, r *http.Request) {
	nodes, err := h.nodes.ListDNSEnabled(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "dns_nodes_list_failed")
		return
	}
	rep, err := h.dnsHealth.Report(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "read dns cluster health", "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "dns_health_failed")
		return
	}
	zones := map[uuid.UUID][]service.DNSClusterZoneHealth{}
	for _, z := range rep.Zones {
		zones[z.NodeID] = append(zones[z.NodeID], z)
	}
	resp := DNSClusterHealthResponse{
		CheckedAt:    time.Now().UTC(),
		LastPollAt:   rep.LastPollAt,
		NextPollAt:   rep.NextPollAt,
		PollError:    rep.PollError,
		ClusterError: rep.ClusterError,
		Clustered:    rep.Clustered,
		Nodes:        make([]DNSNodeHealth, 0, len(nodes)),
		Publications: rep.Publications,
	}
	now := time.Now()
	for i := range nodes {
		identity, err := h.dnsIdentities.Get(r.Context(), nodes[i].ID)
		if err != nil {
			slog.ErrorContext(r.Context(), "load dns identity", "node_id", nodes[i].ID, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "dns_health_failed")
			return
		}
		beat, err := h.nodeHealth.Get(r.Context(), nodes[i].ID)
		if err != nil {
			slog.ErrorContext(r.Context(), "load node health", "node_id", nodes[i].ID, "error", err)
			httputil.RespondError(w, http.StatusInternalServerError, "dns_health_failed")
			return
		}
		item := DNSNodeHealth{
			Node:                   nodes[i],
			Zones:                  zones[nodes[i].ID],
			TransfersInterruptedBy: rep.Interrupted[nodes[i].ID],
			PendingDeletions:       rep.Deletions[nodes[i].ID],
		}
		if a, ok := rep.Apply[nodes[i].ID]; ok {
			item.Apply = &a
		}
		if item.Zones == nil {
			item.Zones = []service.DNSClusterZoneHealth{}
		}
		if item.TransfersInterruptedBy == nil {
			item.TransfersInterruptedBy = []uuid.UUID{}
		}
		if item.PendingDeletions == nil {
			item.PendingDeletions = []service.DNSClusterPendingDeletion{}
		}
		item.Status, item.Error = dnsNodeStatus(&item, identity, beat, now, h.config.HeartbeatStaleAfter)
		resp.Nodes = append(resp.Nodes, item)
	}
	httputil.RespondJSON(w, http.StatusOK, resp)
}

// dnsNodeStatus ranks the node's problems worst first. The agent's
// cluster state counts only for a node with non-idle reconciliation state;
// sweeps also leave idle rows for nodes that take no part in the cluster.
func dnsNodeStatus(n *DNSNodeHealth, identity *models.NodeDNSIdentity, beat *models.NodeHealth, now time.Time, staleAfter time.Duration) (string, string) {
	if n.Node.AgentURL == "" {
		return "error", "agent_url_missing"
	}
	if beat.IsStale(now, staleAfter) {
		return "error", "agent heartbeat is stale"
	}
	if a := n.Apply; a != nil {
		switch {
		case a.Incompatible:
			return "error", orReason(a.Reason, "agent version does not implement the DNS cluster")
		case a.State == "failed" || a.State == "rejected" || a.State == "blocked":
			return "error", orReason(a.Reason, "DNS cluster apply "+a.State)
		}
	}
	var state, reason string
	if n.Apply != nil && n.Apply.State != repo.DNSClusterStateIdle {
		state, reason = models.DNSIdentityStateUnavailable, "no DNS cluster identity reported"
		if identity != nil {
			// Identity writes can fail while heartbeats still update liveness.
			if now.Sub(identity.ReportedAt) > staleAfter {
				return "error", "DNS identity report is stale"
			}
			state, reason = identity.State, identity.Reason
			if reason == "" {
				reason = "agent reports " + state
			}
		}
	}
	switch state {
	case models.DNSIdentityStateBlocked, models.DNSIdentityStatePrerequisitesMissing,
		models.DNSIdentityStateInvalid, models.DNSIdentityStateUnavailable:
		return "error", reason
	}
	if lost := zoneProblems(n.Zones, func(s string) bool {
		return s == service.DNSZoneHealthMissing || s == service.DNSZoneHealthExpired
	}, "missing or expired"); lost != "" {
		return "error", lost
	}
	if state == models.DNSIdentityStateDegraded {
		return "degraded", reason
	}
	var problems []string
	if n.Apply != nil && n.Apply.State == "conflicts" {
		problems = append(problems, orReason(n.Apply.Reason, "DNS cluster apply has conflicts"))
	}
	if k := len(n.TransfersInterruptedBy); k > 0 {
		problems = append(problems, fmt.Sprintf("transfers interrupted until %d peers apply the new transfer identity", k))
	}
	for _, d := range n.PendingDeletions {
		if d.LastError != "" {
			problems = append(problems, fmt.Sprintf("removal of zone %s failing: %s", d.Zone, d.LastError))
			break
		}
	}
	if lag := zoneProblems(n.Zones, func(s string) bool { return s != service.DNSZoneHealthEqual }, "not in sync"); lag != "" {
		problems = append(problems, lag)
	}
	switch {
	case len(problems) > 0:
		return "degraded", strings.Join(problems, "; ")
	case state == models.DNSIdentityStateConfiguring:
		return "configuring", reason
	case len(n.Zones) == 0:
		return "empty", ""
	}
	return "healthy", ""
}

// dnsZoneReasonNames bounds how many zones a node status names.
const dnsZoneReasonNames = 3

// zoneProblems names the zones whose state matches bad: "zone x unknown on
// this node", or a count, what several share and the first few with their
// states. Empty when none match.
func zoneProblems(zones []service.DNSClusterZoneHealth, bad func(string) bool, several string) string {
	var hit []service.DNSClusterZoneHealth
	for _, z := range zones {
		if bad(z.State) {
			hit = append(hit, z)
		}
	}
	switch len(hit) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("zone %s %s on this node", hit[0].Zone, hit[0].State)
	}
	names := make([]string, 0, dnsZoneReasonNames+1)
	for _, z := range hit[:min(len(hit), dnsZoneReasonNames)] {
		names = append(names, z.Zone+" "+z.State)
	}
	if more := len(hit) - dnsZoneReasonNames; more > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	return fmt.Sprintf("%d zones %s on this node: %s", len(hit), several, strings.Join(names, ", "))
}

func orReason(reason, fallback string) string {
	if reason == "" {
		return fallback
	}
	return reason
}

// DNSPromoteZone promotes one agent-reported secondary zone to primary.
// The panel requires the operator to provide the Knot transfer ACL and
// optional notify remote IDs explicitly because those names are cluster
// policy, not data that the current panel schema owns.
func (h *Handler) DNSPromoteZone(w http.ResponseWriter, r *http.Request) {
	var req DNSPromoteZoneRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	nodeID, err := uuid.Parse(strings.TrimSpace(req.NodeID))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}
	zone := strings.TrimSpace(req.Zone)
	if !adminDNSZoneNameRe.MatchString(zone) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_zone_name")
		return
	}
	acl := strings.TrimSpace(req.ACL)
	if acl == "" {
		httputil.RespondError(w, http.StatusBadRequest, "dns_acl_required")
		return
	}
	if !adminDNSClusterIDRe.MatchString(acl) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_dns_acl")
		return
	}
	notifyRemotes, err := normalizeDNSClusterIDs(req.NotifyRemotes)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	node, err := h.nodes.FindByID(r.Context(), nodeID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "node_lookup_failed")
		return
	}
	if node == nil {
		httputil.RespondError(w, http.StatusNotFound, "node_not_found")
		return
	}
	if node.Status != models.NodeStatusActive {
		httputil.RespondError(w, http.StatusConflict, "dns_node_not_active")
		return
	}
	if !node.DNSEnabled {
		httputil.RespondError(w, http.StatusConflict, "dns_node_not_enabled")
		return
	}
	if node.AgentURL == "" {
		httputil.RespondError(w, http.StatusConflict, "agent_url_missing")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	resp, err := h.applyPusher.DNSPromoteZone(ctx, nodeID, &agentv1.PromoteZoneRequest{
		Zone:          zone,
		NotifyRemotes: notifyRemotes,
		Acl:           acl,
	})
	cancel()
	if status.Code(err) == codes.FailedPrecondition {
		// The agent refuses promoting a zone the DNS cluster manages.
		httputil.RespondErrorDetail(w, http.StatusConflict, "dns_zone_managed",
			"This zone is managed by the DNS cluster. Account moves require the later move feature.")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "dns_promote_failed: "+err.Error())
		return
	}
	if !resp.Success {
		httputil.RespondError(w, http.StatusConflict, "dns_promote_rejected: "+resp.Message)
		return
	}

	httputil.RespondJSON(w, http.StatusOK, DNSPromoteZoneResponse{
		NodeID:  nodeID.String(),
		Zone:    zone,
		Success: resp.Success,
		Message: resp.Message,
		Serial:  resp.Serial,
	})
}

// DNSSECStatus returns Knot's DNSSEC signing state and DS/key material
// for one agent-hosted zone.
func (h *Handler) DNSSECStatus(w http.ResponseWriter, r *http.Request) {
	nodeID, zone, ok := h.resolveDNSActionTarget(w, r, r.URL.Query().Get("node_id"), r.URL.Query().Get("zone"))
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	resp, err := h.applyPusher.DNSSECStatus(ctx, nodeID, &agentv1.DNSSECStatusRequest{Zone: zone})
	cancel()
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "dnssec_status_failed: "+err.Error())
		return
	}
	if !resp.Success {
		httputil.RespondError(w, http.StatusConflict, "dnssec_status_rejected: "+resp.Message)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, dnssecStatusResult(nodeID, zone, resp.Status))
}

// SetDNSSEC enables or disables automatic DNSSEC signing for one zone.
func (h *Handler) SetDNSSEC(w http.ResponseWriter, r *http.Request) {
	var req setDNSSECRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	policy := strings.TrimSpace(req.Policy)
	if policy != "" && !adminDNSClusterIDRe.MatchString(policy) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_dnssec_policy")
		return
	}
	nodeID, zone, ok := h.resolveDNSActionTarget(w, r, req.NodeID, req.Zone)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	resp, err := h.applyPusher.SetDNSSEC(ctx, nodeID, &agentv1.SetDNSSECRequest{
		Zone:    zone,
		Enabled: req.Enabled,
		Policy:  policy,
	})
	cancel()
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "dnssec_update_failed: "+err.Error())
		return
	}
	if !resp.Success {
		httputil.RespondError(w, http.StatusConflict, "dnssec_update_rejected: "+resp.Message)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, dnssecStatusResult(nodeID, zone, resp.Status))
}

// RotateDNSSECKey starts a Knot-managed KSK or ZSK rollover.
func (h *Handler) RotateDNSSECKey(w http.ResponseWriter, r *http.Request) {
	var req rotateDNSSECKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	keyType := strings.ToLower(strings.TrimSpace(req.KeyType))
	if keyType != "ksk" && keyType != "zsk" {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_dnssec_key_type")
		return
	}
	nodeID, zone, ok := h.resolveDNSActionTarget(w, r, req.NodeID, req.Zone)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	resp, err := h.applyPusher.RotateDNSSECKey(ctx, nodeID, &agentv1.RotateDNSSECKeyRequest{
		Zone:    zone,
		KeyType: keyType,
	})
	cancel()
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "dnssec_rollover_failed: "+err.Error())
		return
	}
	if !resp.Success {
		httputil.RespondError(w, http.StatusConflict, "dnssec_rollover_rejected: "+resp.Message)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"node_id": nodeID.String(),
		"zone":    zone,
		"success": resp.Success,
		"message": resp.Message,
	})
}

// ConfirmDNSSECKSKSubmitted tells Knot that the parent DS has been
// published for a pending KSK rollover.
func (h *Handler) ConfirmDNSSECKSKSubmitted(w http.ResponseWriter, r *http.Request) {
	var req confirmDNSSECKSKSubmittedRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	nodeID, zone, ok := h.resolveDNSActionTarget(w, r, req.NodeID, req.Zone)
	if !ok {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	resp, err := h.applyPusher.ConfirmDNSSECKSKSubmitted(ctx, nodeID, &agentv1.ConfirmDNSSECKSKSubmittedRequest{
		Zone:               zone,
		ParentDsTtlSeconds: req.ParentDSTTLSeconds,
	})
	cancel()
	if err != nil {
		httputil.RespondError(w, http.StatusBadGateway, "dnssec_ksk_submit_failed: "+err.Error())
		return
	}
	if !resp.Success {
		httputil.RespondError(w, http.StatusConflict, "dnssec_ksk_submit_rejected: "+resp.Message)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"node_id": nodeID.String(),
		"zone":    zone,
		"success": resp.Success,
		"message": resp.Message,
	})
}

func (h *Handler) resolveDNSActionTarget(w http.ResponseWriter, r *http.Request, nodeIDRaw, zoneRaw string) (uuid.UUID, string, bool) {
	nodeID, err := uuid.Parse(strings.TrimSpace(nodeIDRaw))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return uuid.Nil, "", false
	}
	zone := strings.TrimSpace(zoneRaw)
	if !adminDNSZoneNameRe.MatchString(zone) {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_zone_name")
		return uuid.Nil, "", false
	}

	node, err := h.nodes.FindByID(r.Context(), nodeID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "node_lookup_failed")
		return uuid.Nil, "", false
	}
	if node == nil {
		httputil.RespondError(w, http.StatusNotFound, "node_not_found")
		return uuid.Nil, "", false
	}
	if node.Status != models.NodeStatusActive {
		httputil.RespondError(w, http.StatusConflict, "dns_node_not_active")
		return uuid.Nil, "", false
	}
	if !node.DNSEnabled {
		httputil.RespondError(w, http.StatusConflict, "dns_node_not_enabled")
		return uuid.Nil, "", false
	}
	if node.AgentURL == "" {
		httputil.RespondError(w, http.StatusConflict, "agent_url_missing")
		return uuid.Nil, "", false
	}
	if h.applyPusher == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "agent_pusher_unavailable")
		return uuid.Nil, "", false
	}
	return nodeID, zone, true
}

func dnssecStatusResult(nodeID uuid.UUID, zone string, status *agentv1.DNSSECZoneStatus) DNSSECStatusResult {
	if status == nil {
		return DNSSECStatusResult{
			NodeID:     nodeID.String(),
			Zone:       zone,
			DSRecords:  []string{},
			KeySummary: []string{},
		}
	}
	outZone := status.Zone
	if outZone == "" {
		outZone = zone
	}
	return DNSSECStatusResult{
		NodeID:     nodeID.String(),
		Zone:       outZone,
		Enabled:    status.Enabled,
		Policy:     status.Policy,
		DSRecords:  append([]string(nil), status.DsRecords...),
		KeySummary: append([]string(nil), status.KeySummary...),
	}
}

func normalizeDNSClusterIDs(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		value := strings.TrimSpace(item)
		if value == "" {
			return nil, errors.New("invalid_dns_notify_remote")
		}
		if !adminDNSClusterIDRe.MatchString(value) {
			return nil, errors.New("invalid_dns_notify_remote")
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out, nil
}

// GetDomainDNSZone returns the DNS zone for a domain (admin view).
func (h *Handler) GetDomainDNSZone(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}

	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	zone, err := h.dnsZones.FindByDomainID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "zone_lookup_failed")
		return
	}

	h.respondDomainDNSZone(w, r, http.StatusOK, domain, zone)
}

// respondDomainDNSZone answers with a domain's zone, null when it has none,
// and how many records it has. The account's kind and the domain's type tell
// whether an owner may turn DNS on for it.
func (h *Handler) respondDomainDNSZone(w http.ResponseWriter, r *http.Request, status int, domain *models.Domain, zone *models.DnsZone) {
	account, err := h.accounts.FindByID(r.Context(), domain.AccountID)
	if err != nil || account == nil {
		slog.ErrorContext(r.Context(), "look up the account of a domain", "domain_id", domain.ID, "account_id", domain.AccountID, "error", err)
		httputil.RespondError(w, http.StatusInternalServerError, "account_lookup_failed")
		return
	}
	body := map[string]interface{}{
		"id":           domain.ID.String(),
		"domain_name":  domain.Name,
		"domain_type":  domain.Type,
		"account_kind": account.Kind,
		"zone":         nil,
		"record_count": 0,
	}
	if zone != nil {
		ns := []string{}
		if len(zone.Nameservers) > 0 {
			ns = zone.Nameservers
		}
		body["zone"] = map[string]interface{}{
			"id":          zone.ID,
			"status":      zone.Status,
			"nameservers": ns,
			"admin_email": zone.AdminEmail,
			"serial":      zone.Serial,
			"refresh":     zone.Refresh,
			"retry":       zone.Retry,
			"expire":      zone.Expire,
			"minimum_ttl": zone.MinimumTTL,
			"created_at":  zone.CreatedAt,
			"updated_at":  zone.UpdatedAt,
		}
		body["record_count"], _ = h.dnsRecords.CountByZone(r.Context(), zone.ID)
	}
	httputil.RespondJSON(w, status, body)
}

// ListDomainDNSRecords returns all DNS records for a domain (admin view).
func (h *Handler) ListDomainDNSRecords(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}

	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	zone, err := h.dnsZones.FindByDomainID(r.Context(), domainID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "zone_lookup_failed")
		return
	}

	if zone == nil {
		httputil.RespondJSON(w, http.StatusOK, []models.DnsRecord{})
		return
	}

	records, err := h.dnsRecords.ListByZone(r.Context(), zone.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "records_list_failed")
		return
	}
	if records == nil {
		records = []models.DnsRecord{}
	}

	httputil.RespondJSON(w, http.StatusOK, records)
}
