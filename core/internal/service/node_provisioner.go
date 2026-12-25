package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/bootstrap"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ErrPanelURLNotConfigured reports that PHPANEL_PUBLIC_URL is unset. The
// install command a provisioner hands out runs as root on the new VM and
// must point at the panel's configured origin, so provisioning refuses to
// start without one.
var ErrPanelURLNotConfigured = errors.New("provisioner: PHPANEL_PUBLIC_URL is not configured")

// ErrProvisionNotRetryable reports a retry of a node that is still being set
// up or is already ready.
var ErrProvisionNotRetryable = errors.New("provisioner: the node is not waiting for a retry")

// NodeProvisioner drives a node's auto-provisioning lifecycle —
// from "the operator clicked Add Node from Provider" through
// "the agent has registered and is ready to accept tenants".
//
// The state machine runs in a goroutine because individual stages
// (VM create, cloud-init wait, agent boot wait) take 30s–10min;
// the HTTP handler that kicks it off returns immediately with a
// node row in `pending` and the operator polls /api/admin/nodes/
// {id}/provision-state for progress.
//
// A stale run becomes retryable after its deadline. Never automatically
// repeat provider.Create when the previous outcome is unknown.
type NodeProvisioner struct {
	nodes      *repo.NodeRepo
	providers  *repo.ProviderRepo
	tokens     *bootstrap.TokenService
	bootstrapr *bootstrap.Bootstrapper
	registry   *provider.Registry
	encKeyring *crypto.Keyring
	panelURL   string
	logger     *slog.Logger

	// shutdownCtx is the process-wide context cancelled at
	// panel shutdown. State-machine goroutines derive their
	// per-stage contexts from this so a graceful shutdown
	// stops them mid-poll instead of running them against a
	// closed DB connection. cancel is held so the panel main
	// can call NodeProvisioner.Shutdown().
	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc

	// pending holds the in-memory plaintext bootstrap token per
	// in-flight node. Persisting plaintext on the node row would
	// expand a panel-DB compromise's blast radius for a marginal
	// "survives panel restart mid-provision" benefit; instead we
	// accept that a panel restart while a node is mid-flight
	// requires the operator to re-run the install command with a
	// fresh token. Resume() surfaces this as a clear "retry"
	// state.
	pendingMu sync.Mutex
	pending   map[uuid.UUID]string

	// Tunables — exposed for tests.
	createPollInterval time.Duration
	createPollTimeout  time.Duration
	bootstrapTimeout   time.Duration
	bootstrapRetry     int
}

// NodeProvisionerConfig bundles the provisioner's collaborators.
// PanelURL is the externally-reachable base the install script is
// stamped with; EncryptionKeyring unlocks providers.credentials_enc.
type NodeProvisionerConfig struct {
	Nodes             *repo.NodeRepo
	Providers         *repo.ProviderRepo
	Tokens            *bootstrap.TokenService
	Bootstrapper      *bootstrap.Bootstrapper
	Registry          *provider.Registry
	EncryptionKeyring *crypto.Keyring
	PanelURL          string
	Logger            *slog.Logger
}

func NewNodeProvisioner(cfg NodeProvisionerConfig) *NodeProvisioner {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &NodeProvisioner{
		nodes:              cfg.Nodes,
		providers:          cfg.Providers,
		tokens:             cfg.Tokens,
		bootstrapr:         cfg.Bootstrapper,
		registry:           cfg.Registry,
		encKeyring:         cfg.EncryptionKeyring,
		panelURL:           strings.TrimRight(cfg.PanelURL, "/"),
		logger:             logger,
		pending:            map[uuid.UUID]string{},
		shutdownCtx:        ctx,
		shutdownCancel:     cancel,
		createPollInterval: 5 * time.Second,
		createPollTimeout:  10 * time.Minute,
		// bootstrapTimeout covers the operator's "I need to copy
		// the install command, switch to the cloud console, run
		// the curl" round-trip plus the agent's apt-install +
		// boot. 30 minutes is generous; the wizard surfaces the
		// command to the operator so the elapsed time is bounded
		// by their attention span.
		bootstrapTimeout: 30 * time.Minute,
		bootstrapRetry:   60,
	}
}

// rememberToken stores the plaintext token for an in-flight node.
// Cleared on bootstrap success or terminal failure.
func (p *NodeProvisioner) rememberToken(nodeID uuid.UUID, token string) {
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	p.pending[nodeID] = token
}

func (p *NodeProvisioner) recallToken(nodeID uuid.UUID) string {
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	return p.pending[nodeID]
}

func (p *NodeProvisioner) forgetToken(nodeID uuid.UUID) {
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	delete(p.pending, nodeID)
}

// ProvisionSpec is the operator-supplied recipe for a new auto-
// provisioned node. Persisted into nodes.provision_spec so a panel
// restart mid-provision can resume without losing the recipe.
type ProvisionSpec struct {
	NodeType   string            `json:"node_type,omitempty"`
	ProviderID uuid.UUID         `json:"provider_id"`
	Hostname   string            `json:"hostname"`
	Image      string            `json:"image"`
	Size       string            `json:"size"`
	Region     string            `json:"region,omitempty"`
	SSHKeyID   string            `json:"ssh_key_id,omitempty"`
	Extras     map[string]string `json:"extras,omitempty"`
	// AgentBinaryURL pins a specific agent build the install
	// script downloads. Empty falls back to PanelURL +
	// /downloads/agent/linux-amd64.
	AgentBinaryURL string `json:"agent_binary_url,omitempty"`
}

// StartResult is what Start returns to the HTTP handler. The
// install command is the operator-facing curl one-liner the
// wizard surfaces in a "next step" panel.
type StartResult struct {
	NodeID         uuid.UUID
	InstallCommand string
	InstallURL     string
}

// Start creates a new node row in `pending`, persists the recipe,
// and kicks off the state machine in a background goroutine.
// Returns the new node's id + install command immediately so the
// wizard can show the operator what to paste on the new VM.
func (p *NodeProvisioner) Start(ctx context.Context, name string, spec ProvisionSpec) (*StartResult, error) {
	if p.panelURL == "" {
		return nil, ErrPanelURLNotConfigured
	}
	switch spec.NodeType {
	case "", models.NodeTypeHosting, models.NodeTypeDNSOnly, models.NodeTypeStatic:
	default:
		return nil, errors.New("invalid_node_type")
	}
	if spec.ProviderID == uuid.Nil {
		return nil, errors.New("provisioner: provider_id is required")
	}
	if spec.Hostname == "" {
		return nil, errors.New("provisioner: hostname is required")
	}
	prov, err := p.providers.FindByID(ctx, spec.ProviderID)
	if err != nil || prov == nil {
		return nil, fmt.Errorf("provisioner: provider not found")
	}
	if !prov.Enabled {
		return nil, errors.New("provisioner: provider is disabled")
	}

	specJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, fmt.Errorf("provisioner: marshal spec: %w", err)
	}
	providerID := prov.ID
	node := &models.Node{
		Name:           name,
		NodeType:       spec.NodeType,
		Hostname:       spec.Hostname,
		Mode:           models.NodeModeAllInOne,
		Status:         models.NodeStatusProvisioning,
		MaxAccounts:    100,
		ProviderID:     &providerID,
		ProvisionState: models.ProvisionStatePending,
		ProvisionSpec:  specJSON,
	}
	deadline := time.Now().Add(p.runTimeout())
	if err := p.nodes.Create(ctx, node); err != nil {
		return nil, fmt.Errorf("provisioner: create node row: %w", err)
	}

	return p.launch(ctx, node.ID, deadline)
}

// Resume re-runs the state machine for an existing node. Called
// from the admin API's "retry" button. Re-mints a fresh
// bootstrap token + install command — operator has to re-paste
// because the prior token may be expired/consumed AND the
// install script writes the token into agent.yaml at install
// time, so a stale token would fail the bootstrap dance.
//
// Only a node whose last run has ended is accepted; any other gets
// ErrProvisionNotRetryable. A node with a provider_vm_id resumes after
// stageCreate, which would otherwise create a duplicate VM.
func (p *NodeProvisioner) Resume(ctx context.Context, nodeID uuid.UUID) (*StartResult, error) {
	if p.panelURL == "" {
		return nil, ErrPanelURLNotConfigured
	}
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil || node == nil {
		return nil, fmt.Errorf("node not found")
	}
	// Claim the node before minting: a new token would replace the one a
	// live run is waiting for, and a second run would create a second VM.
	deadline := time.Now().Add(p.runTimeout())
	claimed, err := p.nodes.ClaimProvisionRetry(ctx, nodeID, p.staleAfter())
	if err != nil {
		return nil, fmt.Errorf("claim node: %w", err)
	}
	if !claimed {
		return nil, ErrProvisionNotRetryable
	}
	return p.launch(ctx, nodeID, deadline)
}

// Token issuance and the background run share the clock that began before
// the claim. A slow token store must not extend a run past its takeover time.
func (p *NodeProvisioner) launch(ctx context.Context, nodeID uuid.UUID, deadline time.Time) (*StartResult, error) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	token, _, err := p.tokens.Issue(ctx, nodeID, time.Hour)
	if err != nil {
		p.fail(ctx, nodeID, "issue bootstrap token: "+err.Error())
		return nil, fmt.Errorf("issue token: %w", err)
	}
	p.rememberToken(nodeID, token)

	installURL := p.panelURL + "/api/install/agent.sh?token=" + token
	go p.run(nodeID, deadline)
	return &StartResult{
		NodeID:         nodeID,
		InstallURL:     installURL,
		InstallCommand: "curl -fsSL '" + installURL + "' | sudo bash",
	}, nil
}

// CurrentInstallCommand returns the last install command we
// minted for a node, IF it's still in memory. Used by the node
// detail page to surface the operator-pasteable curl line. nil
// means "no token in memory; click Retry to mint a fresh one".
func (p *NodeProvisioner) CurrentInstallCommand(nodeID uuid.UUID) *StartResult {
	token := p.recallToken(nodeID)
	if token == "" {
		return nil
	}
	installURL := p.panelURL + "/api/install/agent.sh?token=" + token
	return &StartResult{
		NodeID:         nodeID,
		InstallURL:     installURL,
		InstallCommand: "curl -fsSL '" + installURL + "' | sudo bash",
	}
}

// SweepInFlight leaves other replicas' live runs alone. Repeating the
// sweep makes Retry visible even if the panel restarted before expiry.
func (p *NodeProvisioner) SweepInFlight(ctx context.Context) error {
	return p.nodes.FailStaleProvisions(ctx, p.staleAfter())
}

func (p *NodeProvisioner) staleAfter() time.Duration {
	return p.runTimeout() + finalizeTimeout
}

// Saving a created VM and reporting failure share the grace period included
// in staleAfter. A late return must not start a new grace period after a
// different run can claim the node.
func provisionFinalizeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.WithDeadline(context.WithoutCancel(ctx), deadline.Add(finalizeTimeout))
	}
	return finalizeContext(ctx)
}

// Shutdown signals every in-flight run() goroutine to bail out
// at its next ctx.Done() check. Called from cmd/phpanel/main.go
// during graceful shutdown so we don't write to a closed DB
// connection. Idempotent.
func (p *NodeProvisioner) Shutdown() {
	if p.shutdownCancel != nil {
		p.shutdownCancel()
	}
}

// runTimeout is the longest one run can take.
func (p *NodeProvisioner) runTimeout() time.Duration {
	return p.createPollTimeout + p.bootstrapTimeout + 1*time.Minute
}

// run is the state-machine loop. Always runs in a goroutine.
// Per-stage timeouts derive from the process-wide shutdown ctx
// so a panel SIGTERM cancels every in-flight provisioning.
// Every transition is committed via SetProvisionState so a
// panel crash mid-stage leaves a recoverable trail.
func (p *NodeProvisioner) run(nodeID uuid.UUID, deadline time.Time) {
	ctx, cancel := context.WithDeadline(p.shutdownCtx, deadline)
	defer cancel()

	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil || node == nil {
		p.fail(ctx, nodeID, fmt.Sprintf("node lookup failed: %v", err))
		return
	}
	if node.ProviderID == nil {
		p.fail(ctx, nodeID, "node has no provider_id")
		return
	}

	prov, err := p.providers.FindByID(ctx, *node.ProviderID)
	if err != nil || prov == nil {
		p.fail(ctx, nodeID, "provider lookup failed")
		return
	}
	adapter, err := p.registry.Open(prov, p.encKeyring)
	if err != nil {
		p.fail(ctx, nodeID, "open adapter: "+err.Error())
		return
	}

	var spec ProvisionSpec
	if len(node.ProvisionSpec) > 0 {
		_ = json.Unmarshal(node.ProvisionSpec, &spec)
	}

	switch node.ProvisionState {
	case models.ProvisionStatePending:
		if err := p.stageCreate(ctx, node, spec, adapter); err != nil {
			p.fail(ctx, nodeID, err.Error())
			return
		}
		fallthrough
	case models.ProvisionStateCreating:
		if err := p.stagePollUntilRunning(ctx, node, adapter); err != nil {
			p.fail(ctx, nodeID, err.Error())
			return
		}
		fallthrough
	case models.ProvisionStateCloudInit:
		if err := p.stageBootstrap(ctx, node); err != nil {
			p.fail(ctx, nodeID, err.Error())
			return
		}
		fallthrough
	case models.ProvisionStateRegistering:
		if err := p.stageFinalize(ctx, node, adapter); err != nil {
			p.fail(ctx, nodeID, err.Error())
			return
		}
	case models.ProvisionStateReady:
		// Already done.
	default:
		p.fail(ctx, nodeID, "unknown provision_state: "+node.ProvisionState)
	}
}

// stageCreate calls provider.Create and persists the returned VM
// id. The bootstrap token was minted in Start() so the wizard
// could surface the install command synchronously; the install
// script itself is delivered via /api/install/agent.sh — no
// cloud-init shipping necessary, which is good because not every
// provider supports it.
func (p *NodeProvisioner) stageCreate(ctx context.Context, node *models.Node, spec ProvisionSpec, adapter provider.Adapter) error {
	if err := p.nodes.SetProvisionState(ctx, node.ID, models.ProvisionStateCreating, ""); err != nil {
		return fmt.Errorf("record provisioning state: %w", err)
	}

	res, err := adapter.Create(ctx, provider.CreateRequest{
		Hostname: spec.Hostname,
		Image:    spec.Image,
		Size:     spec.Size,
		Region:   spec.Region,
		SSHKeyID: spec.SSHKeyID,
		Extras:   spec.Extras,
	})
	if err != nil {
		return fmt.Errorf("provider.Create: %w", err)
	}
	if err := p.nodes.SetProviderVMID(ctx, node.ID, res.VMID, res.IPv4, DefaultAgentURL(res.IPv4)); err != nil {
		// The VM exists even if shutdown or an address conflict interrupted
		// the write. A retry without its ID would create a second VM.
		saveCtx, cancel := provisionFinalizeContext(ctx)
		defer cancel()
		if saveErr := p.nodes.SetProviderVMID(saveCtx, node.ID, res.VMID, "", ""); saveErr != nil {
			return errors.Join(err, fmt.Errorf("persist vm id: %w", saveErr))
		}
		return fmt.Errorf("persist vm and address: %w", err)
	}
	node.ProviderVMID = &res.VMID
	if res.IPv4 != "" {
		node.IPAddress = res.IPv4
		node.AgentURL = DefaultAgentURL(res.IPv4)
	}
	return nil
}

// stagePollUntilRunning polls the provider until State == Running
// or the timeout elapses. Captures IPs as they become available
// so the bootstrap stage has somewhere to dial.
func (p *NodeProvisioner) stagePollUntilRunning(ctx context.Context, node *models.Node, adapter provider.Adapter) error {
	if node.ProviderVMID == nil {
		return errors.New("no provider_vm_id on node")
	}
	deadline := time.Now().Add(p.createPollTimeout)
	for {
		st, err := adapter.Status(ctx, *node.ProviderVMID)
		if err != nil {
			return fmt.Errorf("provider.Status: %w", err)
		}
		if st.IPv4 != "" && node.IPAddress != st.IPv4 {
			url := DefaultAgentURL(st.IPv4)
			if err := p.nodes.SetProviderVMID(ctx, node.ID, *node.ProviderVMID, st.IPv4, url); err != nil {
				return fmt.Errorf("persist provider address: %w", err)
			}
			node.IPAddress = st.IPv4
			node.AgentURL = url
		}
		switch st.State {
		case provider.StateRunning:
			if err := p.nodes.SetProvisionState(ctx, node.ID, models.ProvisionStateCloudInit, ""); err != nil {
				return fmt.Errorf("record provisioning state: %w", err)
			}
			return nil
		case provider.StateError:
			return fmt.Errorf("provider reports error: %s", st.Message)
		case provider.StateProvisioning, provider.StateUnknown:
			// keep polling
		default:
			return fmt.Errorf("provider reports unexpected state %q", st.State)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for VM to reach Running state")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(p.createPollInterval):
		}
	}
}

// stageBootstrap dials the agent's bootstrap port (which was
// brought up by the cloud-init script) and runs the existing
// Bootstrapper handshake. Retries with backoff because the agent
// systemd unit may take a few seconds to start serving after
// cloud-init finishes.
func (p *NodeProvisioner) stageBootstrap(ctx context.Context, node *models.Node) error {
	if err := p.nodes.SetProvisionState(ctx, node.ID, models.ProvisionStateRegistering, ""); err != nil {
		return fmt.Errorf("record provisioning state: %w", err)
	}

	bootstrapCtx, cancel := context.WithTimeout(ctx, p.bootstrapTimeout)
	defer cancel()

	token := p.recallToken(node.ID)
	if token == "" {
		// Panel restarted mid-flight; the in-memory token is
		// gone. Operator must re-mint via the node detail page,
		// which calls Resume() with a fresh token.
		return errors.New("bootstrap: token not in memory (panel restart?); re-issue install command")
	}

	// Each retry re-fetches the node row so we pick up an IP
	// update from the poll stage running in parallel. Long
	// timeout because the operator has to copy the install
	// command, switch to a console, and run it — well past the
	// 30s the manual flow assumes.
	for i := 0; i < p.bootstrapRetry; i++ {
		select {
		case <-bootstrapCtx.Done():
			return bootstrapCtx.Err()
		default:
		}
		fresh, err := p.nodes.FindByID(bootstrapCtx, node.ID)
		if err != nil {
			return fmt.Errorf("node lookup: %w", err)
		}
		if fresh == nil {
			return errors.New("node deleted during bootstrap")
		}
		if fresh.AgentURL == "" {
			select {
			case <-bootstrapCtx.Done():
				return bootstrapCtx.Err()
			case <-time.After(5 * time.Second):
			}
			continue
		}
		err = p.bootstrapr.Bootstrap(bootstrapCtx, fresh.ID, token)
		if err == nil {
			p.forgetToken(node.ID)
			return nil
		}
		// "agent not reachable" is the expected error path until
		// the operator runs the install command — log at debug
		// to avoid flooding warn during normal operation.
		p.logger.Debug("provisioner: bootstrap attempt pending",
			"node_id", node.ID, "attempt", i+1, "error", err)
		select {
		case <-bootstrapCtx.Done():
			return bootstrapCtx.Err()
		case <-time.After(15 * time.Second):
		}
	}
	return fmt.Errorf("bootstrap retries exhausted; operator may not have run install command")
}

// stageFinalize sets PTR + flips the node to ready. PTR is
// best-effort — receivers reject mail without matching PTR but
// non-mail nodes still work; failures here log a warning rather
// than re-error the provision.
func (p *NodeProvisioner) stageFinalize(ctx context.Context, node *models.Node, adapter provider.Adapter) error {
	if adapter.Capabilities().SetRDNS && node.IPAddress != "" && node.Hostname != "" {
		if err := adapter.SetRDNS(ctx, node.IPAddress, node.Hostname); err != nil {
			p.logger.Warn("provisioner: SetRDNS failed",
				"node_id", node.ID, "ip", node.IPAddress, "hostname", node.Hostname, "error", err)
		}
	}
	// Bootstrap can take minutes. Preserve edits made since run loaded node
	// and commit both lifecycle states together.
	err := p.nodes.WithLocked(ctx, node.ID, func(db repo.DBTX, current *models.Node) error {
		locked := repo.NewNodeRepo(db)
		if err := locked.SetProvisionState(ctx, node.ID, models.ProvisionStateReady, ""); err != nil {
			return err
		}
		current.Status = models.NodeStatusActive
		return locked.Update(ctx, current)
	})
	if err != nil {
		return fmt.Errorf("mark ready: %w", err)
	}
	return nil
}

// fail records the failure on the node row and logs. Doesn't
// destroy the VM — operators may want to SSH in and inspect.
// Cleanup is a separate explicit operation (admin "Destroy" button
// -> DestroyNodeVM below) so a transient API blip doesn't lose the VM.
func (p *NodeProvisioner) fail(ctx context.Context, nodeID uuid.UUID, msg string) {
	ctx, cancel := provisionFinalizeContext(ctx)
	defer cancel()
	if ctx.Err() != nil {
		p.logger.Warn("provisioner: run expired before recording failure", "node_id", nodeID, "error", msg)
		return
	}
	p.forgetToken(nodeID)
	p.logger.Error("provisioner: failed", "node_id", nodeID, "error", msg)
	if err := p.nodes.SetProvisionState(ctx, nodeID, models.ProvisionStateError, msg); err != nil {
		p.logger.Error("provisioner: record failure", "node_id", nodeID, "error", err)
	}
}

// DestroyNodeVM removes the provider VM while the caller holds the node's
// deletion lock. Panel rows are deleted only after this succeeds.
func (p *NodeProvisioner) DestroyNodeVM(ctx context.Context, node *models.Node) error {
	if node.ProviderID == nil || node.ProviderVMID == nil {
		return nil
	}
	prov, err := p.providers.FindByID(ctx, *node.ProviderID)
	if err != nil {
		return fmt.Errorf("destroy node: load provider: %w", err)
	}
	if prov == nil {
		return fmt.Errorf("destroy node: provider %s not found", *node.ProviderID)
	}
	adapter, err := p.registry.Open(prov, p.encKeyring)
	if err != nil {
		return fmt.Errorf("destroy node: open provider: %w", err)
	}
	if err := adapter.Destroy(ctx, *node.ProviderVMID); err != nil {
		return fmt.Errorf("destroy node VM: %w", err)
	}
	return nil
}

const defaultAgentGRPCPort = 9090

// DefaultAgentURL builds the gRPC URL the panel uses to reach the
// agent. We use the agent's IP rather than its hostname — the
// hostname's A record may not propagate before bootstrap, and the
// bootstrap dial uses InsecureSkipVerify anyway so SAN mismatch is
// not a concern. After bootstrap the cert pins the hostname into
// the SAN list so subsequent mTLS connections verify cleanly.
func DefaultAgentURL(address string) string {
	host := strings.TrimSpace(address)
	if host == "" {
		return ""
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return "https://" + net.JoinHostPort(host, strconv.Itoa(defaultAgentGRPCPort))
}
