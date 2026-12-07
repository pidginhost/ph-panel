package service_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestBackupScheduler_OrphanedRunningRowDoesNotBlockBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	sched.SetNowForTest(now)
	sched.SetClassifyDayForTest(func(time.Time) string { return models.BackupRetentionDaily })

	// A run started this morning whose panel died: still "running", but
	// nothing has refreshed its heartbeat for an hour.
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, retention_class, status, taken_at, heartbeat_at)
		VALUES ($1, $2, $3, 'daily', 'running', $4, $4)`,
		uuid.New(), accounts[0], backupNodeForAccount(t, db, accounts[0]), now.Add(-time.Hour))
	require.NoError(t, err)

	attempted, failed := sched.BackupNow(context.Background())
	assert.Equal(t, 1, attempted)
	assert.Equal(t, 0, failed)
	got, _ := exec.snapshot()
	require.Len(t, got, 1)
	assert.Equal(t, accounts[0], got[0].accountID)
}

func TestBackupScheduler_LiveRunningRowStillSkipsAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	sched.SetNowForTest(now)
	sched.SetClassifyDayForTest(func(time.Time) string { return models.BackupRetentionDaily })

	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, retention_class, status, taken_at, heartbeat_at)
		VALUES ($1, $2, $3, 'daily', 'running', $4, $5)`,
		uuid.New(), accounts[0], backupNodeForAccount(t, db, accounts[0]), now.Add(-time.Hour), now.Add(-time.Minute))
	require.NoError(t, err)

	attempted, _ := sched.BackupNow(context.Background())
	assert.Equal(t, 0, attempted, "a backup another run is still driving must not be duplicated")
	got, _ := exec.snapshot()
	assert.Empty(t, got)
}

func TestBackupScheduler_RefreshesLivenessCutoffDuringPass(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 2)
	t.Cleanup(cleanup)
	now := time.Now().UTC()
	sched.SetNowForTest(now)
	sched.SetClassifyDayForTest(func(time.Time) string { return models.BackupRetentionDaily })

	var once sync.Once
	exec.onBackup = func() {
		once.Do(func() {
			// While the first backup runs, another panel stops beating.
			// It must not suppress the second account later in this pass.
			for _, accountID := range accounts {
				_, err := db.Exec(`INSERT INTO backups
					(tenant_id, node_id, retention_class, status, taken_at, heartbeat_at)
					VALUES ($1, $2, 'daily', 'running', $3, $3)`,
					accountID, backupNodeForAccount(t, db, accountID), now)
				require.NoError(t, err)
			}
			sched.SetNowForTest(now.Add(2 * service.JobStaleAfter))
		})
	}

	attempted, failed := sched.BackupNow(t.Context())
	assert.Equal(t, 2, attempted, "use the cutoff at each account, not at pass start")
	assert.Zero(t, failed)
}

func TestBackupScheduler_CancelsAdminPassWhenRunStops(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
	svc := service.NewBackupService(db, nil, nil, configs)
	entered := make(chan struct{})
	_, dialer := startBackupAgent(t, &backupProvisioning{backupEntered: entered})
	svc.WithDialer(dialer)
	sched := service.NewBackupScheduler(db, configs, svc, nil)
	sched.BackupInterval = 0
	sched.RetentionInterval = 0
	runCtx, stopRun := context.WithCancel(t.Context())
	defer stopRun()
	sched.Run(runCtx)
	passCtx, stopPass := context.WithCancel(context.Background())
	t.Cleanup(func() {
		stopPass()
		waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		assert.NoError(t, sched.Wait(waitCtx))
	})
	require.True(t, sched.BackupNowAsync(passCtx))
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("admin backup did not start")
	}
	stopRun()
	waitCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, sched.Wait(waitCtx), "shutdown must cancel admin-triggered passes too")
	rows, err := repo.NewBackupRepo(db).ListByTenant(t.Context(), accounts[0], 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, models.BackupStatusFailed, rows[0].Status)
	assert.NotNil(t, rows[0].FinishedAt)
	assert.False(t, sched.BackupNowAsync(context.Background()), "a stopped scheduler must reject new passes")
}

func TestBackupService_RunBackupForAccountFinalisesRowWhenCallerCancels(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
	entered := make(chan struct{})
	_, dialer := startBackupAgent(t, &backupProvisioning{backupEntered: entered})
	svc.WithDialer(dialer)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	_, err := svc.RunBackupForAccount(ctx, accounts[0], models.BackupRetentionDaily)
	require.Error(t, err)

	rows, err := repo.NewBackupRepo(db).ListByTenant(context.Background(), accounts[0], 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, models.BackupStatusFailed, rows[0].Status,
		"a cancelled caller must not leave the row running for the scheduler to trip over")
	assert.NotEmpty(t, rows[0].Error)
	assert.NotNil(t, rows[0].FinishedAt)
}

func TestStaleJobSweeper_FailsOrphanedBackupRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	now := time.Now().UTC()
	orphan := uuid.New()
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, retention_class, status, taken_at, heartbeat_at)
		VALUES ($1, $2, $3, 'daily', 'running', $4, $4)`,
		orphan, accounts[0], backupNodeForAccount(t, db, accounts[0]), now.Add(-time.Hour))
	require.NoError(t, err)

	service.NewStaleJobSweeper(db, nil).SweepNow(context.Background())

	row, err := repo.NewBackupRepo(db).FindByID(context.Background(), orphan)
	require.NoError(t, err)
	assert.Equal(t, models.BackupStatusFailed, row.Status)
	assert.Contains(t, row.Error, "interrupted")
}

func TestBackupScheduler_TickStopsWhenContextIsCancelled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, _, _, cleanup := schedulerFixture(t, 3)
	t.Cleanup(cleanup)

	ctx, cancel := context.WithCancel(context.Background())
	exec.onBackup = cancel

	attempted, _ := sched.BackupNow(ctx)
	assert.Equal(t, 1, attempted, "a shutting-down panel must not start more backups")
	got, _ := exec.snapshot()
	assert.Len(t, got, 1)
}

func TestBackupScheduler_WaitReturnsAfterRunIsCancelled(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, _, _, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	sched.RetentionInterval = time.Hour

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	exec.onBackup = func() {
		once.Do(func() { close(entered) })
		<-release
	}
	ctx, cancel := context.WithCancel(context.Background())
	sched.Run(ctx)
	<-entered

	cancel()
	short, shortCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer shortCancel()
	require.ErrorIs(t, sched.Wait(short), context.DeadlineExceeded,
		"Wait must not return while a backup is still being finished")

	close(release)
	long, longCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer longCancel()
	require.NoError(t, sched.Wait(long), "Wait must return once the scheduler loops have exited")
}
