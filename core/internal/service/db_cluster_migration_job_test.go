package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestDbClusterMigrationService_ReplacedWorkerCannotMutateSuccessor(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, exportFails := range []bool{false, true} {
		t.Run(map[bool]string{false: "export succeeds", true: "export fails"}[exportFails], func(t *testing.T) {
			dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
			t.Cleanup(cleanup)
			ctx := t.Context()
			input := service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID}
			dp := &fakeClusterDataPlane{}
			if exportFails {
				dp.exportErr = errors.New("export interrupted")
			}
			svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)
			old, err := svc.Start(ctx, input)
			require.NoError(t, err)
			dp.onExport = func(string) {
				mustExec(t, dbConn, `UPDATE db_cluster_migrations SET heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, old.ID)
				successor, err := svc.Start(ctx, input)
				require.NoError(t, err)
				require.Equal(t, old.ID, successor.ID)
			}
			_, err = svc.Run(ctx, old)
			require.ErrorIs(t, err, repo.ErrJobNotRunning)
			row, err := repo.NewDbClusterMigrationRepo(dbConn).FindByID(ctx, old.ID)
			require.NoError(t, err)
			assert.Equal(t, models.DbClusterMigrationStatusRunning, row.Status)
			assert.Equal(t, models.DbClusterMigrationPhaseExporting, row.Phase)
			assert.Empty(t, row.Error)
			require.Len(t, row.Databases, 1)
			assert.Equal(t, models.DbClusterMigrationDBPhaseExporting, row.Databases[0].Phase)
			assert.Empty(t, dp.created)
			account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
			require.NoError(t, err)
			assert.Nil(t, account.DbClusterID)
			assert.Equal(t, models.StatusSuspended, account.Status, "old rollback must not activate the new run's tenant")
		})
	}
}

func TestDbClusterMigrationService_DelayedWorkerCannotUseReplacedClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, abandon := range []bool{false, true} {
		t.Run(map[bool]string{false: "run", true: "abandon"}[abandon], func(t *testing.T) {
			dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
			t.Cleanup(cleanup)
			ctx := t.Context()
			dp := &fakeClusterDataPlane{}
			svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)
			input := service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID}
			old, err := svc.Start(ctx, input)
			require.NoError(t, err)
			mustExec(t, dbConn, `UPDATE db_cluster_migrations SET heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, old.ID)
			_, err = svc.Start(ctx, input)
			require.NoError(t, err)
			if abandon {
				_, err = svc.Abandon(ctx, old, service.ErrJobsShuttingDown)
			} else {
				_, err = svc.Run(ctx, old)
			}
			require.ErrorIs(t, err, repo.ErrJobNotRunning)
			row, err := repo.NewDbClusterMigrationRepo(dbConn).FindByID(ctx, old.ID)
			require.NoError(t, err)
			assert.Equal(t, models.DbClusterMigrationStatusRunning, row.Status)
			assert.Equal(t, models.DbClusterMigrationPhaseValidating, row.Phase)
			assert.Empty(t, dp.exported)
			account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
			require.NoError(t, err)
			assert.Nil(t, account.DbClusterID)
			assert.Equal(t, models.StatusActive, account.Status)
		})
	}
}

func TestDbClusterMigrationService_ExpiredWorkerCannotReactivateRestore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	t.Cleanup(func() { _, _ = dbConn.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, accountID) })
	dp := &fakeClusterDataPlane{exportErr: errors.New("export interrupted")}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)
	migration, err := svc.Start(t.Context(), service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID})
	require.NoError(t, err)
	dp.onExport = func(string) {
		mustExec(t, dbConn, `UPDATE db_cluster_migrations SET heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, migration.ID)
		require.NoError(t, repo.NewBackupRestoreRepo(dbConn).InsertRunning(t.Context(),
			&models.BackupRestore{TenantID: accountID}, time.Now().Add(-service.JobStaleAfter)))
	}
	_, err = svc.Run(t.Context(), migration)
	require.ErrorIs(t, err, repo.ErrJobNotRunning)
	row, err := repo.NewDbClusterMigrationRepo(dbConn).FindByID(t.Context(), migration.ID)
	require.NoError(t, err)
	assert.Equal(t, repo.StaleJobError, row.Error)
	account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	assert.Equal(t, models.StatusSuspended, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusSuspended)
}

func TestDbClusterMigrationService_CompensationKeepsClaimAlive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resuming := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	events := service.NewEventDispatcher()
	events.On(service.EventTenantStatusChanged, func(_ context.Context, event service.Event) {
		if event.Account.Status == models.StatusActive {
			close(resuming)
			<-release
		}
	})
	dp := &fakeClusterDataPlane{exportErr: context.Canceled, onExport: func(string) { cancel() }}
	svc := service.NewDbClusterMigrationService(dbConn, service.NewAccountService(dbConn, nil, events), dp, dp, dp, dp, dp, nil)
	migration, err := svc.Start(ctx, service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID})
	require.NoError(t, err)
	go func() {
		_, err := svc.Run(ctx, migration)
		done <- err
	}()
	t.Cleanup(func() {
		close(release)
		require.ErrorIs(t, <-done, context.Canceled)
	})
	select {
	case <-resuming:
	case <-time.After(10 * time.Second):
		t.Fatal("rollback did not begin")
	}
	var before time.Time
	require.NoError(t, dbConn.QueryRow(`SELECT heartbeat_at FROM db_cluster_migrations WHERE id = $1`, migration.ID).Scan(&before))
	require.Eventually(t, func() bool {
		var heartbeat time.Time
		var status string
		err := dbConn.QueryRow(`SELECT heartbeat_at, status FROM db_cluster_migrations WHERE id = $1`, migration.ID).Scan(&heartbeat, &status)
		return err == nil && heartbeat.After(before) && status == models.DbClusterMigrationStatusRunning
	}, service.JobHeartbeatInterval+10*time.Second, 100*time.Millisecond,
		"cancellation must not stop heartbeats while an activation push is still in flight")
}

func TestDbClusterMigrationService_CancelledMidExportRollsBackAndReactivates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The request that started the migration goes away during the export.
	dp := &fakeClusterDataPlane{exportErr: context.Canceled, onExport: func(string) { cancel() }}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)

	migration, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID})
	require.Error(t, err)
	require.NotNil(t, migration)

	row, err := repo.NewDbClusterMigrationRepo(dbConn).FindByID(context.Background(), migration.ID)
	require.NoError(t, err)
	assert.Equal(t, models.DbClusterMigrationStatusFailed, row.Status, "the migration row must not stay running")
	account, err := repo.NewAccountRepo(dbConn).FindByID(context.Background(), accountID)
	require.NoError(t, err)
	assert.Nil(t, account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusActive)
}

func TestDbClusterMigrationService_RefusesWhileAnotherRunIsLive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	_, err := dbConn.Exec(`INSERT INTO db_cluster_migrations (account_id, target_cluster_id, source_node_id, status, phase)
		VALUES ($1, $2, $3, 'running', 'exporting')`, accountID, clusterID, sourceNodeID)
	require.NoError(t, err)

	dp := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)
	migration, err := svc.MigrateAccount(context.Background(), service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID})
	require.ErrorIs(t, err, repo.ErrDbClusterMigrationInProgress)
	assert.Nil(t, migration)
	assert.Empty(t, dp.exported, "a second run must not export under the first")
}

func TestDbClusterMigrationService_ResumesRowLeftByDeadRun(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	var orphan uuid.UUID
	require.NoError(t, dbConn.QueryRow(`INSERT INTO db_cluster_migrations
		(account_id, target_cluster_id, source_node_id, status, phase, heartbeat_at, reactivate_account)
		VALUES ($1, $2, $3, 'running', 'exporting', $4, true) RETURNING id`,
		accountID, clusterID, sourceNodeID, time.Now().UTC().Add(-time.Hour)).Scan(&orphan))

	dp := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)
	migration, err := svc.MigrateAccount(context.Background(), service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID})
	require.NoError(t, err)
	assert.Equal(t, orphan, migration.ID, "the dead run's row is resumed, not duplicated")
	assert.Equal(t, models.DbClusterMigrationStatusSuccess, migration.Status)
}

func TestStaleJobSweeper_FailsOrphanedDbClusterMigrations(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	var orphan uuid.UUID
	require.NoError(t, dbConn.QueryRow(`INSERT INTO db_cluster_migrations
		(account_id, target_cluster_id, source_node_id, status, phase, heartbeat_at)
		VALUES ($1, $2, $3, 'running', 'importing', $4) RETURNING id`,
		accountID, clusterID, sourceNodeID, time.Now().UTC().Add(-time.Hour)).Scan(&orphan))

	service.NewStaleJobSweeper(dbConn, nil).SweepNow(context.Background())

	row, err := repo.NewDbClusterMigrationRepo(dbConn).FindByID(context.Background(), orphan)
	require.NoError(t, err)
	assert.Equal(t, models.DbClusterMigrationStatusFailed, row.Status)
	assert.Equal(t, models.DbClusterMigrationPhaseImporting, row.Phase)
	assert.Contains(t, row.Error, "interrupted")
}
