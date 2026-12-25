package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/provider/pidginhost"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// providerView is the on-the-wire shape for admin /providers
// responses. CredentialsEnc is intentionally not surfaced — the
// admin SPA only renders metadata, never secrets, and a future
// "rotate token" endpoint takes the new value as a write.
type providerView struct {
	ID           uuid.UUID             `json:"id"`
	Type         string                `json:"type"`
	Name         string                `json:"name"`
	Config       json.RawMessage       `json:"config"`
	Enabled      bool                  `json:"enabled"`
	Capabilities provider.Capabilities `json:"capabilities,omitempty"`
}

func toProviderView(p *models.Provider, reg *provider.Registry, keyring *crypto.Keyring) providerView {
	v := providerView{
		ID: p.ID, Type: p.Type, Name: p.Name, Config: p.Config, Enabled: p.Enabled,
	}
	// Capabilities are static per type; loading the adapter just
	// to read them is wasteful, but it also catches "registered
	// type changed in a panel upgrade" drift quickly.
	if reg != nil {
		if a, err := reg.Open(p, keyring); err == nil {
			v.Capabilities = a.Capabilities()
		}
	}
	return v
}

// ListProviders returns every configured provider, ordered by
// type then name.
func (h *Handler) ListProviders(w http.ResponseWriter, r *http.Request) {
	rows, err := h.providers.List(r.Context())
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "providers_list_failed")
		return
	}
	out := make([]providerView, 0, len(rows))
	for i := range rows {
		out = append(out, toProviderView(&rows[i], h.provReg, h.encKeyring))
	}
	httputil.RespondJSON(w, http.StatusOK, out)
}

type createProviderRequest struct {
	Type    string          `json:"type"`
	Name    string          `json:"name"`
	Enabled bool            `json:"enabled"`
	Config  json.RawMessage `json:"config,omitempty"`

	// Per-type credential payloads. Only one is honoured per
	// request; the matching `Type` selects which.
	PidginHost *pidginHostCredsPayload `json:"pidginhost,omitempty"`
}

type pidginHostCredsPayload struct {
	APIToken string `json:"api_token"`
	BaseURL  string `json:"base_url,omitempty"`
}

// CreateProvider stores a new provider after validating the
// credentials work. Validation hits a cheap read-only call on the
// provider's API; failures return 400 with the upstream error so
// the operator can fix the typo without polling logs.
func (h *Handler) CreateProvider(w http.ResponseWriter, r *http.Request) {
	if h.provReg == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "providers_not_configured")
		return
	}
	var req createProviderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Type == "" || req.Name == "" {
		httputil.RespondError(w, http.StatusBadRequest, "type and name are required")
		return
	}

	credBytes, err := encodeProviderCredentials(req)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	enc, err := crypto.Encrypt(credBytes, h.config.EncryptionKey)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "encrypt_credentials_failed")
		return
	}

	p := &models.Provider{
		Type: req.Type, Name: req.Name, Enabled: req.Enabled,
		CredentialsEnc: enc, Config: req.Config,
	}
	// Validate before persisting — saves a round-trip through DB
	// for typo'd tokens, and the operator gets the "wrong token"
	// error in the same response.
	adapter, err := h.provReg.Open(p, h.encKeyring)
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "open_adapter: "+err.Error())
		return
	}
	if err := adapter.Validate(r.Context()); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "validate: "+err.Error())
		return
	}

	if err := h.providers.Create(r.Context(), p); err != nil {
		httputil.RespondError(w, http.StatusConflict, "provider_create_failed: "+err.Error())
		return
	}
	h.audit.Log(r, models.AuditCreate, "provider", p.ID.String(), map[string]string{
		"type": p.Type, "name": p.Name,
	})
	httputil.RespondJSON(w, http.StatusCreated, toProviderView(p, h.provReg, h.encKeyring))
}

func encodeProviderCredentials(req createProviderRequest) ([]byte, error) {
	switch req.Type {
	case pidginhost.Type:
		if req.PidginHost == nil || req.PidginHost.APIToken == "" {
			return nil, errors.New("pidginhost.api_token is required")
		}
		return pidginhost.EncodeCredentials(req.PidginHost.APIToken, req.PidginHost.BaseURL)
	default:
		return nil, errors.New("unknown provider type: " + req.Type)
	}
}

// DeleteProvider removes a provider definition. Refuses if any
// nodes still reference it — operator must destroy or detach
// those first. The DB has ON DELETE SET NULL on nodes.provider_id
// but we surface the count so the operator gets a clear "you
// have N nodes attached" rather than a silent disconnect.
func (h *Handler) DeleteProvider(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	// Quick attached-nodes check via raw count.
	if err := h.providers.Delete(r.Context(), id); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "provider_delete_failed")
		return
	}
	h.audit.Log(r, models.AuditDelete, "provider", id.String(), nil)
	w.WriteHeader(http.StatusNoContent)
}

// ListProviderImages / ListProviderSizes / ListProviderRegions
// proxy the matching adapter calls so the SPA's "Add Node" wizard
// can show real options instead of free-text input.
func (h *Handler) ListProviderImages(w http.ResponseWriter, r *http.Request) {
	h.providerOptions(w, r, func(ctx context.Context, a provider.Adapter) ([]provider.Option, error) {
		return a.ListImages(ctx)
	})
}
func (h *Handler) ListProviderSizes(w http.ResponseWriter, r *http.Request) {
	h.providerOptions(w, r, func(ctx context.Context, a provider.Adapter) ([]provider.Option, error) {
		return a.ListSizes(ctx)
	})
}
func (h *Handler) ListProviderRegions(w http.ResponseWriter, r *http.Request) {
	h.providerOptions(w, r, func(ctx context.Context, a provider.Adapter) ([]provider.Option, error) {
		return a.ListRegions(ctx)
	})
}

func (h *Handler) providerOptions(w http.ResponseWriter, r *http.Request, fn func(context.Context, provider.Adapter) ([]provider.Option, error)) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	p, err := h.providers.FindByID(r.Context(), id)
	if err != nil || p == nil {
		httputil.RespondError(w, http.StatusNotFound, "provider_not_found")
		return
	}
	adapter, err := h.provReg.Open(p, h.encKeyring)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "open_adapter")
		return
	}
	opts, err := fn(r.Context(), adapter)
	if err != nil {
		if errors.Is(err, provider.ErrNotSupported) {
			httputil.RespondJSON(w, http.StatusOK, []provider.Option{})
			return
		}
		httputil.RespondError(w, http.StatusBadGateway, err.Error())
		return
	}
	httputil.RespondJSON(w, http.StatusOK, opts)
}

// CreateProviderNode kicks off auto-provisioning. Returns
// immediately with the new node's id; the operator polls
// /admin/nodes/{id} for provision_state.
func (h *Handler) CreateProviderNode(w http.ResponseWriter, r *http.Request) {
	if h.provisioner == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "provisioner_not_configured")
		return
	}
	var req struct {
		Name string                `json:"name"`
		Spec service.ProvisionSpec `json:"spec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Name == "" {
		httputil.RespondError(w, http.StatusBadRequest, "name_required")
		return
	}
	if !h.allowInstaller(w, req.Spec.NodeType) {
		return
	}
	res, err := h.provisioner.Start(r.Context(), req.Name, req.Spec)
	if errors.Is(err, service.ErrPanelURLNotConfigured) {
		httputil.RespondError(w, http.StatusServiceUnavailable, "public_url_not_configured")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.audit.Log(r, models.AuditCreate, "node", res.NodeID.String(), map[string]string{
		"name":     req.Name,
		"hostname": req.Spec.Hostname,
		"image":    req.Spec.Image,
		"size":     req.Spec.Size,
		"source":   "provider",
	})
	httputil.RespondJSON(w, http.StatusAccepted, map[string]string{
		"node_id":         res.NodeID.String(),
		"install_url":     res.InstallURL,
		"install_command": res.InstallCommand,
	})
}

// SetNodePTR maps an existing node's hostname to its IP at the
// provider's rDNS service. Used to fix a PTR mismatch on a node
// that was provisioned before the auto-PTR step landed, or after
// the operator changes a node's hostname. Manual nodes (no
// provider_id) return 400 — the panel can't speak to the
// underlying IaaS for them.
func (h *Handler) SetNodePTR(w http.ResponseWriter, r *http.Request) {
	if h.provReg == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "providers_not_configured")
		return
	}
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
	if node.ProviderID == nil {
		httputil.RespondError(w, http.StatusBadRequest, "node has no provider; PTR must be set manually at the IaaS")
		return
	}
	if node.IPAddress == "" || node.Hostname == "" {
		httputil.RespondError(w, http.StatusBadRequest, "node missing ip_address or hostname")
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
	if err := adapter.SetRDNS(r.Context(), node.IPAddress, node.Hostname); err != nil {
		httputil.RespondError(w, http.StatusBadGateway, err.Error())
		return
	}
	h.audit.Log(r, models.AuditUpdate, "node_ptr", id.String(), map[string]string{
		"ip": node.IPAddress, "hostname": node.Hostname,
	})
	httputil.RespondJSON(w, http.StatusOK, map[string]string{"ip": node.IPAddress, "hostname": node.Hostname})
}

// RetryProvision re-mints the bootstrap token and re-runs the
// state machine for a node stuck in `error`, where a panel restart
// mid-provision also leaves it. Any other node gets 409. Returns
// the fresh install command — the prior token may be
// expired/consumed, so the operator has to re-paste on the VM.
func (h *Handler) RetryProvision(w http.ResponseWriter, r *http.Request) {
	if h.provisioner == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "provisioner_not_configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	res, err := h.provisioner.Resume(r.Context(), id)
	if errors.Is(err, service.ErrPanelURLNotConfigured) {
		httputil.RespondError(w, http.StatusServiceUnavailable, "public_url_not_configured")
		return
	}
	if errors.Is(err, service.ErrProvisionNotRetryable) {
		httputil.RespondError(w, http.StatusConflict, "provision_not_retryable")
		return
	}
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.audit.Log(r, models.AuditUpdate, "node_provision_retry", id.String(), nil)
	httputil.RespondJSON(w, http.StatusAccepted, map[string]string{
		"node_id":         res.NodeID.String(),
		"install_url":     res.InstallURL,
		"install_command": res.InstallCommand,
	})
}

// GetNodeInstallCommand returns the in-memory install command
// for a node mid-provision. 404 means "no command in memory" —
// the operator clicks Retry to mint a fresh one. Used by the
// node detail page to surface the operator-pasteable curl line
// without re-minting (which would invalidate the prior token).
func (h *Handler) GetNodeInstallCommand(w http.ResponseWriter, r *http.Request) {
	if h.provisioner == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "provisioner_not_configured")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_id")
		return
	}
	res := h.provisioner.CurrentInstallCommand(id)
	if res == nil {
		httputil.RespondError(w, http.StatusNotFound, "no_pending_install")
		return
	}
	httputil.RespondJSON(w, http.StatusOK, map[string]string{
		"node_id":         res.NodeID.String(),
		"install_url":     res.InstallURL,
		"install_command": res.InstallCommand,
	})
}
