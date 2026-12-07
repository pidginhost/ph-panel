package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/httputil"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// handshakeTimeout bounds dial + Initiate + sign + Finalize. 30s is
// well over the sub-second happy-path round-trip and catches an
// operator who typed the agent URL wrong without making them wait
// indefinitely for a blackhole TCP connect.
const handshakeTimeout = 30 * time.Second

func withHandshakeTimeout(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), handshakeTimeout)
}

// bootstrapTokenTTL matches the phpanelctl default. 15 minutes gives
// a distracted operator time to paste the token into the agent's
// config and start the service; short enough that a leaked token has
// minimal replay window.
const bootstrapTokenTTL = 15 * time.Minute

type issueBootstrapTokenResponse struct {
	Token          string `json:"token"`
	Fingerprint    string `json:"ca_fingerprint"`
	TTLSeconds     int    `json:"ttl_seconds"`
	NodeID         string `json:"node_id"`
	AgentURL       string `json:"agent_url"`
	InstallSnippet string `json:"install_snippet"`
}

// IssueBootstrapToken mints a fresh bootstrap token for the target
// node and returns it along with the CA fingerprint and a ready-to-
// paste agent-config snippet. Mirrors `phpanelctl issue-token`.
//
// 503 ca_not_configured surfaces when the panel runs in HTTP-only
// mode (PHPANEL_GRPC_LISTEN unset); the operator must configure the
// gRPC listener and restart before bootstrap endpoints function.
func (h *Handler) IssueBootstrapToken(w http.ResponseWriter, r *http.Request) {
	if h.tokenSvc == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "ca_not_configured")
		return
	}
	nodeID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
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

	token, fingerprint, err := h.tokenSvc.Issue(r.Context(), nodeID, bootstrapTokenTTL)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "issue_token_failed")
		return
	}

	h.audit.Log(r, models.AuditCreate, "bootstrap_token", nodeID.String(), map[string]string{
		"node": node.Name,
	})

	snippet := "bootstrap:\n" +
		"  token: \"" + token + "\"\n" +
		"  core_ca_fingerprint: \"" + fingerprint + "\"\n"

	httputil.RespondJSON(w, http.StatusCreated, issueBootstrapTokenResponse{
		Token:          token,
		Fingerprint:    fingerprint,
		TTLSeconds:     int(bootstrapTokenTTL.Seconds()),
		NodeID:         nodeID.String(),
		AgentURL:       node.AgentURL,
		InstallSnippet: snippet,
	})
}

type installCommandResponse struct {
	NodeID         string `json:"node_id"`
	InstallURL     string `json:"install_url"`
	InstallCommand string `json:"install_command"`
	TTLSeconds     int    `json:"ttl_seconds"`
	Hostname       string `json:"hostname"`
}

// IssueInstallCommand mints a fresh bootstrap token for the node
// and returns the curl one-liner an operator pastes on the new
// VM. Reuses TokenService.Issue so the rest of the bootstrap
// flow stays unchanged. The TTL is longer than IssueBootstrapToken
// (1h) because auto-provisioned nodes need time for the operator
// to copy/paste over to the cloud console — the manual flow's 15m
// is fine for interactive use, but here we trade duration for
// fewer "token expired" retries.
//
// The command runs as root on the new server, so its origin comes only
// from PHPANEL_PUBLIC_URL. The request's Host and forwarding headers are
// client input; with no configured origin the endpoint refuses, before
// minting a token, the same way the install script endpoint does.
func (h *Handler) IssueInstallCommand(w http.ResponseWriter, r *http.Request) {
	if h.tokenSvc == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "ca_not_configured")
		return
	}
	publicURL := strings.TrimRight(h.config.PublicURL, "/")
	if publicURL == "" {
		httputil.RespondError(w, http.StatusServiceUnavailable, "public_url_not_configured")
		return
	}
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
	const ttl = 1 * time.Hour
	token, _, err := h.tokenSvc.Issue(r.Context(), nodeID, ttl)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "issue_token_failed")
		return
	}
	h.audit.Log(r, models.AuditCreate, "install_command", nodeID.String(), map[string]string{
		"node": node.Name,
	})
	// The panel dials the node once the operator has run the command.
	if h.installWait != nil {
		h.installWait.Watch(nodeID, token, time.Now().Add(ttl))
	}

	installURL := publicURL + "/api/install/agent.sh?token=" + token
	installCmd := "curl -fsSL '" + installURL + "' | sudo bash"

	httputil.RespondJSON(w, http.StatusOK, installCommandResponse{
		NodeID:         nodeID.String(),
		InstallURL:     installURL,
		InstallCommand: installCmd,
		TTLSeconds:     int(ttl.Seconds()),
		Hostname:       node.Hostname,
	})
}

type runBootstrapRequest struct {
	Token string `json:"token"`
}

// RunBootstrap walks the Initiate → sign → Finalize handshake against
// the agent using an operator-supplied plaintext token. Mirrors
// `phpanelctl bootstrap`. A successful handshake marks the node row
// bootstrapped and returns 204.
//
// The bootstrapper talks the operator-supplied `token` at the
// ControlService mTLS ingress is independent — we dial the agent's
// BootstrapService on its agent_url, which is a plaintext gRPC
// endpoint the agent serves before the handshake completes. Once the
// handshake finishes the agent switches to CA-signed mTLS for all
// future calls.
//
// Errors surface as 409 with the underlying message so the UI can
// show the operator what went wrong (token expired, agent unreachable,
// handshake rejected, already bootstrapped, etc.) without needing to
// pattern-match the string on the frontend.
func (h *Handler) RunBootstrap(w http.ResponseWriter, r *http.Request) {
	if h.bootstrapper == nil {
		httputil.RespondError(w, http.StatusServiceUnavailable, "ca_not_configured")
		return
	}
	nodeID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_node_id")
		return
	}

	var req runBootstrapRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}
	if req.Token == "" {
		httputil.RespondError(w, http.StatusBadRequest, "token_required")
		return
	}

	// Bound the handshake. Dial + Initiate + sign + Finalize takes
	// well under a second on a warm network; 30s catches "agent URL
	// wrong, TCP stalls" without making the operator wait indefinitely.
	ctx, cancel := withHandshakeTimeout(r)
	defer cancel()

	if err := h.bootstrapper.Bootstrap(ctx, nodeID, req.Token); err != nil {
		// Surface the underlying error message so the UI can display
		// a targeted hint. Wrapped errors stay wrapped — errors.Unwrap
		// is the caller's problem, not the JSON's.
		status := http.StatusConflict
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		httputil.RespondError(w, status, err.Error())
		return
	}

	h.audit.Log(r, models.AuditUpdate, "bootstrap", nodeID.String(), nil)
	w.WriteHeader(http.StatusNoContent)
}
