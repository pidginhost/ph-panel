package service_test

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

type restoreFixture struct {
	db        *sql.DB
	accountID uuid.UUID
	catalogID uuid.UUID
	agent     *backupProvisioning
	svc       *service.TenantRestoreService
}

// newRestoreFixture seeds an active account with one successful snapshot on
// its own node and a restore service whose agent is agent.
func newRestoreFixture(t *testing.T, agent *backupProvisioning, events *service.EventDispatcher) restoreFixture {
	t.Helper()
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	f := restoreFixture{db: db, accountID: accounts[0], catalogID: uuid.New(), agent: agent}
	nodeID := backupNodeForAccount(t, db, f.accountID)
	_, err := db.Exec(`INSERT INTO backups (id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, $4, 'daily', 'success')`, f.catalogID, f.accountID, nodeID, "snap-"+f.catalogID.String()[:8])
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, f.accountID)
		_, _ = db.Exec(`DELETE FROM node_events WHERE node_id = $1`, nodeID)
	})

	configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
	backups := service.NewBackupService(db, nil, nil, configs)
	_, dialer := startBackupAgent(t, agent)
	backups.WithDialer(dialer)
	if events == nil {
		events = service.NewEventDispatcher()
	}
	f.svc = service.NewTenantRestoreService(db, backups, service.NewAccountService(db, nil, events), nil)
	return f
}

func (f restoreFixture) statuses(t *testing.T) (account, user string) {
	t.Helper()
	require.NoError(t, f.db.QueryRow(`SELECT a.status, u.status FROM accounts a JOIN users u ON u.id = a.user_id WHERE a.id = $1`,
		f.accountID).Scan(&account, &user))
	return account, user
}

func selfRestore(catalogID uuid.UUID) service.TenantRestoreRequest {
	return service.TenantRestoreRequest{CatalogID: catalogID, AutoSuspend: true, AutoResume: true}
}

func TestTenantRestoreService_SuccessResumesTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	req := selfRestore(f.catalogID)

	restore, err := f.svc.Start(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, models.BackupRestoreStatusRunning, restore.Status)
	done, err := f.svc.Run(context.Background(), restore, req)
	require.NoError(t, err)

	assert.Equal(t, models.BackupRestoreStatusSuccess, done.Status)
	assert.Equal(t, models.BackupRestorePhaseCompleted, done.Phase)
	assert.False(t, done.LeftSuspended)
	account, user := f.statuses(t)
	assert.Equal(t, models.StatusActive, account)
	assert.Equal(t, models.StatusActive, user)
	assert.Equal(t, 1, f.agent.restoreCalls)
}

func TestTenantRestoreService_PublicationFailureKeepsTenantSuspended(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events := service.NewEventDispatcher()
	f := newRestoreFixture(t, &backupProvisioning{}, events)
	// Cancel after the agent succeeds but before the panel can persist
	// new DNS revisions. Completion must not hide this unfinished work.
	events.On(service.EventBackupRestored, func(context.Context, service.Event) { cancel() })
	// BackupService emits through its own dispatcher.
	configs := repo.NewBackupConfigRepo(f.db, schedulerTestKeyring())
	backups := service.NewBackupService(f.db, nil, nil, configs).WithEvents(events)
	_, dialer := startBackupAgent(t, f.agent)
	backups.WithDialer(dialer)
	f.svc = service.NewTenantRestoreService(f.db, backups, service.NewAccountService(f.db, nil, events), nil)
	req := selfRestore(f.catalogID)
	job, err := f.svc.Start(ctx, req)
	require.NoError(t, err)
	done, err := f.svc.Run(ctx, job, req)
	require.Error(t, err)
	assert.Equal(t, models.BackupRestoreStatusFailed, done.Status)
	assert.True(t, done.LeftSuspended)
	assert.Contains(t, done.Error, "republish restored zones")
	account, _ := f.statuses(t)
	assert.Equal(t, models.StatusSuspended, account)
}

func TestTenantRestoreService_PendingDeletionAtAdmissionOrRun(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, phase := range []string{"admission", "run"} {
		t.Run(phase, func(t *testing.T) {
			f := newRestoreFixture(t, &backupProvisioning{}, nil)
			req := selfRestore(f.catalogID)
			var job *models.BackupRestore
			if phase == "run" {
				var err error
				job, err = f.svc.Start(t.Context(), req)
				require.NoError(t, err)
			}
			deletion := uuid.New()
			_, err := f.db.Exec(`INSERT INTO dns_cluster_tombstones
				(deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
				VALUES ($1, 'removed.example.test', $2, $3, true, false, 'pending')`,
				deletion, uuid.New(), f.accountID)
			require.NoError(t, err)
			t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM dns_cluster_tombstones WHERE deletion_id = $1`, deletion) })
			if phase == "run" {
				_, err = f.svc.Run(t.Context(), job, req)
			} else {
				// Repeat the service's preflight inside the job admission
				// transaction, after acquiring the account claim.
				err = repo.NewBackupRestoreRepo(f.db).InsertRunning(t.Context(), &models.BackupRestore{
					TenantID: f.accountID, BackupID: &f.catalogID, SnapshotID: "snapshot",
				}, time.Now().Add(-service.JobStaleAfter))
			}
			require.ErrorIs(t, err, service.ErrZoneDeletionPending)
			assert.Zero(t, f.agent.restoreCalls)
			account, _ := f.statuses(t)
			assert.Equal(t, models.StatusActive, account, "refuse before suspension")
		})
	}
}

// Restoring puts the zones back on their primary only, so it waits for
// the primary's removal, not for a secondary holder that is offline.
func TestTenantRestoreService_SecondaryHolderDoesNotBlock(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	deletion := uuid.New()
	_, err := f.db.Exec(`INSERT INTO dns_cluster_tombstones
		(deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
		VALUES ($1, 'removed.example.test', $2, $3, false, false, 'none')`, deletion, uuid.New(), f.accountID)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM dns_cluster_tombstones WHERE deletion_id = $1`, deletion) })
	req := selfRestore(f.catalogID)
	job, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	done, err := f.svc.Run(t.Context(), job, req)
	require.NoError(t, err)
	assert.Equal(t, models.BackupRestoreStatusSuccess, done.Status)
	assert.Equal(t, 1, f.agent.restoreCalls)
}

func TestTenantRestoreService_FailureBeforeLiveDataReactivatesAccountAndUser(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tc := range []struct {
		name  string
		agent *backupProvisioning
	}{
		{"snapshot unreadable", &backupProvisioning{restoreResult: &agentv1.RestoreTenantResult{
			Success: false, FailedStep: "restic_restore", Message: "repository locked"}}},
		{"manifest rejected", &backupProvisioning{restoreResult: &agentv1.RestoreTenantResult{
			Success: false, FailedStep: "manifest_read", Message: "database missing from dump"}}},
		{"agent refused before starting", &backupProvisioning{
			restoreErr: status.Error(codes.FailedPrecondition, "tenant must be suspended before restore")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRestoreFixture(t, tc.agent, nil)
			req := selfRestore(f.catalogID)
			restore, err := f.svc.Start(context.Background(), req)
			require.NoError(t, err)

			done, err := f.svc.Run(context.Background(), restore, req)
			require.Error(t, err)
			require.NotNil(t, done)
			assert.Equal(t, models.BackupRestoreStatusFailed, done.Status)
			assert.False(t, done.LeftSuspended, "nothing was restored, so the tenant goes back online")
			account, user := f.statuses(t)
			assert.Equal(t, models.StatusActive, account)
			assert.Equal(t, models.StatusActive, user, "a suspended user gets 401 on every request")
		})
	}
}

func TestTenantRestoreService_FailureAfterLiveDataKeepsTenantSuspended(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{restoreResult: &agentv1.RestoreTenantResult{
		Success: false, FailedStep: "home_apply", Message: "disk full"}}, nil)
	req := selfRestore(f.catalogID)
	restore, err := f.svc.Start(context.Background(), req)
	require.NoError(t, err)

	done, err := f.svc.Run(context.Background(), restore, req)
	require.Error(t, err)
	assert.Equal(t, models.BackupRestoreStatusFailed, done.Status)
	assert.Equal(t, models.BackupRestorePhaseRestoring, done.Phase)
	assert.True(t, done.LeftSuspended)
	assert.Contains(t, done.Error, "home_apply")
	account, _ := f.statuses(t)
	assert.Equal(t, models.StatusSuspended, account, "a half-restored site must not go back online")
}

func TestTenantRestoreService_CancelledRestoreRecordsItsOutcome(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	entered := make(chan struct{})
	f := newRestoreFixture(t, &backupProvisioning{restoreEntered: entered}, nil)
	req := selfRestore(f.catalogID)
	restore, err := f.svc.Start(context.Background(), req)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	done, err := f.svc.Run(ctx, restore, req)
	require.Error(t, err)

	row, err := repo.NewBackupRestoreRepo(f.db).FindByID(context.Background(), done.ID)
	require.NoError(t, err)
	assert.Equal(t, models.BackupRestoreStatusFailed, row.Status, "a cancelled job must not leave its row running")
	assert.NotNil(t, row.FinishedAt)
	assert.True(t, row.LeftSuspended, "the agent may have been replacing files when the call was cut")
	account, _ := f.statuses(t)
	assert.Equal(t, models.StatusSuspended, account)
}

func TestTenantRestoreService_OperatorRestoreOfSuspendedTenantLeavesItSuspended(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{restoreResult: &agentv1.RestoreTenantResult{
		Success: false, FailedStep: "restic_restore", Message: "repository locked"}}, nil)
	suspendFixtureAccount(t, f.db, f.accountID)
	req := service.TenantRestoreRequest{CatalogID: f.catalogID}

	restore, err := f.svc.Start(context.Background(), req)
	require.NoError(t, err)
	done, err := f.svc.Run(context.Background(), restore, req)
	require.Error(t, err)
	assert.True(t, done.LeftSuspended)
	account, user := f.statuses(t)
	assert.Equal(t, models.StatusSuspended, account, "the restore did not suspend it, so it must not wake it")
	assert.Equal(t, models.StatusSuspended, user)
}

func TestTenantRestoreService_RefusesActiveTenantWithoutAutoSuspend(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	restore, err := f.svc.Start(context.Background(), service.TenantRestoreRequest{CatalogID: f.catalogID})
	require.ErrorIs(t, err, service.ErrRestoreRequiresSuspendedAccount)
	assert.Nil(t, restore)
}

func TestTenantRestoreService_AbortsWhenSuspendDoesNotReachAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openFleetTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) { return nil, assert.AnError })
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	f := newRestoreFixture(t, &backupProvisioning{}, events)
	req := selfRestore(f.catalogID)
	restore, err := f.svc.Start(context.Background(), req)
	require.NoError(t, err)
	done, err := f.svc.Run(context.Background(), restore, req)
	wg.Wait()
	require.ErrorIs(t, err, service.ErrAgentPush)
	assert.Equal(t, models.BackupRestorePhaseSuspending, done.Phase)
	assert.False(t, done.LeftSuspended)
	assert.Zero(t, f.agent.restoreCalls, "the agent refuses a restore for a tenant it still serves")
	account, user := f.statuses(t)
	assert.Equal(t, models.StatusActive, account)
	assert.Equal(t, models.StatusActive, user)
}

func TestTenantRestoreService_OneRestoreOrMigrationPerAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	req := selfRestore(f.catalogID)
	first, err := f.svc.Start(context.Background(), req)
	require.NoError(t, err)

	_, err = f.svc.Start(context.Background(), req)
	require.ErrorIs(t, err, repo.ErrBackupRestoreInProgress)

	// A node migration of the same tenant waits for the restore too.
	sourceNodeID := backupNodeForAccount(t, f.db, f.accountID)
	destNodeID := uuid.New()
	_, err = f.db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token)
		VALUES ($1, $2, 'busy-dest', '192.0.2.20', 'all_in_one', 'active', 100, 'https://192.0.2.20:9443', 'tok')`,
		destNodeID, "busy-dest-"+uuid.NewString()[:8])
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = f.db.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, f.accountID)
		_, _ = f.db.Exec(`DELETE FROM nodes WHERE id = $1`, destNodeID)
	})
	migrations := repo.NewAccountMigrationRepo(f.db)
	staleBefore := time.Now().UTC().Add(-service.JobStaleAfter)
	err = migrations.InsertRunning(context.Background(), &models.AccountMigration{
		AccountID: f.accountID, SourceNodeID: sourceNodeID, DestNodeID: destNodeID}, staleBefore)
	require.ErrorIs(t, err, repo.ErrBackupRestoreInProgress)

	_, err = f.svc.Run(context.Background(), first, req)
	require.NoError(t, err)
	migration := &models.AccountMigration{AccountID: f.accountID, SourceNodeID: sourceNodeID, DestNodeID: destNodeID}
	require.NoError(t, migrations.InsertRunning(context.Background(), migration, staleBefore))
	_, err = f.svc.Start(context.Background(), req)
	require.ErrorIs(t, err, repo.ErrAccountMigrationInProgress)
}

func TestTenantRestoreService_RefusesUnreadableSnapshotBeforeTouchingTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	m := movedAccountFixture(t, otherRepositoryConfig)
	_, err := m.db.Exec(`UPDATE accounts SET status = 'active' WHERE id = $1`, m.accountID)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.db.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, m.accountID) })
	backups := service.NewBackupService(m.db, nil, nil, repo.NewBackupConfigRepo(m.db, schedulerTestKeyring()))
	svc := service.NewTenantRestoreService(m.db, backups, service.NewAccountService(m.db, nil, service.NewEventDispatcher()), nil)

	restore, err := svc.Start(context.Background(), selfRestore(m.catalogID))
	require.ErrorIs(t, err, service.ErrRestoreSnapshotUnreachable)
	assert.Nil(t, restore)
	var accountStatus string
	require.NoError(t, m.db.QueryRow(`SELECT status FROM accounts WHERE id = $1`, m.accountID).Scan(&accountStatus))
	assert.Equal(t, models.StatusActive, accountStatus)
}

func TestStaleJobSweeper_FailsOrphanedRestores(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	suspendFixtureAccount(t, f.db, f.accountID)
	var id uuid.UUID
	stale := time.Now().UTC().Add(-time.Hour)
	require.NoError(t, f.db.QueryRow(`INSERT INTO backup_restores (tenant_id, backup_id, snapshot_id, status, phase, started_at, heartbeat_at)
		VALUES ($1, $2, 'snap', 'running', 'restoring', $3, $3) RETURNING id`, f.accountID, f.catalogID, stale).Scan(&id))

	service.NewStaleJobSweeper(f.db, nil).SweepNow(context.Background())

	row, err := repo.NewBackupRestoreRepo(f.db).FindByID(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, models.BackupRestoreStatusFailed, row.Status)
	assert.Contains(t, row.Error, "interrupted")
	assert.True(t, row.LeftSuspended, "the dead run suspended the tenant and never resumed it")
}
