package service_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// dedicatedMigrationFixture puts the migration fixture's account on a
// dedicated-IP plan holding srcAddr on the source node. destPool fills the
// destination node's pool.
func dedicatedMigrationFixture(t *testing.T, srcAddr string, destPool ...string) (*sql.DB, uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	ips := repo.NewNodeIPRepo(dbConn)
	add := func(nodeID uuid.UUID, addr string) {
		a, err := ips.Add(t.Context(), nodeID, addr, "")
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = dbConn.Exec(`DELETE FROM node_ip_addresses WHERE id=$1`, a.ID) })
	}
	add(sourceNodeID, srcAddr)
	for _, addr := range destPool {
		add(destNodeID, addr)
	}
	plan := &models.Plan{Name: "Dedicated " + uuid.NewString()[:8], DedicatedIP: true}
	require.NoError(t, repo.NewPlanRepo(dbConn).Create(t.Context(), plan))
	t.Cleanup(func() { _, _ = dbConn.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID) })
	_, _, _, err := service.NewAccountService(dbConn, nil, service.NewEventDispatcher()).
		ChangeAccountPlan(t.Context(), accountID, plan.ID)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = dbConn.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, accountID) })
	return dbConn, accountID, sourceNodeID, destNodeID
}

func heldBy(t *testing.T, db *sql.DB, accountID uuid.UUID) []string {
	t.Helper()
	list, err := repo.NewNodeIPRepo(db).ForAccount(t.Context(), accountID, false)
	require.NoError(t, err)
	out := []string{}
	for _, a := range list {
		out = append(out, a.Address)
	}
	return out
}

func newDedicatedMigrationService(dbConn *sql.DB, backups *fakeMigrationBackup, events *service.EventDispatcher) *service.TenantMigrationService {
	return service.NewTenantMigrationService(dbConn,
		repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
		backups, &fakeMigrationNodePush{},
		service.NewAccountService(dbConn, nil, events), events, nil)
}

func TestTenantMigrationRefusesDestinationWithoutFreeDedicatedIP(t *testing.T) {
	dbConn, accountID, _, destNodeID := dedicatedMigrationFixture(t, "192.0.2.221")
	backups := &fakeMigrationBackup{}
	_, err := newDedicatedMigrationService(dbConn, backups, service.NewEventDispatcher()).
		Start(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.ErrorIs(t, err, service.ErrNoDedicatedIPAvailable)
	require.Empty(t, backups.backupCalls)
	require.Equal(t, []string{"192.0.2.221"}, heldBy(t, dbConn, accountID))
}

func TestTenantMigrationMovesDedicatedIP(t *testing.T) {
	dbConn, accountID, sourceNodeID, destNodeID := dedicatedMigrationFixture(t, "192.0.2.222", "192.0.2.223")
	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
	backups := &fakeMigrationBackup{backup: &models.Backup{ID: backupID, TenantID: accountID, NodeID: sourceNodeID,
		RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess}}
	_, err := newDedicatedMigrationService(dbConn, backups, service.NewEventDispatcher()).
		MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.NoError(t, err)
	require.Equal(t, []string{"192.0.2.223"}, heldBy(t, dbConn, accountID))
}

func TestTenantMigrationRollbackReturnsDedicatedIP(t *testing.T) {
	dbConn, accountID, sourceNodeID, destNodeID := dedicatedMigrationFixture(t, "192.0.2.224", "192.0.2.225")
	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
	var duringRestore []string
	backups := &fakeMigrationBackup{
		backup: &models.Backup{ID: backupID, TenantID: accountID, NodeID: sourceNodeID,
			RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess},
		restoreHook: func(context.Context) error {
			duringRestore = heldBy(t, dbConn, accountID)
			return errors.New("restore repo unavailable")
		},
	}
	events := service.NewEventDispatcher()
	var addrEvents int
	events.On(service.EventAccountAddressChanged, func(context.Context, service.Event) { addrEvents++ })
	_, err := newDedicatedMigrationService(dbConn, backups, events).
		MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.Error(t, err)
	require.Equal(t, []string{"192.0.2.225"}, duringRestore)
	require.Equal(t, []string{"192.0.2.224"}, heldBy(t, dbConn, accountID), "the account gets its source address back")
	require.Zero(t, addrEvents, "the source still serves the address it had")
}

func TestTenantMigrationRollbackRepublishesLostDedicatedIP(t *testing.T) {
	dbConn, accountID, sourceNodeID, destNodeID := dedicatedMigrationFixture(t, "192.0.2.226", "192.0.2.227")
	other := seedBandwidthAccountOnNode(t, dbConn, sourceNodeID, 0, nil)
	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
	backups := &fakeMigrationBackup{
		backup: &models.Backup{ID: backupID, TenantID: accountID, NodeID: sourceNodeID,
			RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess},
		restoreHook: func(context.Context) error {
			// Another account takes the address while this one is away.
			_, err := dbConn.Exec(`UPDATE node_ip_addresses SET account_id=$1 WHERE address='192.0.2.226'`, other)
			require.NoError(t, err)
			return errors.New("restore repo unavailable")
		},
	}
	events := service.NewEventDispatcher()
	var updates, addrEvents int
	events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) {
		if e.AccountID == accountID && e.Account.Status == models.StatusActive {
			require.Equal(t, 1, updates, "withdraw the lost address before reactivating the source")
		}
	})
	events.On(service.EventAccountUpdated, func(_ context.Context, e service.Event) {
		if e.AccountID == accountID {
			require.Equal(t, models.StatusSuspended, e.Account.Status)
			updates++
		}
	})
	events.On(service.EventAccountAddressChanged, func(_ context.Context, e service.Event) {
		require.Equal(t, sourceNodeID, *e.NodeID)
		addrEvents++
	})
	_, err := newDedicatedMigrationService(dbConn, backups, events).
		MigrateAccount(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.Error(t, err)
	require.Empty(t, heldBy(t, dbConn, accountID), "the account falls back to the shared address")
	require.Equal(t, 1, addrEvents)
	require.Equal(t, 1, updates, "the source agent learns the account lost its address")
}

func TestDedicatedMigrationRechecksFreeIPv4(t *testing.T) {
	for _, duringBackup := range []bool{false, true} {
		name := "before run"
		if duringBackup {
			name = "during backup"
		}
		t.Run(name, func(t *testing.T) {
			db, id, src, dst := dedicatedMigrationFixture(t, "192.0.2.228", "192.0.2.229")
			backupID := uuid.New()
			insertMigrationBackupRow(t, db, backupID, id, src)
			backups := &fakeMigrationBackup{backup: &models.Backup{ID: backupID, TenantID: id, NodeID: src, RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess}}
			events := service.NewEventDispatcher()
			svc := newDedicatedMigrationService(db, backups, events)
			m, err := svc.Start(t.Context(), service.TenantMigrationInput{AccountID: id, ToNodeID: dst})
			require.NoError(t, err)
			exhaust := func() {
				_, err := db.Exec("DELETE FROM node_ip_addresses WHERE node_id=$1", dst)
				require.NoError(t, err)
			}
			if duringBackup {
				events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) {
					if e.AccountID == id && e.Account.Status == models.StatusSuspended {
						exhaust()
					}
				})
			} else {
				exhaust()
			}
			row, err := svc.Run(t.Context(), m)
			require.ErrorIs(t, err, service.ErrNoDedicatedIPAvailable)
			require.Equal(t, models.AccountMigrationStatusFailed, row.Status)
			require.Equal(t, duringBackup, len(backups.backupCalls) == 1)
			require.Empty(t, backups.restoreCalls)
			require.Equal(t, []string{"192.0.2.228"}, heldBy(t, db, id))
		})
	}
}
