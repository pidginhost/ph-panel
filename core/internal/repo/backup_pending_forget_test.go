package repo_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAccountRepo_HardDeleteQueuesConcurrentBackupInsert(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	accountID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.ExecContext(ctx, `INSERT INTO backups (tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, 'snap-concurrent', 'daily', 'success')`, accountID, nodeID)
	require.NoError(t, err)
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	done := make(chan error, 1)
	go func() { done <- repo.NewAccountRepo(db).HardDelete(ctx, accountID) }()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.NoError(t, <-done)
	var queued int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM backup_pending_forgets WHERE tenant_id = $1 AND snapshot_id = 'snap-concurrent'`, accountID).Scan(&queued))
	assert.Equal(t, 1, queued, "a snapshot committed while deletion waits must survive the catalog cascade")
}

func TestBackupRepo_MoveNodeSnapshotsMergesDuplicateForgets(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	from, cleanupFrom := createTestNode(t, db)
	t.Cleanup(cleanupFrom)
	to, cleanupTo := createTestNode(t, db)
	t.Cleanup(cleanupTo)
	r := repo.NewBackupRepo(db)
	tenant := uuid.New()
	require.NoError(t, r.QueueForget(t.Context(), from, tenant, "snap-shared"))
	require.NoError(t, r.QueueForget(t.Context(), to, tenant, "snap-shared"))
	require.NoError(t, r.MoveNodeSnapshots(t.Context(), from, to))
	var oldRows, newRows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM backup_pending_forgets WHERE node_id = $1`, from).Scan(&oldRows))
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM backup_pending_forgets WHERE node_id = $1`, to).Scan(&newRows))
	assert.Zero(t, oldRows)
	assert.Equal(t, 1, newRows)
}

func TestAccountRepo_HardDeleteQueuesBackupSnapshots(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	accountID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)

	_, err := db.Exec(`INSERT INTO backups (tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, 'snap-daily', 'daily', 'success'),
		       ($1, $2, 'snap-weekly', 'weekly', 'success'),
		       ($1, $2, '', 'daily', 'failed')`, accountID, nodeID)
	require.NoError(t, err)

	require.NoError(t, repo.NewAccountRepo(db).HardDelete(t.Context(), accountID))

	var catalogRows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM backups WHERE tenant_id = $1`, accountID).Scan(&catalogRows))
	assert.Zero(t, catalogRows, "the account's catalog goes with it")

	pending, err := repo.NewBackupRepo(db).ListPendingForgets(t.Context(), 10_000, nil)
	require.NoError(t, err)
	var snapshots []string
	for _, p := range pending {
		if p.TenantID != accountID {
			continue
		}
		assert.Equal(t, nodeID, p.NodeID, "the node that took a snapshot forgets it")
		assert.Zero(t, p.Attempts)
		snapshots = append(snapshots, p.SnapshotID)
	}
	assert.ElementsMatch(t, []string{"snap-daily", "snap-weekly"}, snapshots,
		"every snapshot still in the repository must be queued for forgetting")
}

func TestBackupRepo_PendingForgetBookkeeping(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBackupRepo(db)
	tenantID := uuid.New()
	require.NoError(t, r.QueueForget(t.Context(), nodeID, tenantID, "snap-queued"))
	require.NoError(t, r.QueueForget(t.Context(), nodeID, tenantID, "snap-queued"), "queueing twice is a no-op")

	onNode := func() []*models.PendingBackupForget {
		t.Helper()
		pending, err := r.ListPendingForgets(t.Context(), 10_000, nil)
		require.NoError(t, err)
		var out []*models.PendingBackupForget
		for _, p := range pending {
			if p.NodeID == nodeID {
				out = append(out, p)
			}
		}
		return out
	}
	queued := onNode()
	require.Len(t, queued, 1)
	assert.Equal(t, "snap-queued", queued[0].SnapshotID)
	assert.Equal(t, tenantID, queued[0].TenantID)

	require.NoError(t, r.RecordPendingForgetFailure(t.Context(), queued[0].ID, "agent unreachable"))
	failed := onNode()
	require.Len(t, failed, 1)
	assert.Equal(t, 1, failed[0].Attempts)
	assert.Equal(t, "agent unreachable", failed[0].LastError)

	require.NoError(t, r.DeletePendingForget(t.Context(), queued[0].ID))
	assert.Empty(t, onNode())
}

func TestBackupRepo_PendingForgetPagesAdvancePastFailures(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	r := repo.NewBackupRepo(db)
	tenantID := uuid.New()
	for _, snapshot := range []string{"snap-first", "snap-second", "snap-third"} {
		require.NoError(t, r.QueueForget(t.Context(), nodeID, tenantID, snapshot))
	}
	var after *models.PendingBackupForget
	var seen []string
	for {
		page, err := r.ListPendingForgets(t.Context(), 2, after)
		require.NoError(t, err)
		for _, row := range page {
			if row.NodeID == nodeID {
				seen = append(seen, row.SnapshotID)
				require.NoError(t, r.RecordPendingForgetFailure(t.Context(), row.ID, "agent unreachable"))
			}
		}
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1]
	}
	assert.ElementsMatch(t, []string{"snap-first", "snap-second", "snap-third"}, seen)
}
