package orphans

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// BuildPanelResourcesFn returns a PanelLister backed by the panel's
// resource inventory: every live account homed on the node plus each
// resource kind the agent's ListResources reports, keyed the way the agent
// keys it. One query per node keeps the scan cheap at any fleet size.
func BuildPanelResourcesFn(refs *repo.ResourceRefRepo) PanelLister {
	return func(ctx context.Context, nodeID uuid.UUID) ([]Ref, error) {
		rows, err := refs.ListByNode(ctx, nodeID)
		if err != nil {
			return nil, err
		}
		out := make([]Ref, 0, len(rows))
		for _, r := range rows {
			out = append(out, Ref{
				TenantID:     r.AccountID.String(),
				ResourceType: r.ResourceType,
				ResourceID:   r.ResourceID,
			})
		}
		return out, nil
	}
}

// BuildListNodesFn returns a node-list function that selects nodes
// eligible for scanning: status=active and agent_url populated. We
// do NOT pre-filter on health here — the Scanner consults the
// health checker per-node so test visibility stays high.
func BuildListNodesFn(nodes *repo.NodeRepo) func(context.Context) ([]ScannableNode, error) {
	return func(ctx context.Context) ([]ScannableNode, error) {
		// List is capped high because node counts are small (a few
		// hundred at most for even sizable fleets). Per-page
		// iteration here would add complexity without benefit.
		list, _, err := nodes.List(ctx, 10_000, 0)
		if err != nil {
			return nil, fmt.Errorf("list nodes: %w", err)
		}
		out := make([]ScannableNode, 0, len(list))
		for _, n := range list {
			if n.Status != models.NodeStatusActive || n.AgentURL == "" {
				continue
			}
			out = append(out, ScannableNode{ID: n.ID, AgentURL: n.AgentURL})
		}
		return out, nil
	}
}

// BuildIsHealthyFn returns a HealthChecker backed by node_health.
// window is the panel's HeartbeatStaleAfter.
func BuildIsHealthyFn(health *repo.NodeHealthRepo, window time.Duration) HealthChecker {
	return func(ctx context.Context, nodeID uuid.UUID) (bool, error) {
		return health.IsFresh(ctx, nodeID, window)
	}
}

// BuildDialFn returns a NodeDialer that opens a gRPC connection to
// the node's agent. When nodeTLS is non-nil the dial uses mTLS pinned
// to the scanned node — the production path once the agent has
// finished bootstrap and switched to its CA-signed leaf. The pin
// matters here: the scan diffs the answering agent's inventory against
// the node's rows, so another node's agent would report its own
// tenants as orphans here and this node's as missing. Pass nil only for HTTP-only deployments where bootstrap is
// disabled and agents stay plaintext; that path is preserved for
// backward compat with pre-mTLS test fixtures and degrades cleanly via
// DialOptions.Insecure.
//
// The returned AgentLister is owned by the Scanner and closed after
// each scan.
func BuildDialFn(nodeTLS *agentclient.NodeTLS) NodeDialer {
	return func(_ context.Context, node ScannableNode) (AgentLister, error) {
		if node.AgentURL == "" {
			return nil, fmt.Errorf("node %s has no agent_url", node.ID)
		}
		if nodeTLS != nil {
			return agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: nodeTLS.ForNode(node.ID.String())})
		}
		return agentclient.Dial(node.AgentURL, agentclient.DialOptions{Insecure: true})
	}
}

// BuildEmitFn returns an EventEmitter that persists scan events into
// node_events. Scan event ids are deterministic per finding, so repeated
// drift is stored once; drift that returns after its row was resolved
// reopens that row so operators see it again.
func BuildEmitFn(events *repo.NodeEventRepo) EventEmitter {
	return events.RecordScanEvent
}

// BuildResolveStaleFn resolves older drift rows the scan no longer found.
func BuildResolveStaleFn(events *repo.NodeEventRepo) StaleResolver {
	return func(ctx context.Context, nodeID uuid.UUID, current []DriftKey, startedAt time.Time) (int64, error) {
		keys := make([]repo.DriftKey, len(current))
		for i, k := range current {
			keys[i] = repo.DriftKey{
				EventType:    k.EventType,
				TenantID:     k.Ref.TenantID,
				ResourceType: k.Ref.ResourceType,
				ResourceID:   k.Ref.ResourceID,
			}
		}
		return events.ResolveDriftExcept(ctx, nodeID, keys, startedAt)
	}
}
