package service_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// A failed pointer write must retain the destination, including after an
// activation was accepted by the agent but later bookkeeping failed.
func TestTenantMigrationService_RollbackPointerFailureRetainsSuspendedCopies(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, phase := range []string{
		models.AccountMigrationPhaseProvisioningDestination,
		models.AccountMigrationPhaseRestoringDestination,
		models.AccountMigrationPhaseActivatingDestination,
		models.AccountMigrationPhaseDeprovisioningSource,
	} {
		t.Run(phase, func(t *testing.T) {
			dbConn, accountID, sourceID, destID, cleanup := tenantMigrationFixture(t)
			t.Cleanup(cleanup)
			source, err := repo.NewNodeRepo(dbConn).FindByID(t.Context(), sourceID)
			require.NoError(t, err)
			backupID := uuid.New()
			insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceID)
			backups := &fakeMigrationBackup{backup: &models.Backup{ID: backupID, Status: models.BackupStatusSuccess}}
			push := &fakeMigrationNodePush{}
			if phase == models.AccountMigrationPhaseRestoringDestination {
				backups.restoreErr = errors.New("injected restore failure")
			}
			if phase == models.AccountMigrationPhaseProvisioningDestination || phase == models.AccountMigrationPhaseDeprovisioningSource {
				failMigrationWrite(t, dbConn, "account_migrations", fmt.Sprintf("NEW.account_id = '%s' AND NEW.phase = '%s' AND NEW.status = 'running'", accountID, phase))
			}
			failMigrationWrite(t, dbConn, "accounts", fmt.Sprintf("NEW.id = '%s' AND OLD.node_id = '%s' AND NEW.node_id = '%s'", accountID, destID, sourceID))

			states := map[string]string{"source": models.StatusActive, "destination": models.StatusSuspended}
			var destinationStatuses []string
			var deletes []string
			events := migrationPushEvents(t, dbConn, func(ctx context.Context, endpoint string, req *agentv1.ChangeRequest) bool {
				assert.NoError(t, ctx.Err())
				node := "destination"
				if endpoint == source.AgentURL {
					node = "source"
				}
				if req.Type == agentv1.ChangeType_DELETE {
					deletes = append(deletes, node)
					return true
				}
				states[node] = req.GetTenant().Status
				if node == "destination" {
					destinationStatuses = append(destinationStatuses, req.GetTenant().Status)
				}
				// An unsuccessful response does not prove activation was
				// unapplied. Model the agent having already accepted it.
				return phase != models.AccountMigrationPhaseActivatingDestination || node != "destination" || req.GetTenant().Status != models.StatusActive
			})
			svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, push, nil, events, nil)
			migration, err := svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID})
			require.ErrorContains(t, err, "restore source pointer")
			require.NotNil(t, migration)
			assert.Equal(t, phase, migration.Phase)
			assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
			assert.Empty(t, deletes, "neither copy may be deleted when the source pointer cannot be restored")
			assert.Equal(t, map[string]string{"source": models.StatusSuspended, "destination": models.StatusSuspended}, states)
			if phase == models.AccountMigrationPhaseActivatingDestination || phase == models.AccountMigrationPhaseDeprovisioningSource {
				assert.Equal(t, []string{models.StatusActive, models.StatusSuspended}, destinationStatuses)
			}
			if phase == models.AccountMigrationPhaseProvisioningDestination {
				assert.Empty(t, push.calls, "the pointer moved, but provisioning never started")
			}
			account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.NotNil(t, account.NodeID)
			assert.Equal(t, destID, *account.NodeID)
			assert.Equal(t, models.StatusSuspended, account.Status)
			user, err := repo.NewUserRepo(dbConn).FindByID(t.Context(), account.UserID)
			require.NoError(t, err)
			assert.Equal(t, models.StatusSuspended, user.Status)
		})
	}
}

func TestTenantMigrationService_RollbackStopsIfDestinationCannotBeSuspended(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceID, destID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	source, err := repo.NewNodeRepo(dbConn).FindByID(t.Context(), sourceID)
	require.NoError(t, err)
	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceID)
	backups := &fakeMigrationBackup{backup: &models.Backup{ID: backupID, Status: models.BackupStatusSuccess}}
	var updates []string
	events := migrationPushEvents(t, dbConn, func(_ context.Context, endpoint string, req *agentv1.ChangeRequest) bool {
		node := "destination"
		if endpoint == source.AgentURL {
			node = "source"
		}
		action := req.GetTenant().Status
		if req.Type == agentv1.ChangeType_DELETE {
			action = "delete"
		}
		updates = append(updates, node+":"+action)
		return node != "destination"
	})
	svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, &fakeMigrationNodePush{}, nil, events, nil)
	migration, err := svc.MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID})
	require.ErrorIs(t, err, service.ErrAgentPush)
	require.ErrorContains(t, err, "suspend destination")
	require.NotNil(t, migration)
	assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
	assert.Equal(t, []string{"source:suspended", "destination:active", "destination:suspended"}, updates)
	account, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account.NodeID)
	assert.Equal(t, destID, *account.NodeID, "do not reactivate the source while the destination may still serve writes")
}

func TestTenantMigrationService_CancelledRollbackRecoversSourceBeforeCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceID, destID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	source, err := repo.NewNodeRepo(dbConn).FindByID(t.Context(), sourceID)
	require.NoError(t, err)
	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceID)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	backups := &fakeMigrationBackup{
		backup: &models.Backup{ID: backupID, Status: models.BackupStatusSuccess},
		restoreHook: func(context.Context) error {
			cancel()
			return context.Canceled
		},
	}
	sourceActive := false
	deleteSeen := false
	events := migrationPushEvents(t, dbConn, func(pushCtx context.Context, endpoint string, req *agentv1.ChangeRequest) bool {
		assert.NoError(t, pushCtx.Err(), "rollback must outlive job cancellation")
		if endpoint == source.AgentURL {
			sourceActive = req.GetTenant().Status == models.StatusActive
		}
		if req.Type == agentv1.ChangeType_DELETE {
			deleteSeen = true
			assert.NotEqual(t, source.AgentURL, endpoint)
			assert.True(t, sourceActive, "destination cleanup must not consume the shutdown drain before source recovery")
			account, err := repo.NewAccountRepo(dbConn).FindByID(pushCtx, accountID)
			require.NoError(t, err)
			require.NotNil(t, account.NodeID)
			assert.Equal(t, sourceID, *account.NodeID)
			assert.Equal(t, models.StatusActive, account.Status)
			user, err := repo.NewUserRepo(dbConn).FindByID(pushCtx, account.UserID)
			require.NoError(t, err)
			assert.Equal(t, models.StatusActive, user.Status)
			return false
		}
		return true
	})
	svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, &fakeMigrationNodePush{}, nil, events, nil)
	migration, err := svc.MigrateAccount(ctx, service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID})
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, service.ErrAgentPush)
	require.NotNil(t, migration)
	assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
	assert.True(t, deleteSeen)
}

func failMigrationWrite(t *testing.T, db *sql.DB, table, condition string) {
	t.Helper()
	name := "fail_migration_" + uuid.NewString()[:8]
	_, err := db.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN IF %s THEN RAISE EXCEPTION 'injected migration write failure'; END IF;
	RETURN NEW; END $$`, name, condition))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(fmt.Sprintf(`DROP FUNCTION %s() CASCADE`, name))
		require.NoError(t, err)
	})
	_, err = db.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE ON %s FOR EACH ROW EXECUTE FUNCTION %s()`, name, table, name))
	require.NoError(t, err)
}
