package service

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// RuntimePushService is the panel-side fan-out that turns the
// authoritative `runtimes` table into a SetRuntimes RPC against
// every node. Phase A pushes the full catalog to every node;
// Phase B filters per-node by label intersection between
// runtime.scope and node.labels — empty `scope` is fleet-wide
// (every node), non-empty pushes only when at least one tag
// matches.
type RuntimePushService struct {
	runtimes *repo.RuntimeRepo
	nodes    *repo.NodeRepo
	pusher   *ApplyChangePusher
	logger   *slog.Logger
}

func NewRuntimePushService(runtimes *repo.RuntimeRepo, nodes *repo.NodeRepo, pusher *ApplyChangePusher, logger *slog.Logger) *RuntimePushService {
	if logger == nil {
		logger = slog.Default()
	}
	return &RuntimePushService{
		runtimes: runtimes,
		nodes:    nodes,
		pusher:   pusher,
		logger:   logger,
	}
}

// PushAll loads every panel-side runtime def and pushes the
// node-relevant subset to each non-revoked node. Best-effort: a
// failed push to one node is logged + skipped, the rest continue.
// Returns the number of nodes successfully pushed and any errors
// encountered along the way (one per failing node).
func (s *RuntimePushService) PushAll(ctx context.Context) (int, []error) {
	all, err := s.runtimes.List(ctx)
	if err != nil {
		return 0, []error{fmt.Errorf("list runtimes: %w", err)}
	}
	nodes, _, err := s.nodes.List(ctx, 10000, 0)
	if err != nil {
		return 0, []error{fmt.Errorf("list nodes: %w", err)}
	}

	ok := 0
	var errs []error
	for i := range nodes {
		node := nodes[i]
		if node.RevokedAt != nil || node.AgentURL == "" {
			continue
		}
		if err := s.pushOne(ctx, &node, all); err != nil {
			s.logger.Warn("runtime push failed", "node_id", node.ID, "error", err)
			errs = append(errs, fmt.Errorf("node %s: %w", node.Name, err))
			continue
		}
		ok++
	}
	return ok, errs
}

// PushNode pushes the relevant subset of the runtime catalog to
// one node. Used by the per-runtime save handler (push a single
// touched node) and by the per-node admin "push runtimes now"
// button.
func (s *RuntimePushService) PushNode(ctx context.Context, nodeID uuid.UUID) error {
	all, err := s.runtimes.List(ctx)
	if err != nil {
		return fmt.Errorf("list runtimes: %w", err)
	}
	node, err := s.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("find node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", nodeID)
	}
	return s.pushOne(ctx, node, all)
}

func (s *RuntimePushService) pushOne(ctx context.Context, node *models.Node, all []models.Runtime) error {
	matched := filterByScope(all, node.Labels)
	req := &agentv1.SetRuntimesRequest{
		Runtimes: make([]*agentv1.RuntimeDef, 0, len(matched)),
	}
	for i := range matched {
		req.Runtimes = append(req.Runtimes, runtimeToProto(&matched[i]))
	}
	result, err := s.pusher.SetRuntimes(ctx, node.ID, req)
	if err != nil {
		return err
	}
	if result != nil && !result.Success {
		return fmt.Errorf("agent rejected: %s", result.Message)
	}
	return nil
}

// filterByScope returns the subset of runtimes that should land on
// a node carrying labels. Empty runtime.Scope = fleet-wide.
// Non-empty Scope requires at least one element to appear in
// labels. labels=nil + non-empty scope = no match (label-less
// nodes only receive fleet-wide runtimes).
func filterByScope(runtimes []models.Runtime, labels []string) []models.Runtime {
	if len(runtimes) == 0 {
		return runtimes
	}
	out := make([]models.Runtime, 0, len(runtimes))
	for i := range runtimes {
		rt := &runtimes[i]
		if ScopeMatchesLabels(rt.Scope, labels) {
			out = append(out, *rt)
		}
	}
	return out
}

// runtimeSocketPath is the only socket_path the agent accepts in a runtime
// definition. The agent owns socket placement: <SocketDir>/<Username>.sock,
// where SocketDir is the tenant's private socket directory (the shared
// socket_dir on agents that predate per-tenant directories). The panel pushes
// this template for every unix-socket runtime rather than keep a per-runtime
// path the agent would refuse.
const runtimeSocketPath = "{{.SocketDir}}/{{.Username}}.sock"

// runtimeToProto translates the panel-side row into the agent's
// RuntimeDef wire shape. Mirrored field-by-field; nil maps become
// empty maps so the agent's unmarshal sees a stable shape.
func runtimeToProto(rt *models.Runtime) *agentv1.RuntimeDef {
	def := &agentv1.RuntimeDef{
		Name:           rt.Name,
		Version:        rt.Version,
		Binary:         rt.Binary,
		Args:           append([]string(nil), rt.Args...),
		SocketType:     rt.SocketType,
		ConfigTemplate: rt.ConfigTemplate,
		NsjailProfile:  rt.NsjailProfile,
		Scope:          append([]string(nil), rt.Scope...),
	}
	if len(rt.Packages) > 0 {
		def.Packages = make(map[string]*agentv1.RuntimePackages, len(rt.Packages))
		for distro, list := range rt.Packages {
			def.Packages[distro] = &agentv1.RuntimePackages{
				Packages: append([]string(nil), list...),
			}
		}
	}
	if rt.SocketType == "unix" {
		def.SocketPath = runtimeSocketPath
	}
	if len(rt.Env) > 0 {
		def.Env = make(map[string]string, len(rt.Env))
		for k, v := range rt.Env {
			def.Env[k] = v
		}
	}
	def.HealthCheck = &agentv1.RuntimeHealthCheck{
		Type:    rt.HealthCheck.Type,
		Timeout: rt.HealthCheck.Timeout,
		Path:    rt.HealthCheck.Path,
	}
	return def
}
