package repo_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAccountMigrationRepo_InsertRunningAllowsOneRunningMigrationPerAccount(t *testing.T) {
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

	r := repo.NewAccountMigrationRepo(db)
	staleBefore := time.Now().UTC().Add(-5 * time.Minute)
	first := &models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}
	require.NoError(t, r.InsertRunning(t.Context(), first, staleBefore))

	second := &models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}
	require.ErrorIs(t, r.InsertRunning(t.Context(), second, staleBefore), repo.ErrAccountMigrationInProgress)

	// The unique index is the backstop for callers that skip InsertRunning.
	_, err := db.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id, status, phase)
		VALUES ($1, $2, $3, 'running', 'validating')`, accountID, sourceID, destID)
	require.Error(t, err)

	require.NoError(t, r.MarkFailed(t.Context(), first.ID, models.AccountMigrationPhaseBackingUp, "boom"))
	third := &models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}
	require.NoError(t, r.InsertRunning(t.Context(), third, staleBefore), "a finished migration does not block the next one")
}

func TestAccountMigrationRepo_InsertRunningTakesOverAnOrphanedRow(t *testing.T) {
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

	now := time.Now().UTC()
	var orphan models.AccountMigration
	require.NoError(t, db.QueryRow(`INSERT INTO account_migrations
		(account_id, source_node_id, dest_node_id, status, phase, heartbeat_at)
		VALUES ($1, $2, $3, 'running', 'restoring_destination', $4) RETURNING id`,
		accountID, sourceID, destID, now.Add(-time.Hour)).Scan(&orphan.ID))

	r := repo.NewAccountMigrationRepo(db)
	next := &models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}
	require.NoError(t, r.InsertRunning(t.Context(), next, now.Add(-5*time.Minute)),
		"a row whose run died must not block a retry")

	old, err := r.FindByID(t.Context(), orphan.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AccountMigrationStatusFailed, old.Status)
	assert.Contains(t, old.Error, "interrupted")
}

func TestAccountMigrationRepo_HeartbeatAndFailStaleRunning(t *testing.T) {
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

	r := repo.NewAccountMigrationRepo(db)
	now := time.Now().UTC()
	m := &models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}
	require.NoError(t, r.InsertRunning(t.Context(), m, now.Add(-5*time.Minute)))
	_, err := db.Exec(`UPDATE account_migrations SET heartbeat_at = $2 WHERE id = $1`, m.ID, now.Add(-time.Hour))
	require.NoError(t, err)

	require.NoError(t, r.Heartbeat(t.Context(), m.ID))
	_, err = r.FailStaleRunning(t.Context(), now.Add(-5*time.Minute))
	require.NoError(t, err)
	row, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AccountMigrationStatusRunning, row.Status, "a fresh heartbeat keeps the row live")

	_, err = db.Exec(`UPDATE account_migrations SET heartbeat_at = $2 WHERE id = $1`, m.ID, now.Add(-time.Hour))
	require.NoError(t, err)
	n, err := r.FailStaleRunning(t.Context(), now.Add(-5*time.Minute))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(1))
	row, err = r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AccountMigrationStatusFailed, row.Status)
	assert.NotNil(t, row.FinishedAt)
	require.ErrorIs(t, r.Heartbeat(t.Context(), m.ID), repo.ErrJobNotRunning)
}

func TestAccountMigrationRepo_TerminalRowsRejectLateWrites(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	sourceID, sourceCleanup := createTestNode(t, db)
	t.Cleanup(sourceCleanup)
	destID, destCleanup := createTestNode(t, db)
	t.Cleanup(destCleanup)
	accountID, accountCleanup := seedBackupTestAccount(t, db, sourceID)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, accountID)
		assert.NoError(t, err)
		accountCleanup()
	})
	r := repo.NewAccountMigrationRepo(db)
	row := &models.AccountMigration{AccountID: accountID, SourceNodeID: sourceID, DestNodeID: destID}
	require.NoError(t, r.InsertRunning(t.Context(), row, time.Now().Add(-time.Minute)))
	require.NoError(t, r.MarkFailed(t.Context(), row.ID, models.AccountMigrationPhaseRestoringDestination, repo.StaleJobError))
	before, err := r.FindByID(t.Context(), row.ID)
	require.NoError(t, err)
	require.ErrorIs(t, r.UpdatePhase(t.Context(), row.ID, models.AccountMigrationPhaseCompleted), repo.ErrJobNotRunning)
	require.ErrorIs(t, r.AttachBackup(t.Context(), row.ID, uuid.New()), repo.ErrJobNotRunning)
	require.ErrorIs(t, r.MarkFailed(t.Context(), row.ID, models.AccountMigrationPhaseBackingUp, "late failure"), repo.ErrJobNotRunning)
	require.ErrorIs(t, r.MarkSucceeded(t.Context(), row.ID), repo.ErrJobNotRunning)
	after, err := r.FindByID(t.Context(), row.ID)
	require.NoError(t, err)
	assert.Equal(t, before, after, "a completed or swept migration is immutable")
}
