package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestBackupServiceRecognizesAgentDeadlineBeforeLocalTimer(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
	_, dial := startBackupAgent(t, &backupProvisioning{backupErr: status.Error(codes.DeadlineExceeded, "agent deadline")})
	svc.WithDialer(dial)
	_, err := svc.RunBackupForAccount(t.Context(), accounts[0], models.BackupRetentionDaily)
	require.ErrorIs(t, err, service.ErrBackupNodeTimeout)
	require.Equal(t, codes.DeadlineExceeded, status.Code(err))
}

func TestBackupServiceGivesUpOnASilentNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	service.ShortenBackupCalls(t, 200*time.Millisecond)
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	nodeID := backupNodeForAccount(t, db, accounts[0])
	svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
	agent, dialer := startBackupAgent(t, &backupProvisioning{backupEntered: make(chan struct{})})
	svc.WithDialer(dialer)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	_, err := svc.RunBackupForAccount(ctx, accounts[0], models.BackupRetentionDaily)
	require.ErrorIs(t, err, service.ErrBackupNodeTimeout)
	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM backups WHERE tenant_id = $1`, accounts[0]).Scan(&status))
	assert.Equal(t, models.BackupStatusFailed, status)

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	agent.onForget = func() { <-release }
	require.NoError(t, repo.NewBackupRepo(db).QueueForget(ctx, nodeID, uuid.New(), "snap"))
	err = svc.ForgetPending(ctx, pendingForgetsOn(t, db, nodeID)[0])
	require.ErrorIs(t, err, service.ErrBackupNodeTimeout)
	assert.Len(t, pendingForgetsOn(t, db, nodeID), 1, "the snapshot stays queued")
}

// One silent node costs a pass one time limit, not one per account.
func TestBackupSchedulerLeavesASilentNodeForTheNextPass(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 3)
	t.Cleanup(cleanup)
	nodeID := backupNodeForAccount(t, db, accounts[0])
	timeout := errors.Join(errors.New("agent rpc"), service.ErrBackupNodeTimeout)
	exec.failOn = map[uuid.UUID]error{}
	for _, id := range accounts {
		exec.failOn[id] = timeout
	}
	attempted, failed := sched.BackupNow(t.Context())
	assert.Equal(t, 1, attempted)
	assert.Equal(t, 1, failed)

	exec.forgetErr = timeout
	catalog := repo.NewBackupRepo(db)
	for _, snap := range []string{"one", "two", "three"} {
		require.NoError(t, catalog.QueueForget(t.Context(), nodeID, uuid.New(), snap))
	}
	_, errored := sched.RetentionSweepNow(t.Context())
	assert.Equal(t, 1, errored)
}

func TestSilentRestoreReleasesRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	service.ShortenBackupCalls(t, 200*time.Millisecond)
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	node := backupNodeForAccount(t, db, accounts[0])
	svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
	_, dial := startBackupAgent(t, &backupProvisioning{restoreEntered: make(chan struct{})})
	svc.WithDialer(dial)
	_, err := db.Exec("UPDATE accounts SET status='suspended' WHERE id=$1", accounts[0])
	require.NoError(t, err)
	catalog := uuid.New()
	_, err = db.Exec(`INSERT INTO backups(id,tenant_id,node_id,restic_snapshot_id,retention_class,status)
 VALUES ($1,$2,$3,'snapshot','daily','success')`, catalog, accounts[0], node)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err = svc.RunRestore(ctx, catalog)
	require.ErrorIs(t, err, service.ErrBackupNodeTimeout)
	require.NotErrorIs(t, err, service.ErrRestoreLiveDataUntouched)
	unlock, err := repo.LockBackupRepository(ctx, db, node, true)
	require.NoError(t, err)
	unlock()
}

func TestGranularRestoreBoundsAgentCalls(t *testing.T) {
	check := func(ctx context.Context) {
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.InDelta(t, service.RestoreJobTimeout.Seconds(), time.Until(deadline).Seconds(), 5)
	}
	svc := service.NewRestoreService(service.RestoreServiceConfig{
		List: func(ctx context.Context, _ *agentv1.ListBackupSnapshotsRequest) (*agentv1.ListBackupSnapshotsResponse, error) {
			check(ctx)
			return &agentv1.ListBackupSnapshotsResponse{}, nil
		},
		Browse: func(ctx context.Context, _ *agentv1.BrowseBackupSnapshotRequest) (*agentv1.BrowseBackupSnapshotResponse, error) {
			check(ctx)
			return &agentv1.BrowseBackupSnapshotResponse{}, nil
		},
		Restore: func(ctx context.Context, _ *agentv1.RestoreBackupPathsRequest) (*agentv1.RestoreBackupPathsResponse, error) {
			check(ctx)
			return &agentv1.RestoreBackupPathsResponse{}, nil
		},
	})
	account := uuid.New()
	_, err := svc.ListSnapshots(t.Context(), account)
	require.NoError(t, err)
	_, err = svc.Browse(t.Context(), account, "snap", "/")
	require.NoError(t, err)
	_, err = svc.Restore(t.Context(), account, service.RestorePathsRequest{SnapshotID: "snap", Paths: []string{"/file"}, Mode: agentv1.RestoreMode_RESTORE_MODE_STAGING, RestoreKind: agentv1.RestoreKind_RESTORE_KIND_SITE_FILES})
	require.NoError(t, err)
}
