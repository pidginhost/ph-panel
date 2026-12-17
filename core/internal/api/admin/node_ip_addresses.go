package admin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/domainname"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// nodeIPAddressView is a pool address with what the panel can check about
// it. OnHost is nil when the node's agent did not answer.
type nodeIPAddressView struct {
	models.NodeIPAddress
	OnHost     *bool          `json:"on_host"`
	ReverseDNS PreflightCheck `json:"reverse_dns"`
	DNSBL      PreflightCheck `json:"dnsbl"`
}

type nodeIPAddressRequest struct {
	Address  string `json:"address"`
	Hostname string `json:"hostname"`
}

// hostAddressesOf asks the node's agent which addresses its interfaces
// carry.
func (h *Handler) hostAddressesOf(ctx context.Context, nodeID uuid.UUID) ([]string, error) {
	if h.hostAddrs != nil {
		return h.hostAddrs(ctx, nodeID)
	}
	if h.applyPusher == nil {
		return nil, errors.New("agent client not configured")
	}
	return h.applyPusher.NodeHostAddresses(ctx, nodeID)
}

func (h *Handler) ipPoolNode(w http.ResponseWriter, r *http.Request) (*models.Node, bool) {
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

// canonicalPoolAddress returns the canonical form of an address an
// operator enters for a pool, with the node address rules.
func canonicalPoolAddress(raw string) (string, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	validate := models.ValidateNodeIPv4
	if addr.Is6() && !addr.Is4In6() {
		validate = models.ValidateNodeIPv6
	}
	out, err := validate(raw)
	return out, err == nil && out != ""
}

// canonicalPTRName returns the reverse DNS name in its canonical form; ""
// stays empty.
func canonicalPTRName(raw string) (string, bool) {
	if strings.TrimSpace(raw) == "" {
		return "", true
	}
	name, err := domainname.Normalize(raw)
	return name, err == nil
}

// ListNodeIPAddresses handles GET /api/admin/nodes/{id}/ip-addresses: the
// node's dedicated address pool, each address with whether the node
// carries it, its reverse DNS and its blocklist status.
func (h *Handler) ListNodeIPAddresses(w http.ResponseWriter, r *http.Request) {
	node, ok := h.ipPoolNode(w, r)
	if !ok {
		return
	}
	list, err := repo.NewNodeIPRepo(h.db).List(r.Context(), node.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ip_address_list_failed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var onHost map[string]bool
	if hostAddrs, err := h.hostAddressesOf(ctx, node.ID); err != nil {
		slog.Warn("admin: node address lookup failed", "node_id", node.ID, "error", err)
	} else {
		onHost = map[string]bool{}
		for _, a := range hostAddrs {
			onHost[a] = true
		}
	}
	out := make([]nodeIPAddressView, len(list))
	var wg sync.WaitGroup
	for i := range list {
		v := &out[i]
		v.NodeIPAddress = list[i]
		if onHost != nil {
			present := onHost[v.Address]
			v.OnHost = &present
		}
		wg.Go(func() {
			if v.Hostname == "" {
				v.ReverseDNS = PreflightCheck{Name: "Reverse DNS", Status: "pending", Detail: "no reverse DNS name set"}
			} else {
				v.ReverseDNS = checkReverseDNS(ctx, v.Address, v.Hostname)
			}
			v.DNSBL = checkMailDNSBL(ctx, v.Address)
		})
	}
	wg.Wait()
	httputil.RespondJSON(w, http.StatusOK, out)
}

// CreateNodeIPAddress handles POST /api/admin/nodes/{id}/ip-addresses. The
// node's agent must already report the address on its interfaces.
func (h *Handler) CreateNodeIPAddress(w http.ResponseWriter, r *http.Request) {
	node, ok := h.ipPoolNode(w, r)
	if !ok {
		return
	}
	var req nodeIPAddressRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	address, ok := canonicalPoolAddress(req.Address)
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_ip")
		return
	}
	hostname, ok := canonicalPTRName(req.Hostname)
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_hostname")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	hostAddrs, err := h.hostAddressesOf(ctx, node.ID)
	cancel()
	if err != nil {
		httputil.RespondErrorDetail(w, http.StatusBadGateway, "agent_unreachable", err.Error())
		return
	}
	onHost := false
	for _, a := range hostAddrs {
		onHost = onHost || a == address
	}
	if !onHost {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "ip_not_on_node")
		return
	}
	created, err := repo.NewNodeIPRepo(h.db).Add(r.Context(), node.ID, address, hostname)
	if errors.Is(err, repo.ErrIPAddressExists) {
		httputil.RespondError(w, http.StatusConflict, "ip_address_in_use")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ip_address_create_failed")
		return
	}
	h.audit.Log(r, models.AuditCreate, "node_ip_address", created.ID.String(), map[string]string{
		"node_id": node.ID.String(), "address": address,
	})
	httputil.RespondJSON(w, http.StatusCreated, created)
}

// UpdateNodeIPAddress handles PUT /api/admin/nodes/{id}/ip-addresses/{ipID}:
// the reverse DNS name, which mail sent from the address announces.
func (h *Handler) UpdateNodeIPAddress(w http.ResponseWriter, r *http.Request) {
	node, ok := h.ipPoolNode(w, r)
	if !ok {
		return
	}
	ipID, err := uuid.Parse(chi.URLParam(r, "ipID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_ip_address_id")
		return
	}
	var req nodeIPAddressRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	hostname, ok := canonicalPTRName(req.Hostname)
	if !ok {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_hostname")
		return
	}
	updated, err := repo.NewNodeIPRepo(h.db).SetHostname(r.Context(), node.ID, ipID, hostname)
	if errors.Is(err, repo.ErrIPAddressNotFound) {
		httputil.RespondError(w, http.StatusNotFound, "ip_address_not_found")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ip_address_update_failed")
		return
	}
	if updated.AccountID != nil {
		h.republishHolder(r.Context(), *updated.AccountID)
	}
	h.audit.Log(r, models.AuditUpdate, "node_ip_address", ipID.String(), map[string]string{
		"node_id": node.ID.String(), "address": updated.Address, "hostname": hostname,
	})
	httputil.RespondJSON(w, http.StatusOK, updated)
}

// republishHolder sends the holder's addresses to its node again and
// reruns its DNS: the name its mail announces, and whether mail leaves
// from the address at all, follow the reverse DNS name.
func (h *Handler) republishHolder(ctx context.Context, accountID uuid.UUID) {
	if h.events == nil {
		return
	}
	account, err := h.accounts.FindByID(ctx, accountID)
	if err != nil || account == nil || account.NodeID == nil {
		return
	}
	user, err := h.users.FindByID(ctx, account.UserID)
	if err != nil || user == nil {
		return
	}
	h.events.Emit(ctx, service.Event{Type: service.EventAccountUpdated, AccountID: account.ID, Account: account, User: user})
	h.events.Emit(ctx, service.Event{
		Type: service.EventAccountAddressChanged, AccountID: account.ID, Account: account, User: user,
		NodeID: account.NodeID, PreviousNodeID: account.NodeID,
	})
}

// DeleteNodeIPAddress handles DELETE /api/admin/nodes/{id}/ip-addresses/{ipID}.
// An address an account holds stays until the account leaves its
// dedicated-IP plan or the node.
func (h *Handler) DeleteNodeIPAddress(w http.ResponseWriter, r *http.Request) {
	node, ok := h.ipPoolNode(w, r)
	if !ok {
		return
	}
	ipID, err := uuid.Parse(chi.URLParam(r, "ipID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_ip_address_id")
		return
	}
	err = repo.NewNodeIPRepo(h.db).Delete(r.Context(), node.ID, ipID)
	switch {
	case errors.Is(err, repo.ErrIPAddressNotFound):
		httputil.RespondError(w, http.StatusNotFound, "ip_address_not_found")
		return
	case errors.Is(err, repo.ErrIPAddressAssigned):
		httputil.RespondError(w, http.StatusConflict, "ip_address_assigned")
		return
	case err != nil:
		httputil.RespondError(w, http.StatusInternalServerError, "ip_address_delete_failed")
		return
	}
	h.audit.Log(r, models.AuditDelete, "node_ip_address", ipID.String(), map[string]string{"node_id": node.ID.String()})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// SetNodeIPAddressPTR handles POST /api/admin/nodes/{id}/ip-addresses/{ipID}/ptr:
// the node's provider sets the address's reverse DNS to its name.
func (h *Handler) SetNodeIPAddressPTR(w http.ResponseWriter, r *http.Request) {
	if h.provReg == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "providers_not_configured")
		return
	}
	node, ok := h.ipPoolNode(w, r)
	if !ok {
		return
	}
	ipID, err := uuid.Parse(chi.URLParam(r, "ipID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_ip_address_id")
		return
	}
	list, err := repo.NewNodeIPRepo(h.db).List(r.Context(), node.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "ip_address_list_failed")
		return
	}
	var addr *models.NodeIPAddress
	for i := range list {
		if list[i].ID == ipID {
			addr = &list[i]
		}
	}
	if addr == nil {
		httputil.RespondError(w, http.StatusNotFound, "ip_address_not_found")
		return
	}
	if addr.Hostname == "" {
		httputil.RespondError(w, http.StatusBadRequest, "ip_address_has_no_hostname")
		return
	}
	if node.ProviderID == nil {
		httputil.RespondError(w, http.StatusBadRequest, "node has no provider; PTR must be set manually at the IaaS")
		return
	}
	prov, err := h.providers.FindByID(r.Context(), *node.ProviderID)
	if err != nil || prov == nil {
		httputil.RespondError(w, http.StatusNotFound, "provider_not_found")
		return
	}
	adapter, err := h.provReg.Open(prov, h.encKeyring)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "open_adapter")
		return
	}
	if !adapter.Capabilities().SetRDNS {
		httputil.RespondError(w, http.StatusBadRequest, "provider does not support rDNS")
		return
	}
	if err := adapter.SetRDNS(r.Context(), addr.Address, addr.Hostname); err != nil {
		httputil.RespondError(w, http.StatusBadGateway, err.Error())
		return
	}
	h.audit.Log(r, models.AuditUpdate, "node_ip_address_ptr", ipID.String(), map[string]string{
		"ip": addr.Address, "hostname": addr.Hostname,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"ip": addr.Address, "hostname": addr.Hostname})
}
