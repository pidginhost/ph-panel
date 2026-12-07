package cpanel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// MigrationQueue is the claiming half of the job repository.
type MigrationQueue interface {
	// ClaimNext takes one job under a lease, or returns nil when there is no
	// work. A job another runner holds inside its lease is passed over.
	ClaimNext(ctx context.Context, claimant string, lease time.Duration) (*models.CpanelMigration, error)
	// RefreshLease extends this runner's hold while a phase runs. It fails
	// once the runner no longer holds the job or its claimed status changes.
	RefreshLease(ctx context.Context, id uuid.UUID, claimant, claimedStatus string) error
	ReleaseLease(ctx context.Context, id uuid.UUID, claimant string) error
}

// PhaseRunner executes one phase of one job.
type PhaseRunner interface {
	RunPhase(ctx context.Context, job *models.CpanelMigration) error
}

type MigrationRunnerConfig struct {
	// Claimant identifies this runner in the lease. Two panel replicas must
	// not share one.
	Claimant string
	// Interval is how often the runner looks for work.
	Interval time.Duration
	// Lease is how long a claim survives without a refresh, which is what
	// bounds how long a killed panel strands a job.
	Lease time.Duration
	// LeaseRefresh is how often a running phase renews its claim.
	LeaseRefresh time.Duration
	// OnPanic records a phase that panicked. The runner cannot mark the job
	// failed itself without reaching past its own dependencies, so the owner
	// supplies the recording.
	OnPanic func(ctx context.Context, job *models.CpanelMigration, reason string)
	Logger  *slog.Logger
}

// MigrationRunner walks cPanel migration jobs one phase at a time.
//
// One claim and one phase per tick. That is deliberate: a phase is re-entrant
// and a lease is what makes a killed panel recoverable, so the smallest unit
// of work the runner can lose is a single phase it will repeat from the start.
type MigrationRunner struct {
	queue  MigrationQueue
	phases PhaseRunner
	cfg    MigrationRunnerConfig
	logger *slog.Logger
}

const (
	defaultRunnerInterval = 15 * time.Second
	defaultRunnerLease    = 5 * time.Minute
	defaultLeaseRefresh   = time.Minute
)

func NewMigrationRunner(queue MigrationQueue, phases PhaseRunner, cfg MigrationRunnerConfig) *MigrationRunner {
	if cfg.Interval <= 0 {
		cfg.Interval = defaultRunnerInterval
	}
	if cfg.Lease <= 0 {
		cfg.Lease = defaultRunnerLease
	}
	if cfg.LeaseRefresh <= 0 {
		cfg.LeaseRefresh = defaultLeaseRefresh
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &MigrationRunner{queue: queue, phases: phases, cfg: cfg, logger: logger}
}

// Start ticks until ctx is cancelled.
func (r *MigrationRunner) Start(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := r.tick(ctx); err != nil {
				// Logged, never fatal: a transient database error must not end
				// the worker for the life of the process.
				r.logger.WarnContext(ctx, "cpanel migration runner tick failed", "error", err)
			}
		}
	}
}

// tick claims at most one job and runs exactly one of its phases.
func (r *MigrationRunner) tick(ctx context.Context) (retErr error) {
	job, err := r.queue.ClaimNext(ctx, r.cfg.Claimant, r.cfg.Lease)
	if err != nil {
		return fmt.Errorf("cpanel migration runner: claim: %w", err)
	}
	if job == nil {
		return nil
	}

	// A phase can run for hours -- staging pulls a whole account backup --
	// and without a refresh the lease lapses and a second runner reclaims a
	// job that is still being worked.
	phaseCtx, cancel := context.WithCancel(ctx)
	stop := r.keepLeaseAlive(phaseCtx, job.ID, job.Status, cancel)
	defer func() {
		cancel()
		stop()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cleanupCancel()
		retErr = errors.Join(retErr, r.queue.ReleaseLease(cleanupCtx, job.ID, r.cfg.Claimant))
	}()

	return r.runPhase(phaseCtx, job)
}

// runPhase isolates one phase's panic. A phase handles an archive written by a
// stranger and a node that may misbehave, so a panic has to fail that job
// rather than take the runner down and strand every other migration.
func (r *MigrationRunner) runPhase(ctx context.Context, job *models.CpanelMigration) (err error) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		reason := fmt.Sprintf("the %s phase panicked: %v", job.Phase, recovered)
		r.logger.ErrorContext(ctx, "cpanel migration phase panicked",
			"job_id", job.ID, "phase", job.Phase, "panic", recovered)
		if r.cfg.OnPanic != nil {
			r.cfg.OnPanic(ctx, job, reason)
		}
		err = errors.New(reason)
	}()
	return r.phases.RunPhase(ctx, job)
}

// keepLeaseAlive renews the claim until the returned function is called.
func (r *MigrationRunner) keepLeaseAlive(ctx context.Context, id uuid.UUID, claimedStatus string, cancel context.CancelFunc) func() {
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(r.cfg.LeaseRefresh)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				refreshCtx, refreshCancel := context.WithTimeout(ctx, r.cfg.LeaseRefresh)
				err := r.queue.RefreshLease(refreshCtx, id, r.cfg.Claimant, claimedStatus)
				refreshCancel()
				if err != nil {
					// No phase may keep mutating after its lease is uncertain.
					cancel()
					r.logger.WarnContext(ctx, "cpanel migration lease lost",
						"job_id", id, "error", err)
					return
				}
			}
		}
	}()
	return func() { close(done); <-stopped }
}
