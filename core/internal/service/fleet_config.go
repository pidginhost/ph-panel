package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// FleetConfigService loads panel-side fleet settings (today only
// `ssl.acme.email` from system_settings) and pushes them to every
// active, non-revoked node via SetFleetConfig.
//
// Two trigger paths:
//
//  1. PushNow — called from the admin settings handler immediately
//     after a save so the operator sees the change reach agents
//     without waiting a tick.
//  2. Run — a goroutine that ticks every Interval (default 5m) so an
//     agent that bounced during a save catches up on its next tick.
//     Run also fires once at startup to seed agents that came up
//     after the panel last saved.
//
// Push failures are logged at warn but never block. A failed push
// will be retried on the next tick; transient agent unavailability
// is the dominant failure mode and tolerating it is the contract.
type FleetConfigService struct {
	settings *repo.SystemSettingsRepo
	nodes    *repo.NodeRepo
	pusher   *ApplyChangePusher
	logger   *slog.Logger

	// Interval bounds how often Run pushes. Zero defaults to 5
	// minutes; smaller values suit tests.
	Interval time.Duration

	// pushTimeout bounds a single SetFleetConfig RPC. Detached from
	// any caller context so a stuck agent does not block the tick
	// from advancing to the next node.
	pushTimeout time.Duration
}

// NewFleetConfigService builds a service. nil logger falls back to
// slog.Default. The pusher must already be wired with the panel's
// agent-dialer TLS config so cross-mTLS calls succeed.
func NewFleetConfigService(settings *repo.SystemSettingsRepo, nodes *repo.NodeRepo, pusher *ApplyChangePusher, logger *slog.Logger) *FleetConfigService {
	if logger == nil {
		logger = slog.Default()
	}
	return &FleetConfigService{
		settings:    settings,
		nodes:       nodes,
		pusher:      pusher,
		logger:      logger,
		Interval:    5 * time.Minute,
		pushTimeout: 15 * time.Second,
	}
}

// LoadCurrent reads the current fleet-config request from
// system_settings. Returns a zero-value request when no keys are
// set; callers that compare against the agent's last-pushed view
// can use that to detect "nothing to push".
//
// Three keys today:
//   - ssl.acme.email — fleet-wide ACME registration email
//   - agent.update.target_version — pinned agent version
//     (empty = no pin, agent stays on whatever's installed)
//   - agent.update.channel — "stable" or "beta", informational
//     on the agent side; the panel uses it to pick which
//     versions.json to query from mirrors.pidginhost.com/phpanel
func (s *FleetConfigService) LoadCurrent(ctx context.Context) (*agentv1.FleetConfigRequest, error) {
	email, err := s.settings.Get(ctx, "ssl.acme.email")
	if err != nil {
		return nil, fmt.Errorf("load ssl.acme.email: %w", err)
	}
	targetVersion, err := s.settings.Get(ctx, "agent.update.target_version")
	if err != nil {
		return nil, fmt.Errorf("load agent.update.target_version: %w", err)
	}
	channel, err := s.settings.Get(ctx, "agent.update.channel")
	if err != nil {
		return nil, fmt.Errorf("load agent.update.channel: %w", err)
	}
	return &agentv1.FleetConfigRequest{
		AcmeEmail:          email,
		AgentTargetVersion: targetVersion,
		AgentUpdateChannel: channel,
	}, nil
}

// PushNow pushes the current settings to every active, non-revoked
// node. Returns the count of successful pushes plus any per-node
// errors; a node failure does not abort the rest of the fan-out.
//
// Synchronous fan-out is intentional: nodes are typically a small
// fleet (< 100) and a parallel push would race the connection-log
// inserts inside ApplyChangePusher's dispatcher. If fleet size grows
// past where this matters, switch to a bounded worker pool here.
func (s *FleetConfigService) PushNow(ctx context.Context) (int, []error) {
	req, err := s.LoadCurrent(ctx)
	if err != nil {
		return 0, []error{err}
	}
	rows, _, err := s.nodes.List(ctx, 10_000, 0)
	if err != nil {
		return 0, []error{fmt.Errorf("list nodes: %w", err)}
	}

	var errs []error
	successes := 0
	for _, n := range rows {
		if n.Status != models.NodeStatusActive {
			continue
		}
		if n.RevokedAt != nil {
			continue
		}
		if n.AgentURL == "" {
			continue
		}
		callCtx, cancel := context.WithTimeout(ctx, s.pushTimeout)
		_, perr := s.pusher.SetFleetConfig(callCtx, n.ID, req)
		cancel()
		if perr != nil {
			s.logger.Warn("fleet config push failed", "node_id", n.ID, "error", perr)
			errs = append(errs, fmt.Errorf("node %s: %w", n.ID, perr))
			continue
		}
		successes++
	}
	return successes, errs
}

// Run ticks every Interval until ctx is cancelled. First tick fires
// immediately to seed agents that came up after the last save; the
// ticker takes over thereafter.
func (s *FleetConfigService) Run(ctx context.Context) {
	if s.Interval <= 0 {
		s.Interval = 5 * time.Minute
	}
	// Initial seed.
	if n, errs := s.PushNow(ctx); len(errs) > 0 {
		s.logger.Info("fleet config initial push completed with errors",
			"successes", n, "errors", len(errs))
	} else if n > 0 {
		s.logger.Info("fleet config initial push completed", "nodes", n)
	}

	ticker := time.NewTicker(s.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, errs := s.PushNow(ctx)
			if len(errs) > 0 {
				s.logger.Info("fleet config tick completed with errors",
					"successes", n, "errors", len(errs))
			}
		}
	}
}
