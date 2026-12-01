package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// appSetter is the narrow interface needed by AppCatalogPushService to
// call SetApps on a node. ApplyChangePusher satisfies this interface.
// Keeping it package-local lets tests inject a fake without importing
// any gRPC infrastructure.
type appSetter interface {
	SetApps(ctx context.Context, nodeID uuid.UUID, req *agentv1.SetAppsRequest) (*agentv1.SetAppsResult, error)
}

// AppCatalogPushService fans the panel-side enabled app catalog out to
// every active, non-revoked node via the SetApps RPC. It mirrors the
// pattern of RuntimePushService: a single PushAll that loads the
// catalog once and iterates all nodes, and a PushNode for targeted
// pushes triggered by per-node admin actions.
type AppCatalogPushService struct {
	apps   *repo.AppCatalogRepo
	nodes  *repo.NodeRepo
	pusher appSetter
	logger *slog.Logger
}

// NewAppCatalogPushService constructs a push service wired to the given
// repos and pusher. logger may be nil; slog.Default() is used instead.
func NewAppCatalogPushService(apps *repo.AppCatalogRepo, nodes *repo.NodeRepo, pusher appSetter, logger *slog.Logger) *AppCatalogPushService {
	if logger == nil {
		logger = slog.Default()
	}
	return &AppCatalogPushService{
		apps:   apps,
		nodes:  nodes,
		pusher: pusher,
		logger: logger,
	}
}

// PushAll loads the enabled app catalog once, then fans it out to every
// active node (skipping revoked nodes and nodes with no AgentURL).
// Best-effort: a per-node failure is logged and collected but does not
// abort the remaining fan-out.
//
// Returns the number of nodes successfully pushed and any per-node
// errors collected.
func (s *AppCatalogPushService) PushAll(ctx context.Context) (int, []error) {
	all, err := s.apps.ListEnabled(ctx)
	if err != nil {
		return 0, []error{fmt.Errorf("list enabled apps: %w", err)}
	}

	nodes, _, err := s.nodes.List(ctx, 10000, 0)
	if err != nil {
		return 0, []error{fmt.Errorf("list nodes: %w", err)}
	}

	req := &agentv1.SetAppsRequest{Apps: buildAppManifests(all)}

	ok := 0
	var errs []error
	for i := range nodes {
		node := nodes[i]
		if node.RevokedAt != nil || node.AgentURL == "" {
			continue
		}
		result, err := s.pusher.SetApps(ctx, node.ID, req)
		if err != nil {
			s.logger.Warn("app catalog push failed", "node_id", node.ID, "error", err)
			errs = append(errs, fmt.Errorf("node %s: %w", node.Name, err))
			continue
		}
		if result != nil && !result.Success {
			s.logger.Warn("app catalog push rejected", "node_id", node.ID, "message", result.Message)
			errs = append(errs, fmt.Errorf("node %s: agent rejected: %s", node.Name, result.Message))
			continue
		}
		ok++
	}
	return ok, errs
}

// PushNode loads the full enabled catalog and pushes it to one node.
// Used by per-node admin "push apps now" actions.
func (s *AppCatalogPushService) PushNode(ctx context.Context, nodeID uuid.UUID) error {
	all, err := s.apps.ListEnabled(ctx)
	if err != nil {
		return fmt.Errorf("list enabled apps: %w", err)
	}
	node, err := s.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("find node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", nodeID)
	}
	req := &agentv1.SetAppsRequest{Apps: buildAppManifests(all)}
	result, err := s.pusher.SetApps(ctx, node.ID, req)
	if err != nil {
		return err
	}
	if result != nil && !result.Success {
		return fmt.Errorf("agent rejected: %s", result.Message)
	}
	return nil
}

// buildAppManifests converts a slice of AppCatalog rows into the
// proto wire type expected by the agent's SetApps RPC. Each row's
// Manifest struct is re-marshalled to JSON so the agent receives the
// full manifest payload without a second lookup.
func buildAppManifests(rows []models.AppCatalog) []*agentv1.AppManifest {
	out := make([]*agentv1.AppManifest, 0, len(rows))
	for _, r := range rows {
		raw, err := json.Marshal(r.Manifest)
		if err != nil {
			continue
		}
		out = append(out, &agentv1.AppManifest{
			Slug:         r.Slug,
			Version:      r.Version,
			ManifestJson: string(raw),
		})
	}
	return out
}
