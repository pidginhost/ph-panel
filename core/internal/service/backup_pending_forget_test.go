package service_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// pendingForgetsOn returns the queued forgets for nodeID, ignoring rows
// other tests sharing the database left on their own nodes.
func pendingForgetsOn(t *testing.T, db *sql.DB, nodeID uuid.UUID) []*models.PendingBackupForget {
	t.Helper()
	all, err := repo.NewBackupRepo(db).ListPendingForgets(context.Background(), 10_000, nil)
	require.NoError(t, err)
	var out []*models.PendingBackupForget
	for _, p := range all {
		if p.NodeID == nodeID {
			out = append(out, p)
		}
	}
	return out
}

func TestBackupService_ForgetPending(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	cases := []struct {
		name string
		// prepare may mark the repository in use or make the agent fail.
		prepare func(t *testing.T, db *sql.DB, nodeID, tenantID uuid.UUID, agent *backupProvisioning)
		wantErr error
		// forgotten is true when the agent forgets the snapshot and the
		// queue row goes away.
		forgotten bool
		attempts  int
	}{
		{
			name:      "agent forgets the snapshot",
			prepare:   func(*testing.T, *sql.DB, uuid.UUID, uuid.UUID, *backupProvisioning) {},
			forgotten: true,
		},
		{
			name: "agent failure is recorded and kept for the next sweep",
			prepare: func(_ *testing.T, _ *sql.DB, _, _ uuid.UUID, agent *backupProvisioning) {
				agent.forgetErr = errors.New("repository unreachable")
			},
			wantErr:  errors.New("repository unreachable"),
			attempts: 1,
		},
		{
			name: "repository in use waits without counting an attempt",
			prepare: func(t *testing.T, db *sql.DB, nodeID, tenantID uuid.UUID, _ *backupProvisioning) {
				insertRunningBackup(t, db, nodeID, tenantID, time.Now().UTC())
			},
			wantErr: service.ErrBackupRepositoryBusy,
		},
		{
			name: "config lookup failure is recorded without forgetting",
			prepare: func(t *testing.T, db *sql.DB, nodeID, _ uuid.UUID, _ *backupProvisioning) {
				_, err := db.Exec(`DELETE FROM backup_configs WHERE node_id = $1`, nodeID)
				require.NoError(t, err)
			},
			wantErr:  repo.ErrBackupConfigNotFound,
			attempts: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, db, accounts, cleanup := schedulerFixture(t, 1)
			t.Cleanup(cleanup)
			nodeID := backupNodeForAccount(t, db, accounts[0])
			goneTenant := uuid.New()
			require.NoError(t, repo.NewBackupRepo(db).QueueForget(context.Background(), nodeID, goneTenant, "snap-left-behind"))

			agent := &backupProvisioning{}
			tc.prepare(t, db, nodeID, accounts[0], agent)
			svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
			_, dialer := startBackupAgent(t, agent)
			svc.WithDialer(dialer)

			queued := pendingForgetsOn(t, db, nodeID)
			require.Len(t, queued, 1)
			err := svc.ForgetPending(context.Background(), queued[0])

			left := pendingForgetsOn(t, db, nodeID)
			if tc.forgotten {
				require.NoError(t, err)
				assert.Equal(t, []string{"snap-left-behind"}, agent.forgetCalls)
				assert.Empty(t, left, "a forgotten snapshot leaves the queue")
				return
			}
			require.Error(t, err)
			if errors.Is(tc.wantErr, service.ErrBackupRepositoryBusy) {
				require.ErrorIs(t, err, service.ErrBackupRepositoryBusy)
				assert.Empty(t, agent.forgetCalls, "the agent must not prune a repository in use")
			} else {
				assert.Contains(t, err.Error(), tc.wantErr.Error())
			}
			require.Len(t, left, 1, "the snapshot stays queued until it is forgotten")
			assert.Equal(t, tc.attempts, left[0].Attempts)
			if tc.attempts > 0 {
				assert.Contains(t, left[0].LastError, tc.wantErr.Error())
			}
		})
	}
}

func TestBackupScheduler_RetentionSweepForgetsQueuedSnapshots(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	nodeID := backupNodeForAccount(t, db, accounts[0])
	require.NoError(t, repo.NewBackupRepo(db).QueueForget(context.Background(), nodeID, uuid.New(), "snap-terminated"))
	queued := pendingForgetsOn(t, db, nodeID)
	require.Len(t, queued, 1)

	forgotten, _ := sched.RetentionSweepNow(context.Background())
	assert.GreaterOrEqual(t, forgotten, 1)
	exec.mu.Lock()
	defer exec.mu.Unlock()
	assert.Contains(t, exec.pending, queued[0].ID, "the sweep forgets snapshots queued after their catalog row went away")
}

func TestBackupService_RunBackupForAccountQueuesSnapshotWhoseRowWentAway(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	nodeID := backupNodeForAccount(t, db, accounts[0])

	svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
	_, dialer := startBackupAgent(t, &backupProvisioning{
		// The account is deleted while the agent is still uploading.
		onBackup: func() {
			_, err := db.Exec(`DELETE FROM backups WHERE tenant_id = $1`, accounts[0])
			assert.NoError(t, err)
		},
		backupResult: &agentv1.BackupTenantResult{Success: true, SnapshotId: "snap-orphan", Sha256: "sha", Bytes: 1},
	})
	svc.WithDialer(dialer)

	_, err := svc.RunBackupForAccount(context.Background(), accounts[0], models.BackupRetentionDaily)
	require.Error(t, err)

	queued := pendingForgetsOn(t, db, nodeID)
	require.Len(t, queued, 1, "a snapshot finished after its catalog row went away must be queued, not leaked")
	assert.Equal(t, "snap-orphan", queued[0].SnapshotID)
	assert.Equal(t, accounts[0], queued[0].TenantID)
}

func TestBackupService_HandOffNodeBackups(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	seed := func(t *testing.T, db *sql.DB, nodeID, tenantID uuid.UUID) uuid.UUID {
		t.Helper()
		catalogID := uuid.New()
		_, err := db.Exec(`INSERT INTO backups (id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
			VALUES ($1, $2, $3, 'snap-cataloged', 'daily', 'success')`, catalogID, tenantID, nodeID)
		require.NoError(t, err)
		require.NoError(t, repo.NewBackupRepo(db).QueueForget(context.Background(), nodeID, uuid.New(), "snap-queued"))
		return catalogID
	}

	t.Run("shared repository moves to the peer", func(t *testing.T) {
		_, _, db, accounts, cleanup := schedulerFixture(t, 1)
		t.Cleanup(cleanup)
		nodeID := backupNodeForAccount(t, db, accounts[0])
		peer := insertBackupNode(t, db, backupRepoURL(t, db, nodeID))
		catalogID := seed(t, db, nodeID, accounts[0])

		svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
		orphaned, err := svc.HandOffNodeBackups(context.Background(), nodeID)
		require.NoError(t, err)
		assert.Zero(t, orphaned)

		row, err := repo.NewBackupRepo(db).FindByID(context.Background(), catalogID)
		require.NoError(t, err)
		assert.Equal(t, peer, row.NodeID, "the peer can still restore and expire the snapshot")
		assert.Empty(t, pendingForgetsOn(t, db, nodeID))
		moved := pendingForgetsOn(t, db, peer)
		require.Len(t, moved, 1)
		assert.Equal(t, "snap-queued", moved[0].SnapshotID)
	})

	t.Run("repository no other node uses is reported", func(t *testing.T) {
		_, _, db, accounts, cleanup := schedulerFixture(t, 1)
		t.Cleanup(cleanup)
		nodeID := backupNodeForAccount(t, db, accounts[0])
		insertBackupNode(t, db, "s3:s3.test/phpanel-test/"+uuid.NewString())
		catalogID := seed(t, db, nodeID, accounts[0])

		svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
		orphaned, err := svc.HandOffNodeBackups(context.Background(), nodeID)
		require.NoError(t, err)
		assert.Equal(t, 2, orphaned, "both snapshots stay in a repository nothing else reaches")

		row, err := repo.NewBackupRepo(db).FindByID(context.Background(), catalogID)
		require.NoError(t, err)
		assert.Equal(t, nodeID, row.NodeID)
		assert.Len(t, pendingForgetsOn(t, db, nodeID), 1)
	})

	for _, unavailable := range []string{"disabled", "different passphrase", "inactive", "no agent"} {
		t.Run("shared repository peer is "+unavailable, func(t *testing.T) {
			_, _, db, accounts, cleanup := schedulerFixture(t, 1)
			t.Cleanup(cleanup)
			nodeID := backupNodeForAccount(t, db, accounts[0])
			peer := insertBackupNode(t, db, backupRepoURL(t, db, nodeID))
			catalogID := seed(t, db, nodeID, accounts[0])
			configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
			cfg, err := configs.Get(t.Context(), peer)
			require.NoError(t, err)
			switch unavailable {
			case "disabled":
				cfg.Enabled = false
			case "different passphrase":
				cfg.RepoPassphrase = "another-passphrase"
			case "inactive":
				_, err = db.Exec(`UPDATE nodes SET status = 'disabled' WHERE id = $1`, peer)
			case "no agent":
				_, err = db.Exec(`UPDATE nodes SET agent_url = '' WHERE id = $1`, peer)
			}
			require.NoError(t, err)
			require.NoError(t, configs.Upsert(t.Context(), cfg))
			svc := service.NewBackupService(db, nil, nil, configs)
			_, err = svc.HandOffNodeBackups(t.Context(), nodeID)
			require.ErrorIs(t, err, service.ErrBackupRepositoryMismatch,
				"unavailable access does not prove the repository belongs only to this node")
			row, err := repo.NewBackupRepo(db).FindByID(t.Context(), catalogID)
			require.NoError(t, err)
			assert.Equal(t, nodeID, row.NodeID)
		})
	}

	t.Run("handoff preserves the original retention deadline", func(t *testing.T) {
		_, _, db, accounts, cleanup := schedulerFixture(t, 1)
		t.Cleanup(cleanup)
		nodeID := backupNodeForAccount(t, db, accounts[0])
		peer := insertBackupNode(t, db, backupRepoURL(t, db, nodeID))
		configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
		cfg, err := configs.Get(t.Context(), nodeID)
		require.NoError(t, err)
		cfg.RetentionDailyDays = 30
		require.NoError(t, configs.Upsert(t.Context(), cfg))
		catalogID := seed(t, db, nodeID, accounts[0])
		_, err = db.Exec(`UPDATE backups SET taken_at = NOW() - INTERVAL '10 days' WHERE id = $1`, catalogID)
		require.NoError(t, err)
		svc := service.NewBackupService(db, nil, nil, configs)
		_, err = svc.HandOffNodeBackups(t.Context(), nodeID)
		require.NoError(t, err)
		now := time.Now().UTC()
		// No newest-snapshot floor, so only retain_until can keep the row.
		expired, err := repo.NewBackupRepo(db).ListExpiredForNode(t.Context(), peer, now.AddDate(0, 0, -7), now.AddDate(0, 0, -28), now.AddDate(0, 0, -90), 0)
		require.NoError(t, err)
		assert.Empty(t, expired, "a shorter peer policy must not erase backups before their original deadline")
	})
}

func TestBackupService_DeleteNodeRollsBackHandoffOnDestroyFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	nodeID := backupNodeForAccount(t, db, accounts[0])
	peer := insertBackupNode(t, db, backupRepoURL(t, db, nodeID))
	_, err := db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, peer, accounts[0])
	require.NoError(t, err)
	catalogID := uuid.New()
	_, err = db.Exec(`INSERT INTO backups (id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, 'snap-keep', 'daily', 'success')`, catalogID, accounts[0], nodeID)
	require.NoError(t, err)
	svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
	destroyErr := errors.New("provider unavailable")
	called := false
	_, err = svc.DeleteNode(t.Context(), nodeID, func(context.Context, *models.Node) error {
		called = true
		return destroyErr
	})
	require.ErrorIs(t, err, destroyErr)
	require.True(t, called)
	row, err := repo.NewBackupRepo(db).FindByID(t.Context(), catalogID)
	require.NoError(t, err)
	assert.Equal(t, nodeID, row.NodeID, "failed deletion must not leave a partial handoff")
	node, err := repo.NewNodeRepo(db).FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, node)
}

func TestBackupScheduler_RetentionSweepReachesBeyondBusyFirstPage(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	nodeID := backupNodeForAccount(t, db, accounts[0])
	_, err := db.Exec(`INSERT INTO backup_pending_forgets (node_id, tenant_id, snapshot_id)
		SELECT $1, $2, 'snap-' || n FROM generate_series(1, 10001) n`, nodeID, uuid.New())
	require.NoError(t, err)
	// The executor leaves rows queued, like deferred or failed attempts.
	sched.RetentionSweepNow(t.Context())
	exec.mu.Lock()
	defer exec.mu.Unlock()
	assert.GreaterOrEqual(t, len(exec.pending), 10001, "unresolved earlier rows must not starve later snapshots")
}
