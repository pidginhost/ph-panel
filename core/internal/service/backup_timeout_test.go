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
