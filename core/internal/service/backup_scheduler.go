package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	backupSchedulerNodeScanLimit          = 10_000
	backupSchedulerAccountScanLimit       = 10_000
	backupSchedulerPendingForgetScanLimit = 10_000
)

// BackupScheduler runs the nightly backup pass and the daily
// retention sweep. Both responsibilities sit on the same struct
// because they share the same per-node cadence (run every X
// hours, walk every backup-enabled node sequentially) and the
// same backing repos.
//
// Scheduling model:
//   - Backup tick: walks every node where backup_configs.enabled
//     is true. Per node, iterates the active and suspended accounts and calls
//     BackupService.RunBackupForAccount one at a time. Sequencing
//     per-node bounds the load on the agent's restic invocations
//     and the upstream S3 bandwidth — phase 4 will surface a
//     "currently backing up tenant X of Y" status without needing
//     parallel coordination.
//   - Retention sweep: walks BackupRepo.ListExpiredForNode with the
//     class-by-class cutoffs (daily=now-7d, weekly=now-28d,
//     monthly=now-90d), keeping each tenant's newest snapshots, and
//     calls BackupService.Forget on each row.
//     Idempotent — already-forgotten snapshots are absorbed by
//     the agent. Forget prunes the whole repository under an
//     exclusive lock, so the sweep never runs during a backup
//     pass, and a snapshot whose repository another job is using
//     waits for the next sweep. The sweep also forgets snapshots
//     queued after their catalog row went away, mostly those of
//     deleted accounts.
//
// Failure handling: per-account backup failures are logged at
// warn but do not stop the tick. The catalog row records the
// failure, surfacing in the admin SPA's per-tenant backup list.
// A node that let a whole call time limit pass is left for the next
// pass, so it costs the fleet one limit and not one per account.
// BackupExecutor abstracts the per-account / per-snapshot calls
// the scheduler dispatches. Production wiring satisfies it with
// *BackupService; tests pass a recording fake to assert tick
// behaviour without spinning up restic.
type BackupExecutor interface {
	RunBackupForAccount(ctx context.Context, accountID uuid.UUID, retentionClass string) (*models.Backup, error)
	Forget(ctx context.Context, catalogID uuid.UUID) error
	ForgetPending(ctx context.Context, p *models.PendingBackupForget) error
}

type BackupScheduler struct {
	configs  *repo.BackupConfigRepo
	catalog  *repo.BackupRepo
	nodes    *repo.NodeRepo
	accounts *repo.AccountRepo
	service  BackupExecutor
	logger   *slog.Logger

	// BackupInterval bounds how often the backup tick fires.
	// Production default 24h; smaller values for tests.
	BackupInterval time.Duration

	// RetentionInterval bounds how often the retention sweep
	// fires. Smaller than BackupInterval is fine — the sweep is
	// cheap and idempotent.
	RetentionInterval time.Duration

	// RetentionDailyDays / WeeklyDays / MonthlyDays drive the
	// per-class cutoffs. Defaults track the docs/book guidance
	// (7 daily + 4 weekly), monthly is reserved for future
	// retention tiers.
	RetentionDailyDays   int
	RetentionWeeklyDays  int
	RetentionMonthlyDays int

	// classifyDay derives the retention class for a fresh
	// snapshot from the calendar. Overridable for tests.
	classifyDay func(time.Time) string

	// now is overridable for deterministic testing.
	now func() time.Time

	// runMu serialises backup passes with each other and with
	// retention sweeps, so an admin "run now" click cannot race a
	// tick and a prune cannot lock the repository mid-pass.
	runMu sync.Mutex

	// running tracks the loops Run starts and the passes BackupNowAsync
	// starts, so shutdown can wait for an interrupted backup to record
	// its outcome before the database closes.
	running sync.WaitGroup

	// Admission and shutdown share a lock so no work can be registered
	// after shutdown starts waiting on running.
	lifecycleMu sync.Mutex
	stopped     bool
	root        context.Context
	cancel      context.CancelFunc
}

// NewBackupScheduler builds a scheduler. service holds the per-
// account orchestration; the scheduler is a pure dispatcher on
// top of it plus the catalog/config repos for retention sweeps.
func NewBackupScheduler(
	db *sql.DB,
	configs *repo.BackupConfigRepo,
	service BackupExecutor,
	logger *slog.Logger,
) *BackupScheduler {
	if logger == nil {
		logger = slog.Default()
	}
	root, cancel := context.WithCancel(context.Background())
	return &BackupScheduler{
		root:                 root,
		cancel:               cancel,
		configs:              configs,
		catalog:              repo.NewBackupRepo(db),
		nodes:                repo.NewNodeRepo(db),
		accounts:             repo.NewAccountRepo(db),
		service:              service,
		logger:               logger,
		BackupInterval:       24 * time.Hour,
		RetentionInterval:    1 * time.Hour,
		RetentionDailyDays:   7,
		RetentionWeeklyDays:  28,
		RetentionMonthlyDays: 90,
		classifyDay:          defaultClassifyDay,
		now:                  func() time.Time { return time.Now().UTC() },
	}
}

// Run fires both loops until ctx cancels, then stops the scheduler,
// including admin-triggered passes. Backup tick fires once
// at startup so a panel restart picks up a missed nightly window;
// duplicate-snapshot avoidance lives at the catalog layer (Phase
// 4 adds a once-per-day-per-account guard from the catalog row
// timestamps).
func (s *BackupScheduler) Run(ctx context.Context) {
	s.logger.Info("backup scheduler started",
		"backup_interval", s.BackupInterval,
		"retention_interval", s.RetentionInterval)
	context.AfterFunc(ctx, s.stop)
	s.start(ctx, s.runBackupLoop)
	s.start(ctx, s.runRetentionLoop)
}

func (s *BackupScheduler) start(ctx context.Context, fn func(context.Context)) bool {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	if s.stopped || ctx.Err() != nil {
		return false
	}
	runCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.root, cancel)
	s.running.Go(func() {
		defer cancel()
		defer stop()
		fn(runCtx)
	})
	return true
}

func (s *BackupScheduler) stop() {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	s.stopped = true
	s.cancel()
}

// Shutdown refuses new passes, cancels all running work, and waits for its
// outcome to be recorded, or for ctx to end.
func (s *BackupScheduler) Shutdown(ctx context.Context) error {
	s.stop()
	return s.Wait(ctx)
}

// Wait blocks until every loop started by Run and every pass started by
// BackupNowAsync has returned, or ctx ends. Cancel their contexts first.
func (s *BackupScheduler) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("backup scheduler: wait for running passes: %w", ctx.Err())
	}
}

func (s *BackupScheduler) runBackupLoop(ctx context.Context) {
	if s.BackupInterval <= 0 {
		return
	}
	s.BackupNow(ctx)
	t := time.NewTicker(s.BackupInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.BackupNow(ctx)
		}
	}
}

func (s *BackupScheduler) runRetentionLoop(ctx context.Context) {
	if s.RetentionInterval <= 0 {
		return
	}
	s.RetentionSweepNow(ctx)
	t := time.NewTicker(s.RetentionInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.RetentionSweepNow(ctx)
		}
	}
}

// BackupNow walks every backup-enabled node and triggers per-
// account backups sequentially. Returns the count of accounts
// attempted and the count that failed; cron logs the same totals.
func (s *BackupScheduler) BackupNow(ctx context.Context) (attempted, failed int) {
	s.runMu.Lock()
	defer s.runMu.Unlock()

	return s.backupNowLocked(ctx)
}

// BackupNowAsync starts a backup pass in the background. It returns
// false when stopped or a cron or admin-triggered pass or a retention
// sweep is already running, so HTTP handlers can reject duplicate clicks
// instead of queueing an unbounded number of fleet walks.
func (s *BackupScheduler) BackupNowAsync(ctx context.Context) bool {
	if !s.runMu.TryLock() {
		return false
	}
	if !s.start(ctx, func(runCtx context.Context) {
		defer s.runMu.Unlock()
		s.backupNowLocked(runCtx)
	}) {
		s.runMu.Unlock()
		return false
	}
	return true
}

func (s *BackupScheduler) backupNowLocked(ctx context.Context) (attempted, failed int) {
	nodes, _, err := s.nodes.List(ctx, backupSchedulerNodeScanLimit, 0)
	if err != nil {
		s.logger.Warn("backup tick: list nodes failed", "error", err)
		return 0, 0
	}

	now := s.now()
	retentionClass := s.classifyDay(now)
	dayStart := utcDayStart(now)

	for _, node := range nodes {
		if ctx.Err() != nil {
			break
		}
		nodeID := node.ID
		if node.Status != models.NodeStatusActive || node.AgentURL == "" {
			continue
		}
		cfg, err := s.configs.Get(ctx, nodeID)
		if err != nil {
			if !errors.Is(err, repo.ErrBackupConfigNotFound) {
				s.logger.Warn("backup tick: load node config failed",
					"node_id", nodeID, "error", err)
			}
			continue
		}
		if !cfg.Enabled {
			continue
		}

		accs, _, err := s.accounts.ListByNode(ctx, nodeID, backupSchedulerAccountScanLimit, 0)
		if err != nil {
			s.logger.Warn("backup tick: list accounts failed",
				"node_id", nodeID, "error", err)
			continue
		}
		for _, acc := range accs {
			// A cancelled pass stops here: the backup that was running
			// has recorded its outcome, and starting another would only
			// leave a row for the next process to find.
			if ctx.Err() != nil {
				break
			}
			// ListByNode leaves out deleted accounts. A suspended one is
			// backed up too: suspension stops serving the tenant, not its
			// data, and retention would otherwise age out every snapshot.
			// A fleet pass can take hours; assess liveness when this
			// account is reached, not when the pass began.
			liveAfter := s.now().Add(-JobStaleAfter)
			alreadyBackedUp, err := s.catalog.HasRecentSnapshot(ctx, acc.ID, retentionClass, dayStart, liveAfter)
			if err != nil {
				s.logger.Warn("backup tick: duplicate guard failed, attempting backup",
					"node_id", nodeID, "account_id", acc.ID,
					"retention", retentionClass, "error", err)
			} else if alreadyBackedUp {
				s.logger.Info("backup tick: skipping account with existing same-day snapshot",
					"node_id", nodeID, "account_id", acc.ID,
					"retention", retentionClass)
				continue
			}
			attempted++
			if _, err := s.service.RunBackupForAccount(ctx, acc.ID, retentionClass); err != nil {
				failed++
				s.logger.Warn("backup tick: account backup failed",
					"node_id", nodeID, "account_id", acc.ID,
					"retention", retentionClass, "error", err)
				if errors.Is(err, ErrBackupNodeTimeout) {
					break
				}
			}
		}
	}
	s.logger.Info("backup tick complete",
		"retention_class", retentionClass,
		"attempted", attempted, "failed", failed)
	return attempted, failed
}

func utcDayStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// SetNowForTest overrides the scheduler clock. It is intentionally
// exported only as a test hook; production callers should leave the
// default UTC clock in place.
func (s *BackupScheduler) SetNowForTest(t time.Time) {
	s.now = func() time.Time { return t.UTC() }
}

// SetClassifyDayForTest overrides retention-class selection for tests.
func (s *BackupScheduler) SetClassifyDayForTest(fn func(time.Time) string) {
	if fn != nil {
		s.classifyDay = fn
	}
}

// RetentionSweepNow walks the catalog for snapshots past their
// retention cutoff and calls Forget on each, then forgets the queued
// snapshots that no catalog row points at. It does nothing while a
// backup pass runs; the next sweep catches up.
func (s *BackupScheduler) RetentionSweepNow(ctx context.Context) (forgotten, errored int) {
	if !s.runMu.TryLock() {
		s.logger.Info("retention sweep: backup pass running, deferred to the next sweep")
		return 0, 0
	}
	defer s.runMu.Unlock()

	now := s.now()
	deferred := 0
	// silent holds the nodes that let a call run out of time in this sweep.
	silent := map[uuid.UUID]bool{}
	// tally counts one forget. A repository in use is not a failure: the
	// snapshot is still there for the next sweep.
	tally := func(nodeID uuid.UUID, err error, msg string, attrs ...any) {
		if errors.Is(err, ErrBackupNodeTimeout) {
			silent[nodeID] = true
		}
		switch {
		case errors.Is(err, ErrBackupRepositoryBusy):
			deferred++
		case err != nil:
			errored++
			s.logger.Warn(msg, append(attrs, "error", err)...)
		default:
			forgotten++
		}
	}

	nodes, _, err := s.nodes.List(ctx, backupSchedulerNodeScanLimit, 0)
	if err != nil {
		s.logger.Warn("retention sweep: list nodes failed", "error", err)
		return 0, 0
	}

	for _, node := range nodes {
		cfg, err := s.configs.Get(ctx, node.ID)
		if err != nil {
			if !errors.Is(err, repo.ErrBackupConfigNotFound) {
				s.logger.Warn("retention sweep: load node config failed",
					"node_id", node.ID, "error", err)
			}
			continue
		}
		dailyCut := now.AddDate(0, 0, -retentionDays(cfg.RetentionDailyDays, s.RetentionDailyDays))
		weeklyCut := now.AddDate(0, 0, -retentionDays(cfg.RetentionWeeklyDays, s.RetentionWeeklyDays))
		monthlyCut := now.AddDate(0, 0, -retentionDays(cfg.RetentionMonthlyDays, s.RetentionMonthlyDays))
		// The daily policy promises one restore point per day for that many
		// days, so keep that many newest snapshots whatever their age: failed
		// or skipped runs never leave a tenant with fewer.
		keepNewest := retentionDays(cfg.RetentionDailyDays, s.RetentionDailyDays)

		expired, err := s.catalog.ListExpiredForNode(ctx, node.ID, dailyCut, weeklyCut, monthlyCut, keepNewest)
		if err != nil {
			s.logger.Warn("retention sweep: list expired failed",
				"node_id", node.ID, "error", err)
			continue
		}
		for _, b := range expired {
			if silent[node.ID] {
				break
			}
			tally(node.ID, s.service.Forget(ctx, b.ID), "retention sweep: forget failed",
				"catalog_id", b.ID, "node_id", node.ID)
		}
	}

	var after *models.PendingBackupForget
	for ctx.Err() == nil {
		pending, err := s.catalog.ListPendingForgets(ctx, backupSchedulerPendingForgetScanLimit, after)
		if err != nil {
			errored++
			s.logger.Warn("retention sweep: list queued forgets failed", "error", err)
			break
		}
		for _, p := range pending {
			if ctx.Err() != nil {
				break
			}
			if silent[p.NodeID] {
				continue
			}
			tally(p.NodeID, s.service.ForgetPending(ctx, p), "retention sweep: forget of queued snapshot failed",
				"node_id", p.NodeID, "snapshot_id", p.SnapshotID, "tenant_id", p.TenantID,
				"earlier_failures", p.Attempts)
		}
		if len(pending) < backupSchedulerPendingForgetScanLimit {
			break
		}
		after = pending[len(pending)-1]
	}

	if forgotten > 0 || errored > 0 || deferred > 0 {
		s.logger.Info("retention sweep complete",
			"forgotten", forgotten, "errored", errored, "deferred_repository_in_use", deferred)
	}
	return forgotten, errored
}

func retentionDays(configured, fallback int) int {
	if configured > 0 {
		return configured
	}
	if fallback > 0 {
		return fallback
	}
	return 1
}

// DefaultClassifyDay is the exported entry point onto the
// retention-class calendar mapping. Production code uses the
// internal classifyDay field directly; tests assert against
// this exported alias so the boundary semantics are pinned to
// the public API.
func DefaultClassifyDay(t time.Time) string { return defaultClassifyDay(t) }

// defaultClassifyDay maps a calendar date to a retention class:
//   - first of month  → monthly (kept longest)
//   - Sunday          → weekly
//   - other           → daily
//
// Hierarchical: a Sunday that is also the first of the month is
// monthly. Lets the retention tiers stack without a separate
// tagging table.
func defaultClassifyDay(t time.Time) string {
	if t.Day() == 1 {
		return models.BackupRetentionMonthly
	}
	if t.Weekday() == time.Sunday {
		return models.BackupRetentionWeekly
	}
	return models.BackupRetentionDaily
}
