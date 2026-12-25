package service

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// StaleJobSweeper fails running rows whose run stopped heartbeating. A panel
// process that dies mid-run leaves its backup, restore, or migration row
// running; nothing else would ever finish it, and a running restore or
// migration row keeps the account claimed. Judging by heartbeat rather than
// by process makes the sweep safe while another panel process or phpanelctl
// is still working.
//
// A swept migration's or restore's tenant is left as the dead run left it,
// usually suspended: the sweep cannot tell how far the run got, and the
// row's phase is what the operator needs to decide what to do. A swept
// database cluster migration is resumed by the next request for it.
type StaleJobSweeper struct {
	provisions *NodeProvisioner
	backups    *repo.BackupRepo
	migrations *repo.AccountMigrationRepo
	restores   *repo.BackupRestoreRepo
	dbClusters *repo.DbClusterMigrationRepo
	logger     *slog.Logger
	now        func() time.Time
}

func NewStaleJobSweeper(db *sql.DB, logger *slog.Logger) *StaleJobSweeper {
	if logger == nil {
		logger = slog.Default()
	}
	return &StaleJobSweeper{
		provisions: NewNodeProvisioner(NodeProvisionerConfig{Nodes: repo.NewNodeRepo(db)}),
		backups:    repo.NewBackupRepo(db),
		migrations: repo.NewAccountMigrationRepo(db),
		restores:   repo.NewBackupRestoreRepo(db),
		dbClusters: repo.NewDbClusterMigrationRepo(db),
		logger:     logger,
		now:        func() time.Time { return time.Now().UTC() },
	}
}

// SweepNow fails every running row that has not heartbeated for
// JobStaleAfter. Failures are logged; the next sweep retries.
func (s *StaleJobSweeper) SweepNow(ctx context.Context) {
	if err := s.provisions.SweepInFlight(ctx); err != nil {
		s.logger.WarnContext(ctx, "stale job sweep failed", "kind", "node provisioning", "error", err)
	}
	staleBefore := s.now().Add(-JobStaleAfter)
	sweeps := []struct {
		kind string
		fail func(context.Context, time.Time) (int64, error)
	}{
		{"backups", s.backups.FailStaleRunning},
		{"account migrations", s.migrations.FailStaleRunning},
		{"restores", s.restores.FailStaleRunning},
		{"database cluster migrations", s.dbClusters.FailStaleRunning},
	}
	for _, sweep := range sweeps {
		n, err := sweep.fail(ctx, staleBefore)
		if err != nil {
			s.logger.WarnContext(ctx, "stale job sweep failed", "kind", sweep.kind, "error", err)
			continue
		}
		if n > 0 {
			s.logger.WarnContext(ctx, "stale job sweep: failed orphaned rows", "kind", sweep.kind, "count", n)
		}
	}
}

// Run sweeps once and then every JobHeartbeatInterval until ctx ends.
func (s *StaleJobSweeper) Run(ctx context.Context) {
	s.SweepNow(ctx)
	ticker := time.NewTicker(JobHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.SweepNow(ctx)
		}
	}
}
