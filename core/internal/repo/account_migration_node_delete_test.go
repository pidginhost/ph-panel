package repo_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestNodeRepo_DeleteKeepsFinishedAccountMigrationHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	sourceID, sourceCleanup := createTestNode(t, db)
	t.Cleanup(sourceCleanup)
	destID, destCleanup := createTestNode(t, db)
	t.Cleanup(destCleanup)
	accountID, accountCleanup := seedBackupTestAccount(t, db, sourceID)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, accountID)
		accountCleanup()
	})

	migrations := repo.NewAccountMigrationRepo(db)
	m := &models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}
	require.NoError(t, migrations.InsertRunning(t.Context(), m, time.Now().UTC().Add(-5*time.Minute)))

	running, err := migrations.HasRunningForNode(t.Context(), sourceID)
	require.NoError(t, err)
	assert.True(t, running, "a running migration off the node blocks its deletion")
	running, err = migrations.HasRunningForNode(t.Context(), destID)
	require.NoError(t, err)
	assert.True(t, running, "a running migration onto the node blocks its deletion")
	require.Error(t, repo.NewNodeRepo(db).Delete(t.Context(), destID),
		"every deletion path must refuse a running migration endpoint")

	_, err = db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, destID, accountID)
	require.NoError(t, err)
	require.NoError(t, migrations.MarkSucceeded(t.Context(), m.ID))
	running, err = migrations.HasRunningForNode(t.Context(), sourceID)
	require.NoError(t, err)
	assert.False(t, running)

	require.NoError(t, repo.NewNodeRepo(db).Delete(t.Context(), sourceID),
		"a node that was a migration endpoint can be deleted once the migration finished")

	kept, err := migrations.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	assert.Equal(t, sourceID, kept.SourceNodeID, "the history keeps the deleted node's id")
	assert.Equal(t, destID, kept.DestNodeID)

	_, err = db.Exec(`UPDATE account_migrations SET status = 'running' WHERE id = $1`, m.ID)
	require.Error(t, err, "a historical migration cannot restart against a deleted node")
}

func TestNodeRepo_DeleteKeepsFinishedCpanelMigrationHistory(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	jobs := repo.NewCpanelMigrationRepo(db)
	job := newCpanelMigration(t, db)
	job.NodeID = &nodeID
	insertCpanelMigration(t, jobs, db, job)

	active, err := jobs.HasActiveForNode(t.Context(), nodeID)
	require.NoError(t, err)
	assert.True(t, active, "a pending import onto the node blocks its deletion")
	require.Error(t, repo.NewNodeRepo(db).Delete(t.Context(), nodeID),
		"pending imports protect their target on every deletion path")

	require.NoError(t, jobs.MarkFailed(t.Context(), job.ID, "source unreachable"))
	active, err = jobs.HasActiveForNode(t.Context(), nodeID)
	require.NoError(t, err)
	assert.False(t, active)

	require.NoError(t, repo.NewNodeRepo(db).Delete(t.Context(), nodeID),
		"a node a finished cPanel import targeted can be deleted")

	kept, err := jobs.FindByID(t.Context(), job.ID)
	require.NoError(t, err)
	require.NotNil(t, kept.NodeID)
	assert.Equal(t, nodeID, *kept.NodeID, "the history keeps the deleted node's id")
	_, err = db.Exec(`UPDATE cpanel_migrations SET status = 'pending' WHERE id = $1`, job.ID)
	require.Error(t, err, "an import cannot be queued against a deleted node")
}
