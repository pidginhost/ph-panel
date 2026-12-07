package cpanel

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// claimQueue is a fake job queue. It hands out each job once, the way
// ClaimNext does under a lease, and records lease refreshes.
type claimQueue struct {
	mu            sync.Mutex
	pending       []*models.CpanelMigration
	claimed       []uuid.UUID
	refresh       int
	claimErr      error
	refreshErr    error
	refreshStatus string
	released      int
}

func (q *claimQueue) ClaimNext(context.Context, string, time.Duration) (*models.CpanelMigration, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.claimErr != nil {
		return nil, q.claimErr
	}
	if len(q.pending) == 0 {
		return nil, nil
	}
	job := q.pending[0]
	q.pending = q.pending[1:]
	q.claimed = append(q.claimed, job.ID)
	return job, nil
}

func (q *claimQueue) RefreshLease(_ context.Context, _ uuid.UUID, _, claimedStatus string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.refresh++
	q.refreshStatus = claimedStatus
	return q.refreshErr
}

func (q *claimQueue) ReleaseLease(context.Context, uuid.UUID, string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.released++
	return nil
}

func (q *claimQueue) claimedCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.claimed)
}

// phaseFunc lets a test stand in for the whole service.
type phaseFunc func(context.Context, *models.CpanelMigration) error

func (f phaseFunc) RunPhase(ctx context.Context, job *models.CpanelMigration) error {
	return f(ctx, job)
}

func runnableJob() *models.CpanelMigration {
	return &models.CpanelMigration{
		ID: uuid.New(), SourceKind: models.CpanelMigrationSourceUpload,
		Status: models.CpanelMigrationStatusRunning,
		Phase:  models.CpanelMigrationPhaseValidating,
	}
}

func TestRunnerClaimsAndRunsAPendingJob(t *testing.T) {
	job := runnableJob()
	queue := &claimQueue{pending: []*models.CpanelMigration{job}}
	var ran []uuid.UUID

	runner := NewMigrationRunner(queue, phaseFunc(func(_ context.Context, j *models.CpanelMigration) error {
		ran = append(ran, j.ID)
		return nil
	}), MigrationRunnerConfig{Claimant: "runner-a"})

	require.NoError(t, runner.tick(t.Context()))
	require.Equal(t, []uuid.UUID{job.ID}, ran)
	require.Equal(t, 1, queue.released)
}

func TestRunnerRenewsTheStatusItClaimed(t *testing.T) {
	for _, status := range []string{models.CpanelMigrationStatusRunning, models.CpanelMigrationStatusFailed,
		models.CpanelMigrationStatusCanceled, models.CpanelMigrationStatusSuccess} {
		t.Run(status, func(t *testing.T) {
			job := runnableJob()
			job.Status = status
			queue := &claimQueue{pending: []*models.CpanelMigration{job}}
			runner := NewMigrationRunner(queue, phaseFunc(func(ctx context.Context, _ *models.CpanelMigration) error {
				require.Eventually(t, func() bool {
					queue.mu.Lock()
					defer queue.mu.Unlock()
					return queue.refresh > 0
				}, time.Second, time.Millisecond)
				return ctx.Err()
			}), MigrationRunnerConfig{Claimant: "runner-a", LeaseRefresh: time.Millisecond})

			require.NoError(t, runner.tick(t.Context()))
			require.Equal(t, status, queue.refreshStatus)
		})
	}
}

func TestRunnerCancelsThePhaseAfterLosingItsLease(t *testing.T) {
	queue := &claimQueue{pending: []*models.CpanelMigration{runnableJob()}, refreshErr: errors.New("lease lost")}
	runner := NewMigrationRunner(queue, phaseFunc(func(ctx context.Context, _ *models.CpanelMigration) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
			return errors.New("phase continued without its lease")
		}
	}), MigrationRunnerConfig{Claimant: "runner-a", LeaseRefresh: time.Millisecond})
	require.ErrorIs(t, runner.tick(t.Context()), context.Canceled)
	require.Equal(t, 1, queue.released)
}

func TestRunnerIsIdleWhenNothingIsPending(t *testing.T) {
	queue := &claimQueue{}
	runner := NewMigrationRunner(queue, phaseFunc(func(context.Context, *models.CpanelMigration) error {
		t.Fatal("no job was claimed, so no phase may run")
		return nil
	}), MigrationRunnerConfig{Claimant: "runner-a"})

	require.NoError(t, runner.tick(t.Context()))
	require.Zero(t, queue.claimedCount())
}

// TestRunnerSurvivesAPanicInAPhase: a phase runs third-party-shaped work --
// an archive from a stranger, a node that may misbehave. A panic must fail
// that job, not take the runner down and strand every other migration.
func TestRunnerSurvivesAPanicInAPhase(t *testing.T) {
	job := runnableJob()
	queue := &claimQueue{pending: []*models.CpanelMigration{job}}
	failed := ""

	runner := NewMigrationRunner(queue, phaseFunc(func(context.Context, *models.CpanelMigration) error {
		panic("a node returned something impossible")
	}), MigrationRunnerConfig{
		Claimant: "runner-a",
		OnPanic: func(_ context.Context, _ *models.CpanelMigration, reason string) {
			failed = reason
		},
	})

	require.NotPanics(t, func() { _ = runner.tick(t.Context()) })
	require.Contains(t, failed, "impossible", "the panic's reason must reach the job's error")
}

// TestRunnerRefreshesTheLeaseWhileAPhaseRuns: a phase can run for hours --
// staging pulls a whole account backup. Without a refresh its lease lapses and
// a second runner reclaims a job that is still being worked.
func TestRunnerRefreshesTheLeaseWhileAPhaseRuns(t *testing.T) {
	job := runnableJob()
	queue := &claimQueue{pending: []*models.CpanelMigration{job}}
	release := make(chan struct{})

	runner := NewMigrationRunner(queue, phaseFunc(func(context.Context, *models.CpanelMigration) error {
		<-release
		return nil
	}), MigrationRunnerConfig{Claimant: "runner-a", LeaseRefresh: 10 * time.Millisecond})

	done := make(chan error, 1)
	go func() { done <- runner.tick(t.Context()) }()

	require.Eventually(t, func() bool {
		queue.mu.Lock()
		defer queue.mu.Unlock()
		return queue.refresh > 0
	}, 2*time.Second, 10*time.Millisecond, "the lease must be refreshed while the phase runs")

	close(release)
	require.NoError(t, <-done)
}

func TestRunnerStopsWhenTheContextIsCancelled(t *testing.T) {
	queue := &claimQueue{}
	runner := NewMigrationRunner(queue, phaseFunc(func(context.Context, *models.CpanelMigration) error {
		return nil
	}), MigrationRunnerConfig{Claimant: "runner-a", Interval: 10 * time.Millisecond})

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { runner.Start(ctx); close(done) }()

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start must return when its context is cancelled")
	}
}

// TestRunnerKeepsTickingAfterAClaimFailure: a transient database error must
// not end the worker for the life of the process.
func TestRunnerKeepsTickingAfterAClaimFailure(t *testing.T) {
	queue := &claimQueue{claimErr: errors.New("database is briefly unavailable")}
	runner := NewMigrationRunner(queue, phaseFunc(func(context.Context, *models.CpanelMigration) error {
		return nil
	}), MigrationRunnerConfig{Claimant: "runner-a"})

	require.Error(t, runner.tick(t.Context()))
	require.Error(t, runner.tick(t.Context()), "the runner stays usable after a failed claim")
}
