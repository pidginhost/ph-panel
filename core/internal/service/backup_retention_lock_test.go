package service_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// sweepingExecutor runs the retention sweep from inside every backup, the
// way an hourly sweep tick lands in the middle of a long nightly pass.
type sweepingExecutor struct {
	sweep   func() (forgotten, errored int)
	swept   [][2]int
	forgets []uuid.UUID
}

func (e *sweepingExecutor) RunBackupForAccount(_ context.Context, accountID uuid.UUID, retention string) (*models.Backup, error) {
	forgotten, errored := e.sweep()
	e.swept = append(e.swept, [2]int{forgotten, errored})
	return &models.Backup{ID: uuid.New(), TenantID: accountID, RetentionClass: retention, Status: models.BackupStatusSuccess}, nil
}

func (e *sweepingExecutor) Forget(_ context.Context, catalogID uuid.UUID) error {
	e.forgets = append(e.forgets, catalogID)
	return nil
}

func (e *sweepingExecutor) ForgetPending(context.Context, *models.PendingBackupForget) error {
	return nil
}

func TestBackupScheduler_RetentionSweepWaitsForBackupPass(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	expired := uuid.New()
	takenAt := time.Now().UTC().AddDate(0, 0, -30)
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status, taken_at, finished_at)
		VALUES ($1, $2, $3, 'snap-expired', 'daily', 'success', $4, $4)`,
		expired, accounts[0], backupNodeForAccount(t, db, accounts[0]), takenAt)
	require.NoError(t, err)
	// The default 7-day policy keeps the newest 7 snapshots whatever their age.
	insertRecentSnapshots(t, db, backupNodeForAccount(t, db, accounts[0]), accounts[0], time.Now().UTC(), 7)

	exec := &sweepingExecutor{}
	sched := service.NewBackupScheduler(db, repo.NewBackupConfigRepo(db, schedulerTestKeyring()), exec, nil)
	exec.sweep = func() (int, int) { return sched.RetentionSweepNow(context.Background()) }

	attempted, failed := sched.BackupNow(context.Background())
	require.Equal(t, 1, attempted)
	require.Equal(t, 0, failed)
	assert.Equal(t, [][2]int{{0, 0}}, exec.swept,
		"a sweep that fires during a backup pass must not prune the repository the pass writes to")
	assert.Empty(t, exec.forgets)

	forgotten, errored := sched.RetentionSweepNow(context.Background())
	assert.Equal(t, 1, forgotten)
	assert.Equal(t, 0, errored)
	assert.Equal(t, []uuid.UUID{expired}, exec.forgets, "the next sweep after the pass forgets the snapshot")
}

func TestBackupScheduler_RetentionSweepDefersBusyRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	expired := uuid.New()
	takenAt := time.Now().UTC().AddDate(0, 0, -30)
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status, taken_at, finished_at)
		VALUES ($1, $2, $3, 'snap-busy', 'daily', 'success', $4, $4)`,
		expired, accounts[0], backupNodeForAccount(t, db, accounts[0]), takenAt)
	require.NoError(t, err)
	// Fill the 7-snapshot floor so the old snapshot is listed and reaches
	// the busy forget.
	insertRecentSnapshots(t, db, backupNodeForAccount(t, db, accounts[0]), accounts[0], time.Now().UTC(), 7)
	exec.forgetErr = fmt.Errorf("forget: %w", service.ErrBackupRepositoryBusy)

	forgotten, errored := sched.RetentionSweepNow(context.Background())
	assert.Equal(t, 0, forgotten)
	assert.Equal(t, 0, errored, "a snapshot left for the next sweep is not a failure")
	_, attempted := exec.snapshot()
	assert.Equal(t, []uuid.UUID{expired}, attempted, "the sweep must try the expired snapshot before deferring it")
}

func TestBackupService_ForgetWaitsWhileRepositoryInUse(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	cases := []struct {
		name string
		// use records work on the repository; it gets the fixture's node,
		// the tenant, and the catalog row being forgotten.
		use  func(t *testing.T, db *sql.DB, nodeID, tenantID, catalogID uuid.UUID)
		busy bool
	}{
		{
			name: "live backup on the node",
			use: func(t *testing.T, db *sql.DB, nodeID, tenantID, _ uuid.UUID) {
				insertRunningBackup(t, db, nodeID, tenantID, time.Now().UTC())
			},
			busy: true,
		},
		{
			name: "live backup on a node sharing the repository",
			use: func(t *testing.T, db *sql.DB, nodeID, tenantID, _ uuid.UUID) {
				peer := insertBackupNode(t, db, backupRepoURL(t, db, nodeID))
				insertRunningBackup(t, db, peer, tenantID, time.Now().UTC())
			},
			busy: true,
		},
		{
			name: "shared repository with different S3 region metadata",
			use: func(t *testing.T, db *sql.DB, nodeID, tenantID, _ uuid.UUID) {
				peer := insertBackupNode(t, db, backupRepoURL(t, db, nodeID))
				_, err := db.Exec(`UPDATE backup_configs SET s3_region = 'another-region' WHERE node_id = $1`, peer)
				require.NoError(t, err)
				insertRunningBackup(t, db, peer, tenantID, time.Now().UTC())
			},
			busy: true,
		},
		{
			name: "running restore of the snapshot",
			use: func(t *testing.T, db *sql.DB, _, tenantID, catalogID uuid.UUID) {
				_, err := db.Exec(`INSERT INTO backup_restores (tenant_id, backup_id, snapshot_id, status, phase)
					VALUES ($1, $2, 'snap-expiring', 'running', 'queued')`, tenantID, catalogID)
				require.NoError(t, err)
			},
			busy: true,
		},
		{
			name: "running migration off the node",
			use: func(t *testing.T, db *sql.DB, nodeID, tenantID, _ uuid.UUID) {
				dest := insertBackupNode(t, db, backupRepoURL(t, db, nodeID))
				_, err := db.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id, status, phase)
					VALUES ($1, $2, $3, 'running', 'restoring_destination')`, tenantID, nodeID, dest)
				require.NoError(t, err)
			},
			busy: true,
		},
		{
			name: "backup row left by a dead run",
			use: func(t *testing.T, db *sql.DB, nodeID, tenantID, _ uuid.UUID) {
				insertRunningBackup(t, db, nodeID, tenantID, time.Now().UTC().Add(-time.Hour))
			},
		},
		{
			name: "live backup on a node with another repository",
			use: func(t *testing.T, db *sql.DB, _, tenantID, _ uuid.UUID) {
				other := insertBackupNode(t, db, "s3:s3.test/phpanel-test/"+uuid.NewString())
				insertRunningBackup(t, db, other, tenantID, time.Now().UTC())
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, db, accounts, cleanup := schedulerFixture(t, 1)
			t.Cleanup(cleanup)
			nodeID := backupNodeForAccount(t, db, accounts[0])
			catalogID := uuid.New()
			_, err := db.Exec(`INSERT INTO backups
				(id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
				VALUES ($1, $2, $3, 'snap-expiring', 'daily', 'success')`,
				catalogID, accounts[0], nodeID)
			require.NoError(t, err)
			tc.use(t, db, nodeID, accounts[0], catalogID)

			svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
			stub, dialer := startBackupAgent(t, &backupProvisioning{})
			svc.WithDialer(dialer)

			err = svc.Forget(context.Background(), catalogID)
			_, findErr := repo.NewBackupRepo(db).FindByID(context.Background(), catalogID)
			if tc.busy {
				require.ErrorIs(t, err, service.ErrBackupRepositoryBusy)
				assert.Empty(t, stub.forgetCalls, "the agent must not prune a repository in use")
				assert.NoError(t, findErr, "a refused forget keeps the catalog row for the next sweep")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []string{"snap-expiring"}, stub.forgetCalls)
			assert.ErrorIs(t, findErr, repo.ErrBackupNotFound)
		})
	}
}

func TestBackupService_NewWorkWaitsForForget(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, operation := range []string{"backup", "restore"} {
		t.Run(operation, func(t *testing.T) {
			_, _, db, accounts, cleanup := schedulerFixture(t, 1)
			t.Cleanup(cleanup)
			nodeID := backupNodeForAccount(t, db, accounts[0])
			catalogID := uuid.New()
			_, err := db.Exec(`INSERT INTO backups (id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
				VALUES ($1, $2, $3, 'snap-expiring', 'daily', 'success')`, catalogID, accounts[0], nodeID)
			require.NoError(t, err)
			_, err = db.Exec(`UPDATE accounts SET status = 'suspended' WHERE id = $1`, accounts[0])
			require.NoError(t, err)
			svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
			var workErr error
			agent := &backupProvisioning{onForget: func() {
				ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
				defer cancel()
				if operation == "backup" {
					_, workErr = svc.RunBackupForAccount(ctx, accounts[0], models.BackupRetentionDaily)
				} else {
					workErr = svc.RunRestore(ctx, catalogID)
				}
			}}
			_, dialer := startBackupAgent(t, agent)
			svc.WithDialer(dialer)
			require.NoError(t, svc.Forget(t.Context(), catalogID))
			require.Error(t, workErr, "work admitted after the idle check must wait for pruning")
			if operation == "restore" {
				assert.ErrorIs(t, workErr, service.ErrRestoreLiveDataUntouched)
				assert.Zero(t, agent.restoreCalls)
			}
			var backups int
			require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM backups WHERE tenant_id = $1`, accounts[0]).Scan(&backups))
			assert.Zero(t, backups, "a backup waiting for prune must not be admitted yet")
		})
	}
}

func insertRunningBackup(t *testing.T, db *sql.DB, nodeID, tenantID uuid.UUID, heartbeat time.Time) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO backups (tenant_id, node_id, retention_class, status, taken_at, heartbeat_at)
		VALUES ($1, $2, 'daily', 'running', $3, $3)`, tenantID, nodeID, heartbeat)
	require.NoError(t, err)
}

func backupRepoURL(t *testing.T, db *sql.DB, nodeID uuid.UUID) string {
	t.Helper()
	var url string
	require.NoError(t, db.QueryRow(`SELECT repo_url FROM backup_configs WHERE node_id = $1`, nodeID).Scan(&url))
	return url
}

// insertBackupNode adds a node whose backup config matches the fixture's
// except for repoURL.
func insertBackupNode(t *testing.T, db *sql.DB, repoURL string) uuid.UUID {
	t.Helper()
	nodeID := uuid.New()
	_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token)
		VALUES ($1, $2, $3, '192.0.2.20', 'all_in_one', 'active', 100, 'https://192.0.2.20:9443', 'tok')`,
		nodeID, "peer-"+uuid.NewString()[:8], "peer-host")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM account_migrations WHERE source_node_id = $1 OR dest_node_id = $1`, nodeID)
		_, _ = db.Exec(`DELETE FROM backups WHERE node_id = $1`, nodeID)
		_, _ = db.Exec(`DELETE FROM node_events WHERE node_id = $1`, nodeID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID)
	})
	require.NoError(t, repo.NewBackupConfigRepo(db, schedulerTestKeyring()).Upsert(context.Background(), &models.BackupConfig{
		NodeID:         nodeID,
		Enabled:        true,
		S3Endpoint:     "https://s3.test",
		S3Bucket:       "phpanel-test",
		RepoURL:        repoURL,
		RepoPassphrase: "passphrase",
	}))
	return nodeID
}
