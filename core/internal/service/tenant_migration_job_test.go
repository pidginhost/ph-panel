package service_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

type tenantDeleteEvent struct {
	nodeID     uuid.UUID
	hasAccount bool
}

func recordTenantDeletes(events *service.EventDispatcher) *[]tenantDeleteEvent {
	var got []tenantDeleteEvent
	events.On(service.EventTenantDeleted, func(_ context.Context, e service.Event) {
		d := tenantDeleteEvent{hasAccount: e.Account != nil}
		if e.NodeID != nil {
			d.nodeID = *e.NodeID
		}
		got = append(got, d)
	})
	return &got
}

func TestTenantMigrationService_CancelledMidRestoreRollsBackAndReactivates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backups := &fakeMigrationBackup{
		backup: &models.Backup{ID: backupID, TenantID: accountID, NodeID: sourceNodeID,
			RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess},
		// The request that started the migration goes away (a proxy
		// timeout or a closed tab) while the destination restore runs.
		restoreHook: func(restoreCtx context.Context) error {
			cancel()
			<-restoreCtx.Done()
			return restoreCtx.Err()
		},
	}
	events := service.NewEventDispatcher()
	deletes := recordTenantDeletes(events)
	svc := service.NewTenantMigrationService(dbConn,
		repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
		backups,
		&fakeMigrationNodePush{},
		service.NewAccountService(dbConn, nil, events),
		events,
		nil,
	)

	migration, err := svc.MigrateAccount(ctx, service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.Error(t, err)
	require.NotNil(t, migration)

	row, err := repo.NewAccountMigrationRepo(dbConn).FindByID(context.Background(), migration.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AccountMigrationStatusFailed, row.Status, "the migration row must not stay running")
	assert.Equal(t, models.AccountMigrationPhaseRestoringDestination, row.Phase)
	assert.NotNil(t, row.FinishedAt)

	account, err := repo.NewAccountRepo(dbConn).FindByID(context.Background(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account.NodeID)
	assert.Equal(t, sourceNodeID, *account.NodeID, "the panel pointer must go back to the source")
	assert.Equal(t, models.StatusActive, account.Status)
	user, err := repo.NewUserRepo(dbConn).FindByID(context.Background(), account.UserID)
	require.NoError(t, err)
	assert.Equal(t, models.StatusActive, user.Status, "the tenant must be able to log in again")

	assert.Equal(t, []tenantDeleteEvent{{nodeID: destNodeID, hasAccount: true}}, *deletes,
		"the half-restored destination copy must be removed, and the agent hook drops events without an account")
}

func TestTenantMigrationService_RefusesSecondMigrationOfTheSameAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	_, err := dbConn.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id, status, phase)
		VALUES ($1, $2, $3, 'running', 'backing_up')`, accountID, sourceNodeID, destNodeID)
	require.NoError(t, err)

	backups := &fakeMigrationBackup{}
	events := service.NewEventDispatcher()
	svc := service.NewTenantMigrationService(dbConn,
		repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
		backups,
		&fakeMigrationNodePush{},
		service.NewAccountService(dbConn, nil, events),
		events,
		nil,
	)

	migration, err := svc.MigrateAccount(context.Background(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.ErrorIs(t, err, repo.ErrAccountMigrationInProgress)
	assert.Nil(t, migration)
	assert.Empty(t, backups.backupCalls, "a refused migration must not touch the tenant")

	var running int
	require.NoError(t, dbConn.QueryRow(`SELECT COUNT(*) FROM account_migrations WHERE account_id = $1 AND status = 'running'`,
		accountID).Scan(&running))
	assert.Equal(t, 1, running)
	account, err := repo.NewAccountRepo(dbConn).FindByID(context.Background(), accountID)
	require.NoError(t, err)
	assert.Equal(t, models.StatusActive, account.Status)
}

func TestTenantMigrationService_AbortsWhenSuspendDoesNotReachAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	pusher := service.NewApplyChangePusher(dbConn, quietLogger(), nil)
	pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		return nil, assert.AnError
	})
	hooks := service.NewAgentPushHooks(pusher, dbConn, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	backups := &fakeMigrationBackup{}
	svc := service.NewTenantMigrationService(dbConn,
		repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
		backups,
		&fakeMigrationNodePush{},
		service.NewAccountService(dbConn, nil, events),
		events,
		nil,
	)

	migration, err := svc.MigrateAccount(context.Background(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	wg.Wait()
	require.ErrorIs(t, err, service.ErrAgentPush)
	require.NotNil(t, migration)
	assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
	assert.Equal(t, models.AccountMigrationPhaseSuspending, migration.Phase)
	assert.Empty(t, backups.backupCalls, "a snapshot taken while the site still serves writes loses them")

	account, err := repo.NewAccountRepo(dbConn).FindByID(context.Background(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account.NodeID)
	assert.Equal(t, sourceNodeID, *account.NodeID)
	assert.Equal(t, models.StatusActive, account.Status)
}

func TestStaleJobSweeper_FailsOrphanedAccountMigrations(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	stale := time.Now().UTC().Add(-time.Hour)
	var id uuid.UUID
	require.NoError(t, dbConn.QueryRow(`INSERT INTO account_migrations
		(account_id, source_node_id, dest_node_id, status, phase, started_at, heartbeat_at)
		VALUES ($1, $2, $3, 'running', 'restoring_destination', $4, $4) RETURNING id`,
		accountID, sourceNodeID, destNodeID, stale).Scan(&id))

	service.NewStaleJobSweeper(dbConn, nil).SweepNow(context.Background())

	row, err := repo.NewAccountMigrationRepo(dbConn).FindByID(context.Background(), id)
	require.NoError(t, err)
	assert.Equal(t, models.AccountMigrationStatusFailed, row.Status)
	assert.Equal(t, models.AccountMigrationPhaseRestoringDestination, row.Phase, "the operator needs the phase it stopped in")
	assert.Contains(t, row.Error, "interrupted")
}
