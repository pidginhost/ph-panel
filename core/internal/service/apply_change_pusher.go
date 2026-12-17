package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// ApplyChangePusher sends a single granular mutation to an agent via
// gRPC ProvisioningService.ApplyChange. This is the idempotent
// counterpart of the bulk HTTP-based NodePushService: each call
// carries an operation_id so agent-side retries are safe, and
// individual changes can be shipped without re-sending the whole
// desired state.
//
// Handlers use this when they have a single user-initiated change
// to apply (new domain, new mailbox, delete database). Full-state
// reconciliation still goes through NodePushService until that
// is also migrated.
type ApplyChangePusher struct {
	nodes   *repo.NodeRepo
	health  *repo.NodeHealthRepo
	logger  *slog.Logger
	connLog *ConnectionLogger

	// dial is overridable for tests. Production pins every mTLS
	// dial to the node being dialed (see newAgentDialer); tests
	// inject a stub that returns a pre-built Client wrapping a bufconn.
	dial AgentDialer

	// newOperationID is overridable for tests so assertions can use
	// a deterministic id. Production calls uuid.NewString.
	newOperationID func() string
}

// NewApplyChangePusher builds a pusher. The two overrideable fields
// (dial, newOperationID) default to production implementations and
// are wired via exposed With* methods in tests rather than
// constructor arguments, keeping the main call site readable.
//
// nodeTLS, when non-nil, is the panel's agent dial material (its
// CA-signed leaf + the panel CA root); each dial is pinned to the node
// it targets. Pass nil only in HTTP-only deployments where the gRPC
// ingress is disabled and the pusher should never dial; the pusher then
// falls back to plaintext dials for backward compat with pre-mTLS test
// fixtures.
func NewApplyChangePusher(db *sql.DB, logger *slog.Logger, nodeTLS *agentclient.NodeTLS) *ApplyChangePusher {
	if logger == nil {
		logger = slog.Default()
	}
	return &ApplyChangePusher{
		nodes:          repo.NewNodeRepo(db),
		health:         repo.NewNodeHealthRepo(db),
		logger:         logger,
		connLog:        NewConnectionLogger(db),
		dial:           newAgentDialer(nodeTLS),
		newOperationID: uuid.NewString,
	}
}

// WithDialer overrides the agent dialer. Intended for tests; not
// called from production code.
func (p *ApplyChangePusher) WithDialer(fn AgentDialer) {
	if fn != nil {
		p.dial = fn
	}
}

// WithOperationIDGenerator overrides the op-id generator. Intended
// for tests that need deterministic ids.
func (p *ApplyChangePusher) WithOperationIDGenerator(fn func() string) {
	if fn != nil {
		p.newOperationID = fn
	}
}

// RetryPolicy controls how PushWithRetry backs off on transport-level
// errors. Business failures surface in ChangeResult.Success=false and
// are NOT retried — the operation reached the agent and produced a
// definitive answer; retrying would at best produce the same answer
// and at worst duplicate effort against the idempotency cache.
type RetryPolicy struct {
	// Attempts is the maximum number of send attempts, including the
	// first. Must be >= 1.
	Attempts int

	// InitialBackoff is the wait before the second attempt.
	// Subsequent waits double, capped at MaxBackoff.
	InitialBackoff time.Duration

	// MaxBackoff caps the exponential growth.
	MaxBackoff time.Duration

	// PerCallTimeout is the deadline on each individual ApplyChange
	// RPC. The caller's ctx bounds the whole operation; this bounds
	// each attempt independently so a slow agent doesn't eat the
	// whole retry budget in one call.
	PerCallTimeout time.Duration
}

// DefaultRetryPolicy is a conservative policy suitable for
// user-initiated changes where the caller is waiting for a result.
// Three attempts over ~3 seconds total.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		Attempts:       3,
		InitialBackoff: 250 * time.Millisecond,
		MaxBackoff:     2 * time.Second,
		PerCallTimeout: 10 * time.Second,
	}
}

// Push sends a single ApplyChange request to the agent managing
// nodeID. Generates a fresh operation_id for each call — callers
// who want retry semantics should use PushWithRetry instead, which
// reuses the same id across attempts so the agent's idempotency
// cache dedupes them.
func (p *ApplyChangePusher) Push(ctx context.Context, nodeID uuid.UUID, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	if req == nil {
		return nil, errors.New("service: ChangeRequest is required")
	}
	if req.OperationId == "" {
		req.OperationId = p.newOperationID()
	}
	prepared, err := p.prepareChange(ctx, nodeID, req)
	if err != nil {
		return nil, err
	}
	return p.dispatch(ctx, nodeID, prepared)
}

// PushWithRetry sends the change and retries up to policy.Attempts
// times on transport-level failures, reusing the same operation_id
// across attempts so the agent dedupes duplicates. Business
// failures (non-nil error from the agent or Success=false in the
// ChangeResult) are returned on the first attempt — idempotency
// does not rescue a misaligned request.
func (p *ApplyChangePusher) PushWithRetry(ctx context.Context, nodeID uuid.UUID, req *agentv1.ChangeRequest, policy RetryPolicy) (*agentv1.ChangeResult, error) {
	if req == nil {
		return nil, errors.New("service: ChangeRequest is required")
	}
	if policy.Attempts < 1 {
		return nil, fmt.Errorf("service: Attempts must be >= 1, got %d", policy.Attempts)
	}
	if req.OperationId == "" {
		req.OperationId = p.newOperationID()
	}

	prepared, err := p.prepareChange(ctx, nodeID, req)
	if err != nil {
		return nil, err
	}
	backoff := policy.InitialBackoff
	var lastErr error
	for i := 0; i < policy.Attempts; i++ {
		attemptCtx := ctx
		var cancel context.CancelFunc
		if policy.PerCallTimeout > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, policy.PerCallTimeout)
		}

		result, err := p.dispatch(attemptCtx, nodeID, prepared)
		if cancel != nil {
			cancel()
		}
		if err == nil {
			return result, nil
		}
		lastErr = err

		p.logger.Warn("ApplyChange attempt failed; will retry",
			"node_id", nodeID,
			"op_id", req.OperationId,
			"attempt", i+1,
			"error", err,
		)

		// Last attempt — do not sleep.
		if i == policy.Attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
		if policy.MaxBackoff > 0 && backoff > policy.MaxBackoff {
			backoff = policy.MaxBackoff
		}
	}
	return nil, fmt.Errorf("ApplyChange to node %s failed after %d attempts: %w",
		nodeID, policy.Attempts, lastErr)
}

// GetResource fetches the agent's full per-type detail for a single
// resource. Reuses the pusher's dialer so unit tests inject the same
// stub via WithDialer that they use for ApplyChange. The orphan-
// adoption flow uses this to fill panel-side fields the orphan event
// doesn't carry (document_root, engine, password_hash, etc.).
//
// Errors propagate the agent's gRPC status codes — callers switch on
// codes.NotFound / codes.InvalidArgument to distinguish missing from
// malformed.
func (p *ApplyChangePusher) GetResource(ctx context.Context, nodeID uuid.UUID, tenantID, resourceType, resourceID string) (*agentv1.GetResourceResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}

	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()

	return client.GetResource(ctx, tenantID, resourceType, resourceID)
}

// InstallWordPress drives the agent's AppInstallerService for a
// single tenant. Used by the account-side `/install/wordpress`
// endpoint to lay down a fresh WordPress install on a tenant's
// docroot. The caller (handler) is responsible for provisioning
// the database first via PushWithRetry; this RPC just runs the
// extract + wp-cli install on the agent side.
//
// Errors propagate gRPC status codes; the response carries
// success=false + a message when the agent answered cleanly but
// the install itself failed (eg wp-cli not installed, db
// connection refused).
func (p *ApplyChangePusher) InstallWordPress(ctx context.Context, nodeID uuid.UUID, req *agentv1.InstallWordPressRequest) (*agentv1.InstallWordPressResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}

	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()

	return client.InstallWordPress(ctx, req)
}

func (p *ApplyChangePusher) UpdateWordPress(ctx context.Context, nodeID uuid.UUID, req *agentv1.UpdateWordPressRequest) (*agentv1.UpdateWordPressResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}

	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()

	return client.UpdateWordPress(ctx, req)
}

func (p *ApplyChangePusher) WordPressInventory(ctx context.Context, nodeID uuid.UUID, req *agentv1.WordPressInventoryRequest) (*agentv1.WordPressInventoryResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}

	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()

	return client.WordPressInventory(ctx, req)
}

// UninstallWordPress wipes a WordPress install from a tenant
// docroot. Panel-side caller is responsible for cleaning up the
// associated database (ApplyChange{Database DELETE}); the agent
// only owns the file tree. Use after a failed install (operator
// retries with a different config) or to repurpose a docroot.
func (p *ApplyChangePusher) UninstallWordPress(ctx context.Context, nodeID uuid.UUID, req *agentv1.UninstallWordPressRequest) (*agentv1.UninstallWordPressResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.UninstallWordPress(ctx, req)
}

// SetFleetConfig pushes panel-owned, fleet-scoped settings (today
// the ACME registration email) to the agent managing nodeID. The
// agent persists the values in bbolt; consumers (the renewer, future
// fleet knobs) read with fallback to local agent.yaml. Operators
// changing the fleet ACME email after the renewer has already built
// its lego account need to restart the agent; the renewer logs that
// hint when it boots with a fleet email present.
func (p *ApplyChangePusher) SetFleetConfig(ctx context.Context, nodeID uuid.UUID, req *agentv1.FleetConfigRequest) (*agentv1.FleetConfigResult, error) {
	if req == nil {
		return nil, errors.New("service: FleetConfigRequest is required")
	}
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.SetFleetConfig(ctx, req)
}

// SetRuntimes pushes the panel-managed runtime catalog to a node.
// req carries the authoritative full set; the agent reconciles its
// /etc/phpanel/runtimes/operator/ dir to match. Caller is
// responsible for filtering by node label scope before invoking
// this — `req.Runtimes` should already be the slice that applies
// to nodeID.
func (p *ApplyChangePusher) SetRuntimes(ctx context.Context, nodeID uuid.UUID, req *agentv1.SetRuntimesRequest) (*agentv1.SetRuntimesResult, error) {
	if req == nil {
		return nil, errors.New("service: SetRuntimesRequest is required")
	}
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.SetRuntimes(ctx, req)
}

// SetApps pushes the panel-managed app manifest catalog to the agent
// managing nodeID. req carries the authoritative full set; the agent
// reconciles its manifest store to match. Caller is responsible for
// filtering by node scope before invoking this — req.Apps should
// already be the slice that applies to nodeID.
func (p *ApplyChangePusher) SetApps(ctx context.Context, nodeID uuid.UUID, req *agentv1.SetAppsRequest) (*agentv1.SetAppsResult, error) {
	if req == nil {
		return nil, errors.New("service: SetAppsRequest is required")
	}
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.SetApps(ctx, req)
}

// InstallApp drives the agent's AppInstallerService to install an
// application on a tenant's docroot on the agent managing nodeID.
// The caller (handler) is responsible for provisioning the database
// first via PushWithRetry; this RPC handles the app-specific extract
// / configure / install steps on the agent side.
//
// Errors propagate gRPC status codes; the response carries
// success=false + a message when the agent answered cleanly but the
// install itself failed.
func (p *ApplyChangePusher) InstallApp(ctx context.Context, nodeID uuid.UUID, req *agentv1.InstallAppRequest) (*agentv1.InstallAppResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.InstallApp(ctx, req)
}

// InstallAppStatus polls the agent for the terminal state of an async
// install job identified by req.JobId. Returns Found=false when the
// agent has restarted and lost in-memory state (callers should treat
// this as a FAILED terminal state). Mirrors InstallApp's node-resolution
// and gRPC dial pattern exactly.
func (p *ApplyChangePusher) InstallAppStatus(ctx context.Context, nodeID uuid.UUID, req *agentv1.InstallAppStatusRequest) (*agentv1.InstallAppStatusResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.InstallAppStatus(ctx, req)
}

// UninstallApp removes a generic app's file tree from a tenant docroot.
// Panel-side caller is responsible for cleaning up the associated database
// (ApplyChange{Database DELETE}) and cron jobs; the agent only owns the
// file tree. Mirrors UninstallWordPress's node-resolution pattern exactly.
func (p *ApplyChangePusher) UninstallApp(ctx context.Context, nodeID uuid.UUID, req *agentv1.UninstallAppRequest) (*agentv1.UninstallAppResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.UninstallApp(ctx, req)
}

// DNSZoneHealth returns the agent-reported Knot zone health for a
// DNS-enabled node. Used by the admin DNS cluster view; read-only and
// intentionally separate from ApplyChange because it targets the
// agent's DNSService rather than ProvisioningService.
func (p *ApplyChangePusher) DNSZoneHealth(ctx context.Context, nodeID uuid.UUID) (*agentv1.ZoneHealthResponse, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.DNS().ZoneHealth(ctx, &agentv1.ZoneHealthRequest{})
}

// DNSZoneHealthPage returns one page of the node's zone health as req
// asks for it.
func (p *ApplyChangePusher) DNSZoneHealthPage(ctx context.Context, nodeID uuid.UUID, req *agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.DNS().ZoneHealth(ctx, req)
}

const (
	zoneInventoryPageSize = 500
	// zoneInventoryRestarts bounds how often a read starts over after the
	// node's inventory changed under it.
	zoneInventoryRestarts = 3
)

// ReadZoneInventory reads the node's whole zone health inventory page by
// page and returns it with its inventory generation. A read the node
// invalidates (FailedPrecondition, or a page from another generation)
// starts over, at most zoneInventoryRestarts times. Any error returns no
// inventory: a partial read never stands for absent zones.
func (p *ApplyChangePusher) ReadZoneInventory(ctx context.Context, nodeID uuid.UUID) ([]*agentv1.ZoneHealthStatus, uint64, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = client.Close() }()
	for restart := 0; ; restart++ {
		zones, gen, err := readZoneInventoryOnce(ctx, client.DNS())
		if !errors.Is(err, errInventoryChanged) {
			return zones, gen, err
		}
		if restart == zoneInventoryRestarts {
			return nil, 0, fmt.Errorf("read zone inventory of node %s: changed during %d restarts", nodeID, zoneInventoryRestarts)
		}
	}
}

var errInventoryChanged = errors.New("zone inventory changed during the read")

func readZoneInventoryOnce(ctx context.Context, dns agentv1.DNSServiceClient) ([]*agentv1.ZoneHealthStatus, uint64, error) {
	var (
		zones  []*agentv1.ZoneHealthStatus
		gen    uint64
		cursor string
		seen   = map[string]bool{}
	)
	for page := 0; ; page++ {
		resp, err := dns.ZoneHealth(ctx, &agentv1.ZoneHealthRequest{PageSize: zoneInventoryPageSize, Cursor: cursor})
		switch {
		case status.Code(err) == codes.FailedPrecondition:
			return nil, 0, errInventoryChanged
		case err != nil:
			return nil, 0, fmt.Errorf("read zone inventory: %w", err)
		case page > 0 && resp.GetInventoryGeneration() != gen:
			return nil, 0, errInventoryChanged
		}
		gen = resp.GetInventoryGeneration()
		zones = append(zones, resp.GetZones()...)
		cursor = resp.GetNextCursor()
		if cursor == "" {
			return zones, gen, nil
		}
		if seen[cursor] {
			return nil, 0, errors.New("read zone inventory: agent repeated a page cursor")
		}
		seen[cursor] = true
	}
}

// ApplyDNSCluster sends the node its full DNS cluster snapshot.
func (p *ApplyChangePusher) ApplyDNSCluster(ctx context.Context, nodeID uuid.UUID, req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.DNS().ApplyDNSCluster(ctx, req)
}

// DNSClusterResult reads the node's durable result for a generation, or
// a further page of its conflicts when cursor is set.
func (p *ApplyChangePusher) DNSClusterResult(ctx context.Context, nodeID uuid.UUID, generation uint64, cursor string) (*agentv1.ApplyDNSClusterResponse, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.DNS().DNSClusterResult(ctx, &agentv1.DNSClusterResultRequest{Generation: generation, Cursor: cursor})
}

// DNSPromoteZone promotes one Knot secondary zone on a DNS-enabled
// node through the agent DNSService. The admin API validates the
// requested zone, ACL, and notify remotes before calling this method;
// the agent repeats those checks before touching Knot.
func (p *ApplyChangePusher) DNSPromoteZone(ctx context.Context, nodeID uuid.UUID, req *agentv1.PromoteZoneRequest) (*agentv1.PromoteZoneResponse, error) {
	if req == nil {
		return nil, errors.New("service: PromoteZoneRequest is required")
	}
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.DNS().PromoteZone(ctx, req)
}

// DNSSECStatus returns the DNSSEC signing/key state for one Knot zone.
func (p *ApplyChangePusher) DNSSECStatus(ctx context.Context, nodeID uuid.UUID, req *agentv1.DNSSECStatusRequest) (*agentv1.DNSSECStatusResponse, error) {
	if req == nil {
		return nil, errors.New("service: DNSSECStatusRequest is required")
	}
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.DNS().DNSSECStatus(ctx, req)
}

// SetDNSSEC enables or disables automatic DNSSEC signing for one zone.
func (p *ApplyChangePusher) SetDNSSEC(ctx context.Context, nodeID uuid.UUID, req *agentv1.SetDNSSECRequest) (*agentv1.DNSSECStatusResponse, error) {
	if req == nil {
		return nil, errors.New("service: SetDNSSECRequest is required")
	}
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.DNS().SetDNSSEC(ctx, req)
}

// RotateDNSSECKey starts a Knot-managed KSK or ZSK rollover.
func (p *ApplyChangePusher) RotateDNSSECKey(ctx context.Context, nodeID uuid.UUID, req *agentv1.RotateDNSSECKeyRequest) (*agentv1.DNSSECActionResponse, error) {
	if req == nil {
		return nil, errors.New("service: RotateDNSSECKeyRequest is required")
	}
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.DNS().RotateDNSSECKey(ctx, req)
}

// ConfirmDNSSECKSKSubmitted confirms parent DS publication for a KSK rollover.
func (p *ApplyChangePusher) ConfirmDNSSECKSKSubmitted(ctx context.Context, nodeID uuid.UUID, req *agentv1.ConfirmDNSSECKSKSubmittedRequest) (*agentv1.DNSSECActionResponse, error) {
	if req == nil {
		return nil, errors.New("service: ConfirmDNSSECKSKSubmittedRequest is required")
	}
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.DNS().ConfirmDNSSECKSKSubmitted(ctx, req)
}

// CSMListBlocks returns every active CSM block on the node through the
// agent's CSMService.
func (p *ApplyChangePusher) CSMListBlocks(ctx context.Context, nodeID uuid.UUID) (*agentv1.ListCSMBlocksResponse, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.CSM().ListCSMBlocks(ctx, &agentv1.ListCSMBlocksRequest{})
}

// NodeHostAddresses returns the addresses the node's interfaces carry, as
// its agent reports them.
func (p *ApplyChangePusher) NodeHostAddresses(ctx context.Context, nodeID uuid.UUID) ([]string, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	resp, err := agentv1.NewHealthServiceClient(client.Conn()).ServerStatus(ctx, &agentv1.ServerStatusRequest{})
	if err != nil {
		return nil, err
	}
	return resp.GetAddresses(), nil
}

// CSMCheckBlock returns the node's CSM blocks that cover ip, subnet blocks
// included.
func (p *ApplyChangePusher) CSMCheckBlock(ctx context.Context, nodeID uuid.UUID, ip string) (*agentv1.CheckCSMBlockResponse, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.CSM().CheckCSMBlock(ctx, &agentv1.CheckCSMBlockRequest{Ip: ip})
}

// CSMUnbanIP lifts every CSM block on the node that covers ip and returns
// what it removed.
func (p *ApplyChangePusher) CSMUnbanIP(ctx context.Context, nodeID uuid.UUID, ip string) (*agentv1.UnbanCSMIPResponse, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Close() }()
	return client.CSM().UnbanCSMIP(ctx, &agentv1.UnbanCSMIPRequest{Ip: ip})
}

func (p *ApplyChangePusher) dialNode(ctx context.Context, nodeID uuid.UUID) (*agentclient.Client, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	return client, nil
}

// SetBackupConfig pushes the panel-managed backup configuration
// to a node: restic repo URL, S3 endpoint/bucket/region/credentials,
// and the encryption passphrase. The agent persists these in
// encrypted bbolt state and uses them for every subsequent
// BackupTenant / RestoreTenant / ForgetBackup call. Idempotent —
// empty fields preserve stored values, the enabled boolean is
// authoritative.
func (p *ApplyChangePusher) SetBackupConfig(ctx context.Context, nodeID uuid.UUID, req *agentv1.SetBackupConfigRequest) (*agentv1.SetBackupConfigResult, error) {
	if req == nil {
		return nil, errors.New("service: SetBackupConfigRequest is required")
	}
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.SetBackupConfig(ctx, req)
}

// InitBackupRepo asks the agent to run `restic init` against its
// configured repo. Idempotent — pre-existing repos return success
// with already_initialised=true. Used by the admin SPA's "test
// connection" button after a fresh SetBackupConfig.
func (p *ApplyChangePusher) InitBackupRepo(ctx context.Context, nodeID uuid.UUID) (*agentv1.InitRepoResult, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()
	return client.InitBackupRepo(ctx, &agentv1.InitRepoRequest{})
}

// FilesClient dials the agent for nodeID and returns a thin wrapper
// exposing the FileService gRPC methods. Caller MUST defer
// Close() on the returned struct so the underlying connection is
// released. Used by the panel's file-manager proxy to forward
// per-tenant file ops (browse / read / write / mkdir / move / etc.)
// over the same mTLS channel the rest of the agent calls use.
type FilesClient struct {
	*agentclient.Client
}

// FilesClient returns a per-call agent file client for nodeID, or
// an error if the node has no agent_url or the dial fails. The
// caller owns the returned client and must Close() it.
func (p *ApplyChangePusher) FilesClient(ctx context.Context, nodeID uuid.UUID) (*FilesClient, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	return &FilesClient{Client: client}, nil
}

// ProvisioningClient dials the node agent and returns the raw client
// for ProvisioningService streaming RPCs (backup archive download).
// The caller owns the connection and must Close it. Unlike
// PushWithRetry this hands the caller a live client so it can drive a
// server-streaming RPC directly.
func (p *ApplyChangePusher) ProvisioningClient(ctx context.Context, nodeID uuid.UUID) (*agentclient.Client, error) {
	return p.dialNode(ctx, nodeID)
}

// SitesClient dials the node agent and returns its SiteService client with
// the function that closes the connection, which the caller must call. Its
// signature is staticsite.SiteDialer's.
func (p *ApplyChangePusher) SitesClient(ctx context.Context, nodeID uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
	client, err := p.dialNode(ctx, nodeID)
	if err != nil {
		return nil, nil, err
	}
	return client.Sites(), client.Close, nil
}

// GitClient dials the node agent and returns the raw client for the
// GitService RPCs. The caller owns the connection and must Close it.
func (p *ApplyChangePusher) GitClient(ctx context.Context, nodeID uuid.UUID) (*agentclient.Client, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}
	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	return client, nil
}

// All attempts for one operation ID must carry the same payload.
func (p *ApplyChangePusher) prepareChange(ctx context.Context, nodeID uuid.UUID, req *agentv1.ChangeRequest) (*agentv1.ChangeRequest, error) {
	return caaForAgent(req, func() (string, error) {
		health, err := p.health.Get(ctx, nodeID)
		if err != nil || health == nil {
			return "", err
		}
		return health.AgentVersion, nil
	})
}

// dispatch performs the actual dial+call. Isolated so Push and
// PushWithRetry share the connection/RPC logic without duplicating it.
func (p *ApplyChangePusher) dispatch(ctx context.Context, nodeID uuid.UUID, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	node, err := p.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nil, fmt.Errorf("lookup node %s: %w", nodeID, err)
	}
	if node == nil {
		return nil, fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return nil, fmt.Errorf("node %s has no agent_url", nodeID)
	}

	client, err := p.dial(node.ID, node.AgentURL)
	if err != nil {
		return nil, fmt.Errorf("dial agent %s: %w", node.AgentURL, err)
	}
	defer func() { _ = client.Close() }()

	start := time.Now()
	result, err := client.ApplyChange(ctx, req)
	duration := time.Since(start)

	// Always log the attempt for audit, regardless of outcome. The
	// ConnectionLogger swallows its own DB failures, so a logging
	// glitch does not affect the RPC's return.
	if p.connLog != nil {
		method := "gRPC ApplyChange"
		path := "/" + req.Type.String()
		msg := fmt.Sprintf("op=%s tenant=%s", req.OperationId, req.TenantId)
		switch {
		case err != nil:
			p.connLog.LogError(ctx, &node.ID, node.Name, node.AgentURL, method, path, 0, duration, msg, err.Error())
		case result != nil && !result.Success:
			p.connLog.LogWarning(ctx, &node.ID, node.Name, node.AgentURL, method, path, 422, duration, msg+": "+result.Message)
		default:
			p.connLog.LogSuccess(ctx, &node.ID, node.Name, node.AgentURL, method, path, 200, duration, msg)
		}
	}

	if err != nil {
		return nil, err
	}
	return result, nil
}
