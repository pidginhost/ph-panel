package repo_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAccountJobs_OneKindOfJobHoldsTheAccountAtATime(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	sourceID, sourceCleanup := createTestNode(t, db)
	t.Cleanup(sourceCleanup)
	destID, destCleanup := createTestNode(t, db)
	t.Cleanup(destCleanup)
	accountID, accountCleanup := seedBackupTestAccount(t, db, sourceID)
	cluster := &models.DbCluster{
		Name:         "jobs-" + uuid.NewString()[:8],
		Engine:       models.DbClusterEnginePostgreSQL,
		EndpointHost: "192.0.2.30",
		WritePort:    5000,
		ReadPort:     5001,
		SyncMode:     models.DbClusterSyncModeOn,
		EtcdTopology: models.DbClusterEtcdDedicated,
		Status:       models.DbClusterStatusActive,
	}
	require.NoError(t, repo.NewDbClusterRepo(db).Create(t.Context(), cluster))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM db_cluster_migrations WHERE account_id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, accountID)
		accountCleanup()
		_, _ = db.Exec(`DELETE FROM db_clusters WHERE id = $1`, cluster.ID)
	})

	staleBefore := time.Now().UTC().Add(-5 * time.Minute)
	nodeMoves := repo.NewAccountMigrationRepo(db)
	clusterMoves := repo.NewDbClusterMigrationRepo(db)
	restores := repo.NewBackupRestoreRepo(db)

	clusterMove := &models.DbClusterMigration{AccountID: accountID, TargetClusterID: cluster.ID, SourceNodeID: &sourceID}
	require.NoError(t, clusterMoves.InsertRunning(t.Context(), clusterMove, staleBefore))
	require.ErrorIs(t, nodeMoves.InsertRunning(t.Context(),
		&models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}, staleBefore),
		repo.ErrDbClusterMigrationInProgress)
	require.ErrorIs(t, restores.InsertRunning(t.Context(), &models.BackupRestore{TenantID: accountID}, staleBefore),
		repo.ErrDbClusterMigrationInProgress)

	// A run that stopped heartbeating no longer holds the account.
	_, err := db.Exec(`UPDATE db_cluster_migrations SET heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, clusterMove.ID)
	require.NoError(t, err)
	nodeMove := &models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}
	require.NoError(t, nodeMoves.InsertRunning(t.Context(), nodeMove, staleBefore))

	require.ErrorIs(t, clusterMoves.MarkRunning(t.Context(), clusterMove, staleBefore), repo.ErrAccountMigrationInProgress,
		"resuming the cluster move must wait for the node move")
	require.ErrorIs(t, clusterMoves.InsertRunning(t.Context(),
		&models.DbClusterMigration{AccountID: accountID, TargetClusterID: cluster.ID}, staleBefore),
		repo.ErrAccountMigrationInProgress)
	require.ErrorIs(t, clusterMoves.Heartbeat(t.Context(), clusterMove.ID, clusterMove.RunID), repo.ErrJobNotRunning,
		"a replaced job must not reclaim the account by heartbeating")

	_, err = db.Exec(`UPDATE account_migrations SET heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, nodeMove.ID)
	require.NoError(t, err)
	restore := &models.BackupRestore{TenantID: accountID}
	require.NoError(t, restores.InsertRunning(t.Context(), restore, staleBefore))
	require.ErrorIs(t, nodeMoves.Heartbeat(t.Context(), nodeMove.ID), repo.ErrJobNotRunning)

	_, err = db.Exec(`UPDATE backup_restores SET heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, restore.ID)
	require.NoError(t, err)
	require.NoError(t, nodeMoves.InsertRunning(t.Context(),
		&models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}, staleBefore))
	require.ErrorIs(t, restores.Heartbeat(t.Context(), restore.ID), repo.ErrJobNotRunning)
}
