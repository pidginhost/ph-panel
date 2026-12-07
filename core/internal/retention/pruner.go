// Package retention ages out the rows the agent fleet writes
// continuously.
//
// A single node with a single tenant produced roughly 120 node_events
// rows an hour. At a hundred nodes that is a few hundred thousand rows a
// day, none of which is ever deleted. The pruner keeps the table bounded
// without losing the rows an operator actually needs later.
package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Policy is how long each class of row is kept.
//
// The tiers differ because the rows are used differently. Info is
// telemetry an operator skims for a day or two. Warn and error are what
// an incident review reads back weeks later, so they outlive it by a
// wide margin. Metrics are periodic samples with no audit value at all
// once they are stale. A zero window disables pruning for that class.
type Policy struct {
	Info    time.Duration
	Warn    time.Duration
	Error   time.Duration
	Metrics time.Duration
	// MigrationCredentials is how long a finished cPanel import keeps the
	// passwords it generated available for its one reveal. The blob is every
	// password of the imported account, so an operator who never opened the
	// reveal must not leave them recoverable for the life of the row.
	MigrationCredentials time.Duration
	// CSM is how long CSM findings (by last report) and verdict callbacks
	// (by arrival) are kept. It comes from configuration, not
	// DefaultPolicy: security history is what an operator sizes to their
	// own incident-review needs.
	CSM time.Duration
}

// DefaultPolicy is the shipped retention. It keeps the full 90-day
// operational-report window for warn and error, which is what the admin
// reports page can ask for.
func DefaultPolicy() Policy {
	return Policy{
		Info:                 14 * 24 * time.Hour,
		Warn:                 90 * 24 * time.Hour,
		Error:                180 * 24 * time.Hour,
		Metrics:              7 * 24 * time.Hour,
		MigrationCredentials: 7 * 24 * time.Hour,
	}
}

// IsZero reports whether the policy prunes nothing.
func (p Policy) IsZero() bool {
	return p.Info <= 0 && p.Warn <= 0 && p.Error <= 0 && p.Metrics <= 0 && p.MigrationCredentials <= 0 && p.CSM <= 0
}

// ReportGenerator writes the daily operational-report rollups.
type ReportGenerator interface {
	GenerateRecent(ctx context.Context, days int, now time.Time) error
}

// EventPruner deletes node_events past their tier's window.
type EventPruner interface {
	PruneByRetention(ctx context.Context, now time.Time, retention repo.EventRetention) (int64, error)
}

// MetricPruner deletes node_metrics samples older than a cutoff.
type MetricPruner interface {
	PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}

// CredentialPruner clears the passwords a finished cPanel import generated
// and nobody came back for.
type CredentialPruner interface {
	PruneUnrevealedCredentials(ctx context.Context, cutoff time.Time) (int64, error)
}

// CSMPruner deletes CSM findings last reported, and verdicts received,
// before a cutoff.
type CSMPruner interface {
	PruneBefore(ctx context.Context, cutoff time.Time) (findings, verdicts int64, err error)
}

type Deps struct {
	Reports ReportGenerator
	Events  EventPruner
	Metrics MetricPruner
	// Credentials is optional: a panel with no cPanel import history has
	// nothing to sweep, and leaving it nil skips that pass rather than
	// failing the pruner.
	Credentials CredentialPruner
	// CSM is optional for the same reason: nil skips the pass.
	CSM      CSMPruner
	Policy   Policy
	Interval time.Duration
	Logger   *slog.Logger
}

// Pruner runs the retention policy on a fixed cadence.
type Pruner struct {
	reports     ReportGenerator
	events      EventPruner
	metrics     MetricPruner
	credentials CredentialPruner
	csm         CSMPruner
	policy      Policy
	interval    time.Duration
	logger      *slog.Logger
	now         func() time.Time
}

// reportWindow is how far back reports are generated before a prune.
// It matches the largest window the admin reports page can request, so
// every day that is about to lose its events already has a summary.
const reportWindow = 90

func NewPruner(deps Deps) (*Pruner, error) {
	if deps.Reports == nil {
		return nil, errors.New("retention: report generator is required")
	}
	if deps.Events == nil {
		return nil, errors.New("retention: event pruner is required")
	}
	if deps.Metrics == nil {
		return nil, errors.New("retention: metric pruner is required")
	}
	if deps.Interval <= 0 {
		return nil, errors.New("retention: interval must be positive")
	}
	if deps.Policy.IsZero() {
		return nil, errors.New("retention: policy keeps everything; do not start a pruner")
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Pruner{
		reports:     deps.Reports,
		events:      deps.Events,
		metrics:     deps.Metrics,
		credentials: deps.Credentials,
		csm:         deps.CSM,
		policy:      deps.Policy,
		interval:    deps.Interval,
		logger:      logger,
		now:         time.Now,
	}, nil
}

// Run prunes once at startup and then on every tick until ctx is done.
func (p *Pruner) Run(ctx context.Context) {
	if err := p.PruneOnce(ctx); err != nil {
		p.logger.Warn("retention prune failed", "error", err)
	}
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := p.PruneOnce(ctx); err != nil {
				p.logger.Warn("retention prune failed", "error", err)
			}
		}
	}
}

// PruneOnce generates the daily reports, then deletes what the policy
// no longer keeps.
//
// The order matters: the reports are computed from node_events, so a
// delete that runs first would leave the summaries for those days
// permanently short. Generating first costs one pass over a window the
// admin page regenerates anyway.
func (p *Pruner) PruneOnce(ctx context.Context) error {
	now := p.now()
	if err := p.reports.GenerateRecent(ctx, reportWindow, now); err != nil {
		return fmt.Errorf("generate operational reports before prune: %w", err)
	}

	events, err := p.events.PruneByRetention(ctx, now, repo.EventRetention{
		Info:  p.policy.Info,
		Warn:  p.policy.Warn,
		Error: p.policy.Error,
	})
	if err != nil {
		return fmt.Errorf("prune node events: %w", err)
	}

	var metrics int64
	if p.policy.Metrics > 0 {
		metrics, err = p.metrics.PruneOlderThan(ctx, now.Add(-p.policy.Metrics))
		if err != nil {
			return fmt.Errorf("prune node metrics: %w", err)
		}
	}

	var credentials int64
	if p.credentials != nil && p.policy.MigrationCredentials > 0 {
		credentials, err = p.credentials.PruneUnrevealedCredentials(ctx, now.Add(-p.policy.MigrationCredentials))
		if err != nil {
			return fmt.Errorf("prune unrevealed migration credentials: %w", err)
		}
	}

	var csmFindings, csmVerdicts int64
	if p.csm != nil && p.policy.CSM > 0 {
		csmFindings, csmVerdicts, err = p.csm.PruneBefore(ctx, now.Add(-p.policy.CSM))
		if err != nil {
			return fmt.Errorf("prune csm findings and verdicts: %w", err)
		}
	}

	if events > 0 || metrics > 0 || credentials > 0 || csmFindings > 0 || csmVerdicts > 0 {
		p.logger.Info("retention prune",
			"events_deleted", events,
			"metrics_deleted", metrics,
			"migration_credentials_cleared", credentials,
			"csm_findings_deleted", csmFindings,
			"csm_verdicts_deleted", csmVerdicts)
	}
	return nil
}
