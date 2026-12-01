package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
)

func TestTenantMigrationService_ReplaysOnlyMovedAccountOnDestination(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceID, destID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	unrelatedID := seedAccountOnNode(t, destID)
	dest, err := repo.NewNodeRepo(dbConn).FindByID(t.Context(), destID)
	require.NoError(t, err)
	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceID)
	var tenantCreates, domainCreates, unrelatedPushes int
	sourceDeleted := false
	events := migrationPushEvents(t, dbConn, func(_ context.Context, endpoint string, req *agentv1.ChangeRequest) bool {
		if req.TenantId == unrelatedID.String() {
			unrelatedPushes++
			return false
		}
		assert.Equal(t, accountID.String(), req.TenantId)
		if req.Type == agentv1.ChangeType_CREATE {
			assert.Equal(t, dest.AgentURL, endpoint, "replay must follow the moved account pointer")
			if req.GetTenant() != nil {
				tenantCreates++
				assert.Equal(t, models.StatusSuspended, req.GetTenant().Status)
			}
			if req.GetDomain() != nil {
				domainCreates++
			}
		}
		if req.Type == agentv1.ChangeType_DELETE {
			assert.NotEqual(t, dest.AgentURL, endpoint)
			sourceDeleted = true
		}
		return true
	})
	records, zoneID := seedMigrationDNS(t, dbConn, events, accountID, sourceID, destID)
	before, err := records.ListByZone(t.Context(), zoneID)
	require.NoError(t, err)
	backups := &fakeMigrationBackup{
		backup: &models.Backup{ID: backupID, Status: models.BackupStatusSuccess},
		restoreHook: func(ctx context.Context) error {
			assert.Positive(t, tenantCreates)
			assert.Equal(t, 1, domainCreates, "dependent resources must precede restore")
			current, err := records.ListByZone(ctx, zoneID)
			require.NoError(t, err)
			assert.ElementsMatch(t, before, current, "DNS must not cut over during provisioning")
			return nil
		},
	}
	moves := recordNodeMoves(events, accountID)
	events.On(service.EventAccountNodeChanged, func(context.Context, service.Event) {
		assert.True(t, sourceDeleted, "DNS cutover must follow source deletion")
	})
	push := service.NewNodePushService(dbConn, schedulerTestKeyring(), events)
	svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, push, nil, events, nil)
	ctx, pushed := service.SynchronousAgentPushes(t.Context())
	migration, err := svc.MigrateAccount(ctx, service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID})
	require.NoError(t, err)
	require.NoError(t, pushed())
	assert.Equal(t, models.AccountMigrationStatusSuccess, migration.Status)
	assert.Zero(t, unrelatedPushes, "an unrelated tenant's rejection must not fail the move")
	assert.Equal(t, []nodeMove{{from: sourceID, to: destID}}, moves())
	after, err := records.ListByZone(t.Context(), zoneID)
	require.NoError(t, err)
	require.NotEmpty(t, after)
	for _, record := range after {
		if record.Type == "A" {
			assert.Equal(t, dest.IPAddress, record.Content)
		}
	}
}
