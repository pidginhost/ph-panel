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

// Intercept the RPC at the dialer seam while retaining the real status hook
// and its synchronous error collection. No server or network is needed.
func dbClusterAccountServiceWithPush(t *testing.T, dbConn *sql.DB, push func(context.Context, *agentv1.ChangeRequest) *agentv1.ChangeResult) *service.AccountService {
	t.Helper()
	pusher := service.NewApplyChangePusher(dbConn, quietLogger(), nil)
	pusher.WithDialer(func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		return agentclient.Dial(endpoint, agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(ctx context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				require.Equal(t, agentv1.ProvisioningService_ApplyChange_FullMethodName, method)
				result := push(ctx, req.(*agentv1.ChangeRequest))
				reply.(*agentv1.ChangeResult).Success = result.Success
				return nil
			})},
		})
	})
	hooks := service.NewAgentPushHooks(pusher, dbConn, nil, quietLogger())
	hooks.WithSpawn(func(fn func()) {
		t.Error("migration status pushes must finish before the run releases the account")
		fn()
	})
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)
	return service.NewAccountService(dbConn, nil, events)
}

func TestDbClusterMigrationService_ConfirmsAlreadySuspendedTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, accepted := range []bool{true, false} {
		name := "rejected"
		if accepted {
			name = "accepted"
		}
		t.Run(name, func(t *testing.T) {
			dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
			t.Cleanup(cleanup)
			suspendFixtureAccount(t, dbConn, accountID)

			var statuses []string
			accountSvc := dbClusterAccountServiceWithPush(t, dbConn, func(_ context.Context, req *agentv1.ChangeRequest) *agentv1.ChangeResult {
				statuses = append(statuses, req.GetTenant().GetStatus())
				return &agentv1.ChangeResult{Success: accepted}
			})
			dp := &fakeClusterDataPlane{onExport: func(string) {
				assert.Equal(t, []string{models.StatusSuspended}, statuses, "panel status alone does not prove the agent is suspended")
			}}
			svc := service.NewDbClusterMigrationService(dbConn, accountSvc, dp, dp, dp, dp, dp, nil)
			migration, err := svc.MigrateAccount(t.Context(), service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID})
			require.NotNil(t, migration)
			if accepted {
				require.NoError(t, err)
				assert.Equal(t, models.DbClusterMigrationStatusSuccess, migration.Status)
				assert.Len(t, dp.exported, 2)
			} else {
				require.ErrorIs(t, err, service.ErrAgentPush)
				assert.Equal(t, models.DbClusterMigrationStatusFailed, migration.Status)
				assert.Equal(t, models.DbClusterMigrationPhaseSuspending, migration.Phase)
				assert.Empty(t, dp.exported)
			}
			assert.Equal(t, []string{models.StatusSuspended}, statuses)
			account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			assert.Equal(t, models.StatusSuspended, account.Status)
			assertAccountUserStatus(t, dbConn, accountID, models.StatusSuspended)
			if !accepted {
				assert.Nil(t, account.DbClusterID)
			}
		})
	}
}

func TestDbClusterMigrationService_RetriesUnconfirmedResume(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	var statuses []string
	rejectResume := true
	accountSvc := dbClusterAccountServiceWithPush(t, dbConn, func(_ context.Context, req *agentv1.ChangeRequest) *agentv1.ChangeResult {
		status := req.GetTenant().GetStatus()
		statuses = append(statuses, status)
		return &agentv1.ChangeResult{Success: status != models.StatusActive || !rejectResume}
	})
	dp := &fakeClusterDataPlane{onExport: func(string) {
		assert.Equal(t, []string{models.StatusSuspended}, statuses)
	}}
	svc := service.NewDbClusterMigrationService(dbConn, accountSvc, dp, dp, dp, dp, dp, nil)
	input := service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID}
	first, err := svc.MigrateAccount(t.Context(), input)
	require.ErrorIs(t, err, service.ErrAgentPush)
	require.NotNil(t, first)
	assert.Equal(t, models.DbClusterMigrationStatusFailed, first.Status)
	assert.Equal(t, models.DbClusterMigrationPhaseResuming, first.Phase)
	assert.Contains(t, first.Error, "agent")
	account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account.DbClusterID)
	assert.Equal(t, clusterID, *account.DbClusterID, "a failed resume cannot roll back the pointer")

	rejectResume = false
	dp = &fakeClusterDataPlane{}
	svc = service.NewDbClusterMigrationService(dbConn, accountSvc, dp, dp, dp, dp, dp, nil)
	second, err := svc.MigrateAccount(t.Context(), input)
	require.NoError(t, err)
	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, models.DbClusterMigrationStatusSuccess, second.Status)
	assert.Empty(t, dp.exported, "after the pointer flip only finalisation may be retried")
	assert.Equal(t, []string{models.StatusSuspended, models.StatusActive, models.StatusActive}, statuses)
}

func TestDbClusterMigrationService_ConfirmsRollbackBeforeReleasingRun(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, rejectResume := range []bool{false, true} {
		name := "accepted"
		if rejectResume {
			name = "rejected"
		}
		t.Run(name, func(t *testing.T) {
			dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
			t.Cleanup(cleanup)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var statuses []string
			accountSvc := dbClusterAccountServiceWithPush(t, dbConn, func(pushCtx context.Context, req *agentv1.ChangeRequest) *agentv1.ChangeResult {
				status := req.GetTenant().GetStatus()
				statuses = append(statuses, status)
				assert.NoError(t, pushCtx.Err(), "rollback must outlive cancellation")
				var running bool
				require.NoError(t, dbConn.QueryRow(`SELECT status = 'running' FROM db_cluster_migrations WHERE account_id = $1`, accountID).Scan(&running))
				assert.True(t, running, "a retry must not overtake the rollback push")
				return &agentv1.ChangeResult{Success: status != models.StatusActive || !rejectResume}
			})
			dp := &fakeClusterDataPlane{exportErr: context.Canceled, onExport: func(string) { cancel() }}
			svc := service.NewDbClusterMigrationService(dbConn, accountSvc, dp, dp, dp, dp, dp, nil)
			migration, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{AccountID: accountID, TargetClusterID: clusterID})
			require.ErrorIs(t, err, context.Canceled)
			require.NotNil(t, migration)
			assert.Equal(t, models.DbClusterMigrationStatusFailed, migration.Status)
			assert.Equal(t, models.DbClusterMigrationPhaseExporting, migration.Phase)
			assert.Equal(t, []string{models.StatusSuspended, models.StatusActive}, statuses)
			if rejectResume {
				assert.ErrorIs(t, err, service.ErrAgentPush)
				assert.Contains(t, migration.Error, "rollback")
			} else {
				assert.False(t, errors.Is(err, service.ErrAgentPush))
			}
		})
	}
}
