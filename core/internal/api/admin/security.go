package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/httputil"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// defaultAttackerWindow is the fleet view's window when the caller names
// none: one day of findings, the span the csm_finding alert rule watches.
const defaultAttackerWindow = 24 * time.Hour

// csmRPCTimeout bounds one call to a node's CSMService. The agent answers
// from CSM's loopback API, so a slow call means CSM is stuck.
const csmRPCTimeout = 10 * time.Second

// ListSecurityFindings handles GET /api/admin/security/findings.
func (h *Handler) ListSecurityFindings(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, code := pageParams(q)
	if code != "" {
		httputil.RespondError(w, http.StatusBadRequest, code)
		return
	}
	filter := repo.CSMFindingFilter{
		Check:    strings.TrimSpace(q.Get("check")),
		Attacker: strings.TrimSpace(q.Get("attacker")),
		Limit:    limit,
		Offset:   offset,
	}
	var ok bool
	if filter.NodeID, ok = optionalUUID(q.Get("node_id")); !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}
	if filter.AccountID, ok = optionalUUID(q.Get("account_id")); !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_account_id")
		return
	}
	if raw := q.Get("min_severity"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			httputil.RespondError(w, http.StatusBadRequest, "invalid_min_severity")
			return
		}
		filter.MinSeverity = n
	}
	if filter.Since, ok = optionalTime(q.Get("since")); !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_since")
		return
	}

	items, total, err := h.csm.ListFindings(r.Context(), filter)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "security_findings_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": total, "limit": limit, "offset": offset,
	})
}

// ListSecurityAttackers handles GET /api/admin/security/attackers: findings
// grouped by attacker across the fleet since a cutoff (default 24h ago).
func (h *Handler) ListSecurityAttackers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, code := pageParams(q)
	if code != "" {
		httputil.RespondError(w, http.StatusBadRequest, code)
		return
	}
	since, ok := optionalTime(q.Get("since"))
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_since")
		return
	}
	if since.IsZero() {
		since = time.Now().Add(-defaultAttackerWindow)
	}
	items, total, err := h.csm.ListAttackers(r.Context(), since, limit, offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "security_attackers_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": total, "limit": limit, "offset": offset,
		"since": since.UTC().Format(time.RFC3339),
	})
}

// ListSecurityVerdicts handles GET /api/admin/security/verdicts.
func (h *Handler) ListSecurityVerdicts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, code := pageParams(q)
	if code != "" {
		httputil.RespondError(w, http.StatusBadRequest, code)
		return
	}
	nodeID, ok := optionalUUID(q.Get("node_id"))
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}
	items, total, err := h.csm.ListVerdicts(r.Context(), nodeID, limit, offset)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "security_verdicts_list_failed")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"items": items, "total": total, "limit": limit, "offset": offset,
	})
}

// csmBlockEntry is a CSM block as the admin API returns it. expires_at is
// null for a permanent block; blocked_at is null when CSM did not record it.
type csmBlockEntry struct {
	Address   string     `json:"address"`
	Subnet    bool       `json:"subnet"`
	Reason    string     `json:"reason"`
	Source    string     `json:"source"`
	BlockedAt *time.Time `json:"blocked_at"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// ListNodeCSMBlocks handles GET /api/admin/nodes/{id}/csm/blocks.
func (h *Handler) ListNodeCSMBlocks(w http.ResponseWriter, r *http.Request) {
	node, ok := h.csmNode(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), csmRPCTimeout)
	defer cancel()
	resp, err := h.applyPusher.CSMListBlocks(ctx, node.ID)
	if err != nil {
		respondCSMRPCError(w, err)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"firewall_enabled": resp.GetFirewallEnabled(),
		"blocks":           csmBlockEntries(resp.GetBlocks()),
	})
}

// CheckNodeCSMBlock handles GET /api/admin/nodes/{id}/csm/blocks/check?ip=.
func (h *Handler) CheckNodeCSMBlock(w http.ResponseWriter, r *http.Request) {
	addr, ok := parseCSMAddress(r.URL.Query().Get("ip"))
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_ip")
		return
	}
	node, ok := h.csmNode(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), csmRPCTimeout)
	defer cancel()
	resp, err := h.applyPusher.CSMCheckBlock(ctx, node.ID, addr)
	if err != nil {
		respondCSMRPCError(w, err)
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"ip":       addr,
		"covering": csmBlockEntries(resp.GetCovering()),
	})
}

// UnbanNodeCSMIP handles POST /api/admin/nodes/{id}/csm/unban. The agent
// lifts every block that covers the address, subnet blocks included; the
// audit entry records what came off.
func (h *Handler) UnbanNodeCSMIP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IP string `json:"ip"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	addr, ok := parseCSMAddress(req.IP)
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_ip")
		return
	}
	node, ok := h.csmNode(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), csmRPCTimeout)
	defer cancel()
	resp, err := h.applyPusher.CSMUnbanIP(ctx, node.ID, addr)
	if err != nil {
		respondCSMRPCError(w, err)
		return
	}
	removed := make([]string, 0, len(resp.GetRemoved()))
	for _, b := range resp.GetRemoved() {
		removed = append(removed, b.GetAddress())
	}
	if h.audit != nil {
		h.audit.Log(r, models.AuditDelete, "csm_block", addr, map[string]any{
			"node_id":       node.ID.String(),
			"node_hostname": node.Hostname,
			"ip":            addr,
			"removed":       removed,
		})
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]any{
		"ip":      addr,
		"removed": csmBlockEntries(resp.GetRemoved()),
	})
}

// csmNode resolves the {id} node of a CSM route, answering the error
// itself when there is none.
func (h *Handler) csmNode(w http.ResponseWriter, r *http.Request) (*models.Node, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return nil, false
	}
	node, err := h.nodes.FindByID(r.Context(), id)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "node_lookup_failed")
		return nil, false
	}
	if node == nil {
		httputil.RespondError(w, http.StatusNotFound, "node_not_found")
		return nil, false
	}
	return node, true
}

// respondCSMRPCError maps the agent's CSMService codes: FAILED_PRECONDITION
// when CSM is not enabled on the node, UNAVAILABLE when the agent or CSM's
// local API cannot be reached.
func respondCSMRPCError(w http.ResponseWriter, err error) {
	st := status.Convert(err)
	switch st.Code() {
	case codes.FailedPrecondition:
		httputil.RespondErrorDetail(w, http.StatusConflict, "csm_not_enabled", st.Message())
	case codes.Unavailable:
		httputil.RespondErrorDetail(w, http.StatusServiceUnavailable, "csm_unavailable", st.Message())
	case codes.InvalidArgument:
		httputil.RespondErrorDetail(w, http.StatusBadRequest, "invalid_argument", st.Message())
	default:
		httputil.RespondErrorDetail(w, http.StatusBadGateway, "csm_rpc_failed", st.Message())
	}
}

func csmBlockEntries(blocks []*agentv1.CSMBlock) []csmBlockEntry {
	out := make([]csmBlockEntry, 0, len(blocks))
	for _, b := range blocks {
		e := csmBlockEntry{
			Address: b.GetAddress(),
			Subnet:  b.GetSubnet(),
			Reason:  b.GetReason(),
			Source:  b.GetSource(),
		}
		if b.GetBlockedAt() != nil {
			t := b.GetBlockedAt().AsTime()
			e.BlockedAt = &t
		}
		if b.GetExpiresAt() != nil {
			t := b.GetExpiresAt().AsTime()
			e.ExpiresAt = &t
		}
		out = append(out, e)
	}
	return out
}

// parseCSMAddress accepts one IP address and returns it in canonical form,
// IPv4-mapped IPv6 as IPv4, so the node sees the spelling CSM blocks by.
func parseCSMAddress(raw string) (string, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || addr.Zone() != "" {
		return "", false
	}
	return addr.Unmap().String(), true
}

// pageParams reads limit and offset, bounding limit as the other admin
// lists do.
func pageParams(q url.Values) (limit, offset int, code string) {
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return 0, 0, "invalid_limit"
		}
		limit = n
	}
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return 0, 0, "invalid_offset"
		}
		offset = n
	}
	return clampLimit(limit), offset, ""
}

func optionalUUID(raw string) (uuid.UUID, bool) {
	if raw == "" {
		return uuid.Nil, true
	}
	id, err := uuid.Parse(raw)
	return id, err == nil
}

func optionalTime(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339, raw)
	return t, err == nil
}
