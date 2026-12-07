package repo_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestBackupRestoreRepo_HeartbeatOnlyWhileRunningAndLatestForTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, tenantID)
		accountCleanup()
	})

	r := repo.NewBackupRestoreRepo(db)
	none, err := r.LatestForTenant(t.Context(), tenantID)
	require.NoError(t, err)
	assert.Nil(t, none, "a tenant that never restored has no last restore")

	staleBefore := time.Now().UTC().Add(-5 * time.Minute)
	first := &models.BackupRestore{TenantID: tenantID, SnapshotID: "snap-one"}
	require.NoError(t, r.InsertRunning(t.Context(), first, staleBefore))
	_, err = db.Exec(`UPDATE backup_restores SET heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, first.ID)
	require.NoError(t, err)
	require.NoError(t, r.Heartbeat(t.Context(), first.ID))
	var fresh bool
	require.NoError(t, db.QueryRow(`SELECT heartbeat_at > NOW() - interval '1 minute' FROM backup_restores WHERE id = $1`,
		first.ID).Scan(&fresh))
	assert.True(t, fresh)

	require.NoError(t, r.Finish(t.Context(), first.ID, models.BackupRestoreStatusFailed, models.BackupRestorePhaseRestoring, "boom", true))
	require.ErrorIs(t, r.Heartbeat(t.Context(), first.ID), repo.ErrJobNotRunning)

	second := &models.BackupRestore{TenantID: tenantID, SnapshotID: "snap-two"}
	require.NoError(t, r.InsertRunning(t.Context(), second, staleBefore))
	latest, err := r.LatestForTenant(t.Context(), tenantID)
	require.NoError(t, err)
	require.NotNil(t, latest)
	assert.Equal(t, second.ID, latest.ID)
	assert.Equal(t, models.BackupRestoreStatusRunning, latest.Status)

	done, err := r.FindByID(t.Context(), first.ID)
	require.NoError(t, err)
	assert.Equal(t, models.BackupRestoreStatusFailed, done.Status)
	assert.True(t, done.LeftSuspended)
	assert.Equal(t, "boom", done.Error)
	assert.NotNil(t, done.FinishedAt)

	assert.ErrorIs(t, r.SetPhase(t.Context(), first.ID, models.BackupRestorePhaseResuming), repo.ErrJobNotRunning)
	assert.ErrorIs(t, r.Finish(t.Context(), first.ID, models.BackupRestoreStatusSuccess, models.BackupRestorePhaseCompleted, "", false), repo.ErrJobNotRunning)
	unchanged, err := r.FindByID(t.Context(), first.ID)
	require.NoError(t, err)
	assert.Equal(t, done, unchanged, "a late worker must not rewrite a terminal outcome")
}
