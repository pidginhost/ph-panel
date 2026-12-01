package service_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

func migrationPushEvents(t *testing.T, dbConn *sql.DB, push func(context.Context, string, *agentv1.ChangeRequest) bool) *service.EventDispatcher {
	t.Helper()
	pusher := service.NewApplyChangePusher(dbConn, quietLogger(), nil)
	pusher.WithDialer(func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		return agentclient.Dial(endpoint, agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				require.Equal(t, agentv1.ProvisioningService_ApplyChange_FullMethodName, method)
				reply.(*agentv1.ChangeResult).Success = push(ctx, endpoint, req.(*agentv1.ChangeRequest))
				return nil
			})},
		})
	})
	hooks := service.NewAgentPushHooks(pusher, dbConn, nil, quietLogger())
	hooks.WithSpawn(func(fn func()) {
		t.Error("migration must await agent updates before releasing its claim")
		fn()
	})
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)
	return events
}

func TestTenantMigrationService_ConfirmsAgentUpdates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tt := range []struct {
		name                     string
		suspended, cancelRestore bool
		reject                   string
		phase, node, status      string
		want                     []string
	}{
		{name: "success", phase: models.AccountMigrationPhaseCompleted, node: "destination", status: models.StatusActive,
			want: []string{"source:suspended", "destination:active", "source:delete"}},
		{name: "already suspended", suspended: true, phase: models.AccountMigrationPhaseCompleted, node: "destination", status: models.StatusSuspended,
			want: []string{"source:suspended", "source:delete"}},
		{name: "suspended agent rejects", suspended: true, reject: "source:suspended", phase: models.AccountMigrationPhaseSuspending, node: "source", status: models.StatusSuspended,
			want: []string{"source:suspended"}},
		{name: "activation rejected", reject: "destination:active", phase: models.AccountMigrationPhaseActivatingDestination, node: "source", status: models.StatusActive,
			want: []string{"source:suspended", "destination:active", "destination:suspended", "source:active", "destination:delete"}},
		{name: "source delete rejected", reject: "source:delete", phase: models.AccountMigrationPhaseDeprovisioningSource, node: "destination", status: models.StatusActive,
			want: []string{"source:suspended", "destination:active", "source:delete"}},
		{name: "cancelled restore", cancelRestore: true, phase: models.AccountMigrationPhaseRestoringDestination, node: "source", status: models.StatusActive,
			want: []string{"source:suspended", "source:active", "destination:delete"}},
		{name: "rollback delete rejected", cancelRestore: true, reject: "destination:delete", phase: models.AccountMigrationPhaseRestoringDestination, node: "source", status: models.StatusActive,
			want: []string{"source:suspended", "source:active", "destination:delete"}},
		{name: "rollback activation rejected", cancelRestore: true, reject: "source:active", phase: models.AccountMigrationPhaseRestoringDestination, node: "source", status: models.StatusActive,
			want: []string{"source:suspended", "source:active", "destination:delete"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dbConn, accountID, sourceID, destID, cleanup := tenantMigrationFixture(t)
			t.Cleanup(cleanup)
			if tt.suspended {
				suspendFixtureAccount(t, dbConn, accountID)
			}
			source, err := repo.NewNodeRepo(dbConn).FindByID(t.Context(), sourceID)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var updates []string
			events := migrationPushEvents(t, dbConn, func(pushCtx context.Context, endpoint string, req *agentv1.ChangeRequest) bool {
				assert.NoError(t, pushCtx.Err(), "compensation must outlive cancellation")
				var running bool
				require.NoError(t, dbConn.QueryRow(`SELECT status = 'running' FROM account_migrations WHERE account_id = $1`, accountID).Scan(&running))
				assert.True(t, running, "a retry must not overtake agent updates")
				node := "destination"
				if endpoint == source.AgentURL {
					node = "source"
				}
				action := req.GetTenant().GetStatus()
				if req.Type == agentv1.ChangeType_DELETE {
					action = "delete"
				}
				update := node + ":" + action
				updates = append(updates, update)
				return update != tt.reject
			})
			backupID := uuid.New()
			insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceID)
			backups := &fakeMigrationBackup{backup: &models.Backup{ID: backupID, Status: models.BackupStatusSuccess}}
			backups.restoreHook = func(context.Context) error {
				assert.Equal(t, []string{"source:suspended"}, updates, "source must confirm suspension before data is copied")
				if tt.cancelRestore {
					cancel()
					return context.Canceled
				}
				return nil
			}
			svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, &fakeMigrationNodePush{}, nil, events, nil)
			migration, err := svc.MigrateAccount(ctx, service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID})
			require.NotNil(t, migration)
			if tt.reject != "" {
				assert.ErrorIs(t, err, service.ErrAgentPush)
			}
			if tt.cancelRestore {
				assert.ErrorIs(t, err, context.Canceled)
			}
			if tt.reject == "" && !tt.cancelRestore {
				require.NoError(t, err)
				assert.Equal(t, models.AccountMigrationStatusSuccess, migration.Status)
			} else {
				require.Error(t, err)
				assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
				if tt.cancelRestore && tt.reject != "" {
					assert.Contains(t, migration.Error, "rollback")
				}
			}
			assert.Equal(t, tt.phase, migration.Phase)
			assert.Equal(t, tt.want, updates)
			if tt.reject == "source:suspended" {
				assert.Empty(t, backups.backupCalls)
			}
			account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			expectedNode := sourceID
			if tt.node == "destination" {
				expectedNode = destID
			}
			require.NotNil(t, account.NodeID)
			assert.Equal(t, expectedNode, *account.NodeID)
			assert.Equal(t, tt.status, account.Status)
		})
	}
}

func TestTenantMigrationService_DoesNotRunAnExpiredClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, _, destID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	backups := &fakeMigrationBackup{}
	svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, &fakeMigrationNodePush{}, nil, nil, nil)
	input := service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID}
	old, err := svc.Start(t.Context(), input)
	require.NoError(t, err)
	_, err = dbConn.Exec(`UPDATE account_migrations SET heartbeat_at = NOW() - INTERVAL '1 hour' WHERE id = $1`, old.ID)
	require.NoError(t, err)
	next, err := svc.Start(t.Context(), input)
	require.NoError(t, err)
	_, err = svc.Run(t.Context(), old)
	require.ErrorIs(t, err, repo.ErrJobNotRunning)
	assert.Empty(t, backups.backupCalls)
	account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	assert.Equal(t, models.StatusActive, account.Status)
	row, err := repo.NewAccountMigrationRepo(dbConn).FindByID(t.Context(), next.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AccountMigrationStatusRunning, row.Status)
	oldRow, err := repo.NewAccountMigrationRepo(dbConn).FindByID(t.Context(), old.ID)
	require.NoError(t, err)
	assert.Equal(t, repo.StaleJobError, oldRow.Error, "a late run must preserve the sweeper's diagnosis")
}

func TestTenantMigrationService_DoesNotRollbackALostClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceID, destID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceID)
	backups := &fakeMigrationBackup{backup: &models.Backup{ID: backupID, Status: models.BackupStatusSuccess}}
	events := service.NewEventDispatcher()
	deletes := recordTenantDeletes(events)
	backups.restoreHook = func(context.Context) error {
		_, err := dbConn.Exec(`UPDATE account_migrations SET status = 'failed', error = $2, finished_at = NOW() WHERE account_id = $1`, accountID, repo.StaleJobError)
		require.NoError(t, err)
		return errors.New("restore interrupted after lease loss")
	}
	svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, &fakeMigrationNodePush{}, nil, events, nil)
	migration, err := svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID})
	require.ErrorIs(t, err, repo.ErrJobNotRunning)
	require.NotNil(t, migration)
	assert.Equal(t, repo.StaleJobError, migration.Error)
	assert.Empty(t, *deletes, "a successor may now own the destination")
	account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account.NodeID)
	assert.Equal(t, destID, *account.NodeID)
	assert.Equal(t, models.StatusSuspended, account.Status)
}

func TestTenantMigrationService_CancelledBeforeRunReleasesClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, _, destID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	backups := &fakeMigrationBackup{}
	svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, &fakeMigrationNodePush{}, nil, nil, nil)
	migration, err := svc.Start(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = svc.Run(ctx, migration)
	require.ErrorIs(t, err, context.Canceled)
	row, err := repo.NewAccountMigrationRepo(dbConn).FindByID(t.Context(), migration.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AccountMigrationStatusFailed, row.Status)
	assert.NotNil(t, row.FinishedAt)
	assert.Empty(t, backups.backupCalls)
	account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	assert.Equal(t, models.StatusActive, account.Status)
}
