package service_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/pidginhost/ph-panel/core"
	"github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type fakeMigrationBackup struct {
	backupCalls  []uuid.UUID
	restoreCalls []restoreCall
	backup       *models.Backup
	backupErr    error
	restoreErr   error
	// restoreHook, when set, replaces restoreErr so a test can act on the
	// context the migration passed down, e.g. cancel it mid-restore.
	restoreHook func(ctx context.Context) error
}

type restoreCall struct {
	catalogID uuid.UUID
	nodeID    uuid.UUID
}

func (f *fakeMigrationBackup) RunBackupForAccount(_ context.Context, accountID uuid.UUID, retention string) (*models.Backup, error) {
	f.backupCalls = append(f.backupCalls, accountID)
	if f.backupErr != nil {
		return nil, f.backupErr
	}
	if f.backup != nil {
		return f.backup, nil
	}
	return &models.Backup{
		ID:             uuid.New(),
		TenantID:       accountID,
		RetentionClass: retention,
		Status:         models.BackupStatusSuccess,
	}, nil
}

func (f *fakeMigrationBackup) RunRestoreToNode(ctx context.Context, catalogID, nodeID uuid.UUID) error {
	f.restoreCalls = append(f.restoreCalls, restoreCall{catalogID: catalogID, nodeID: nodeID})
	if f.restoreHook != nil {
		return f.restoreHook(ctx)
	}
	return f.restoreErr
}

type fakeMigrationNodePush struct {
	calls []uuid.UUID
	err   error
}

// PushAccountState records the account a migration provisions on its
// destination. A migration pushes only the moved account, never the
// destination node's other tenants.
func (f *fakeMigrationNodePush) PushAccountState(_ context.Context, accountID uuid.UUID) error {
	f.calls = append(f.calls, accountID)
	return f.err
}

func TestTenantMigrationService_MigrateAccountMovesViaBackupRestore(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
	backups := &fakeMigrationBackup{backup: &models.Backup{
		ID:             backupID,
		TenantID:       accountID,
		NodeID:         sourceNodeID,
		RetentionClass: models.BackupRetentionDaily,
		Status:         models.BackupStatusSuccess,
	}}
	nodePush := &fakeMigrationNodePush{}
	events := service.NewEventDispatcher()
	var tenantDeletes []uuid.UUID
	events.On(service.EventTenantDeleted, func(_ context.Context, e service.Event) {
		if e.NodeID != nil {
			tenantDeletes = append(tenantDeletes, *e.NodeID)
		}
	})

	svc := service.NewTenantMigrationService(dbConn,
		repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
		backups,
		nodePush,
		service.NewAccountService(dbConn, nil, events),
		events,
		nil,
	)

	migration, err := svc.MigrateAccount(ctx, service.TenantMigrationInput{
		AccountID: accountID,
		ToNodeID:  destNodeID,
	})
	require.NoError(t, err)
	require.NotNil(t, migration)
	assert.Equal(t, models.AccountMigrationStatusSuccess, migration.Status)
	assert.Equal(t, models.AccountMigrationPhaseCompleted, migration.Phase)
	require.NotNil(t, migration.BackupID)
	assert.Equal(t, backupID, *migration.BackupID)

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account)
	require.NotNil(t, account.NodeID)
	assert.Equal(t, destNodeID, *account.NodeID)
	assert.Equal(t, models.StatusActive, account.Status)

	user, err := repo.NewUserRepo(dbConn).FindByID(ctx, account.UserID)
	require.NoError(t, err)
	require.NotNil(t, user)
	assert.Equal(t, models.StatusActive, user.Status)

	assert.Equal(t, []uuid.UUID{accountID}, backups.backupCalls)
	assert.Equal(t, []restoreCall{{catalogID: backupID, nodeID: destNodeID}}, backups.restoreCalls)
	assert.Equal(t, []uuid.UUID{accountID}, nodePush.calls, "only the moved account is pushed to the destination")
	assert.Equal(t, []uuid.UUID{sourceNodeID}, tenantDeletes)

	row, err := repo.NewAccountMigrationRepo(dbConn).FindByID(ctx, migration.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AccountMigrationStatusSuccess, row.Status)
	assert.Equal(t, destNodeID, row.DestNodeID)
}

func TestTenantMigrationService_RejectsIncompatibleBackupConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	configs := repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring())
	require.NoError(t, configs.Upsert(ctx, &models.BackupConfig{
		NodeID:         destNodeID,
		Enabled:        true,
		S3Endpoint:     "https://s3.other",
		S3Bucket:       "other-bucket",
		S3Region:       "eu-test-2",
		RepoURL:        "s3:s3.other/other-bucket/backups",
		RepoPassphrase: "different-passphrase",
	}))

	backups := &fakeMigrationBackup{}
	svc := service.NewTenantMigrationService(dbConn,
		configs,
		backups,
		&fakeMigrationNodePush{},
		service.NewAccountService(dbConn, nil, service.NewEventDispatcher()),
		service.NewEventDispatcher(),
		nil,
	)

	migration, err := svc.MigrateAccount(ctx, service.TenantMigrationInput{
		AccountID: accountID,
		ToNodeID:  destNodeID,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "backup repository")
	require.NotNil(t, migration)
	assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
	assert.Empty(t, backups.backupCalls)

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account.NodeID)
	assert.Equal(t, sourceNodeID, *account.NodeID)
	assert.Equal(t, models.StatusActive, account.Status)
}

func TestTenantMigrationService_RejectsUnavailableBackupRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tt := range []struct {
		name      string
		configure func(source, dest *models.BackupConfig)
	}{
		{"disabled source", func(source, _ *models.BackupConfig) { source.Enabled = false }},
		{"disabled destination", func(_, dest *models.BackupConfig) { dest.Enabled = false }},
		{"repository trailing space", func(_, dest *models.BackupConfig) { dest.RepoURL += " " }},
		{"local repositories", func(source, dest *models.BackupConfig) {
			source.RepoURL, dest.RepoURL = "/srv/backups", "/srv/backups"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
			t.Cleanup(cleanup)
			configs := repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring())
			source, err := configs.Get(t.Context(), sourceNodeID)
			require.NoError(t, err)
			dest, err := configs.Get(t.Context(), destNodeID)
			require.NoError(t, err)
			tt.configure(source, dest)
			require.NoError(t, configs.Upsert(t.Context(), source))
			require.NoError(t, configs.Upsert(t.Context(), dest))

			backups := &fakeMigrationBackup{}
			push := &fakeMigrationNodePush{}
			svc := service.NewTenantMigrationService(dbConn, configs, backups, push, nil, nil, nil)
			migration, err := svc.Start(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
			require.ErrorIs(t, err, service.ErrBackupRepositoryMismatch)
			require.NotNil(t, migration)
			assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
			assert.Empty(t, backups.backupCalls)
			assert.Empty(t, backups.restoreCalls)
			assert.Empty(t, push.calls)
			acct, err := repo.NewAccountRepo(dbConn).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.NotNil(t, acct)
			assert.Equal(t, models.StatusActive, acct.Status, "preflight must refuse before suspending the tenant")
			require.NotNil(t, acct.NodeID)
			assert.Equal(t, sourceNodeID, *acct.NodeID)
		})
	}
}

// A migration cannot target a DNS-only node. Start refuses before it records
// a migration row or touches the tenant.
func TestTenantMigrationService_RefusesDNSOnlyDestination(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbConn, accountID, _, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)
	_, err := dbConn.Exec(`UPDATE nodes SET node_type = 'dns_only' WHERE id = $1`, destNodeID)
	require.NoError(t, err)

	backups := &fakeMigrationBackup{}
	push := &fakeMigrationNodePush{}
	svc := service.NewTenantMigrationService(dbConn, repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()), backups, push, nil, nil, nil)
	migration, err := svc.Start(t.Context(), service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
	require.ErrorIs(t, err, models.ErrNodeDNSOnly)
	require.Nil(t, migration)
	var rows int
	require.NoError(t, dbConn.QueryRow(`SELECT COUNT(*) FROM account_migrations WHERE account_id = $1`, accountID).Scan(&rows))
	assert.Zero(t, rows)
	assert.Empty(t, backups.backupCalls)
	assert.Empty(t, push.calls)
}

func TestTenantMigrationService_RollsBackPointerWhenRestoreFails(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
	t.Cleanup(cleanup)

	backupID := uuid.New()
	insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
	backups := &fakeMigrationBackup{
		backup: &models.Backup{
			ID:             backupID,
			TenantID:       accountID,
			NodeID:         sourceNodeID,
			RetentionClass: models.BackupRetentionDaily,
			Status:         models.BackupStatusSuccess,
		},
		restoreErr: errors.New("restore repo unavailable"),
	}
	events := service.NewEventDispatcher()
	var tenantDeletes, pointerAtDelete []uuid.UUID
	events.On(service.EventTenantDeleted, func(ctx context.Context, e service.Event) {
		if e.NodeID != nil {
			tenantDeletes = append(tenantDeletes, *e.NodeID)
		}
		acct, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
		if err == nil && acct != nil && acct.NodeID != nil {
			pointerAtDelete = append(pointerAtDelete, *acct.NodeID)
		}
	})

	svc := service.NewTenantMigrationService(dbConn,
		repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
		backups,
		&fakeMigrationNodePush{},
		service.NewAccountService(dbConn, nil, events),
		events,
		nil,
	)

	migration, err := svc.MigrateAccount(ctx, service.TenantMigrationInput{
		AccountID: accountID,
		ToNodeID:  destNodeID,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "restore repo unavailable")
	require.NotNil(t, migration)
	assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
	assert.Equal(t, models.AccountMigrationPhaseRestoringDestination, migration.Phase)

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account.NodeID)
	assert.Equal(t, sourceNodeID, *account.NodeID)
	assert.Equal(t, models.StatusActive, account.Status)

	assert.Equal(t, []restoreCall{{catalogID: backupID, nodeID: destNodeID}}, backups.restoreCalls)
	assert.Equal(t, []uuid.UUID{destNodeID}, tenantDeletes)
	// A slow or interrupted destination delete must not leave the account
	// pointing at the copy being deleted.
	assert.Equal(t, []uuid.UUID{sourceNodeID}, pointerAtDelete, "the account must point at the source before its destination copy is deleted")
}

func tenantMigrationFixture(t *testing.T) (*sql.DB, uuid.UUID, uuid.UUID, uuid.UUID, func()) {
	t.Helper()
	dbConn := openFleetTestDB(t)
	migrateTenantMigrationTestDB(t, dbConn)

	_, _, _, accounts, schedulerCleanup := schedulerFixture(t, 1)
	accountID := accounts[0]
	sourceNodeID := backupNodeForAccount(t, dbConn, accountID)
	destNodeID := uuid.New()
	_, err := dbConn.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token)
		VALUES ($1, $2, $3, $4, 'all_in_one', 'active', 100, $5, 'tok')`,
		destNodeID, "migration-dest-"+uuid.NewString()[:8], "migration-dest", "10.0.0.6", "https://dest-node.invalid:9443")
	require.NoError(t, err)

	configs := repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring())
	compatible := &models.BackupConfig{
		NodeID:         destNodeID,
		Enabled:        true,
		S3Endpoint:     "https://s3.test",
		S3Bucket:       "phpanel-test",
		RepoURL:        "s3:s3.test/phpanel-test/" + sourceNodeID.String(),
		RepoPassphrase: "passphrase",
	}
	require.NoError(t, configs.Upsert(context.Background(), compatible))

	cleanup := func() {
		_, _ = dbConn.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, accountID)
		_, _ = dbConn.Exec(`DELETE FROM node_events WHERE node_id IN ($1, $2)`, sourceNodeID, destNodeID)
		_, _ = dbConn.Exec(`DELETE FROM backup_configs WHERE node_id = $1`, destNodeID)
		_, _ = dbConn.Exec(`DELETE FROM nodes WHERE id = $1`, destNodeID)
		schedulerCleanup()
		_ = dbConn.Close()
	}
	return dbConn, accountID, sourceNodeID, destNodeID, cleanup
}

func insertMigrationBackupRow(t *testing.T, dbConn *sql.DB, backupID, accountID, nodeID uuid.UUID) {
	t.Helper()
	_, err := dbConn.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, $4, 'daily', 'success')`,
		backupID, accountID, nodeID, "snap-"+backupID.String())
	require.NoError(t, err)
}

func migrateTenantMigrationTestDB(t *testing.T, dbConn *sql.DB) {
	t.Helper()
	_ = dbConn // schema bootstrap uses a dedicated migrator connection
	migrationsDir, err := fs.Sub(core.MigrationsFS, "migrations")
	require.NoError(t, err)
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	require.NoError(t, db.RunMigrations(dsn, migrationsDir))
}

// While a migration holds the account, outside changes are refused. The
// migration itself still suspends, moves, reactivates and rolls back.
func TestTenantMigrationService_RefusesOutsideAccountChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, outcome := range []string{"success", "rollback"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			dbConn, accountID, sourceNodeID, destNodeID, cleanup := tenantMigrationFixture(t)
			t.Cleanup(cleanup)
			backupID := uuid.New()
			insertMigrationBackupRow(t, dbConn, backupID, accountID, sourceNodeID)
			accountSvc := service.NewAccountService(dbConn, nil, service.NewEventDispatcher())
			backups := &fakeMigrationBackup{
				backup: &models.Backup{ID: backupID, TenantID: accountID, NodeID: sourceNodeID,
					RetentionClass: models.BackupRetentionDaily, Status: models.BackupStatusSuccess},
				restoreHook: func(ctx context.Context) error {
					// The pointer has moved: an activation would serve the
					// half-restored destination and a terminate would orphan
					// the source copy.
					for name, change := range map[string]func() error{
						"activate":  func() error { return accountSvc.ActivateAccount(ctx, accountID) },
						"suspend":   func() error { return accountSvc.SuspendAccount(ctx, accountID) },
						"terminate": func() error { return accountSvc.TerminateAccount(ctx, accountID) },
						"update": func() error {
							_, err := accountSvc.UpdateAccount(ctx, accountID, service.UpdateAccountInput{Status: models.StatusActive}, true)
							return err
						},
						"plan": func() error {
							_, _, _, err := accountSvc.ChangeAccountPlan(ctx, accountID, uuid.New())
							return err
						},
					} {
						if err := change(); !errors.Is(err, service.ErrAccountBusy) {
							return fmt.Errorf("%s during migration: got %v, want ErrAccountBusy", name, err)
						}
					}
					if outcome == "rollback" {
						return errors.New("restore repo unavailable")
					}
					return nil
				},
			}
			svc := service.NewTenantMigrationService(dbConn,
				repo.NewBackupConfigRepo(dbConn, schedulerTestKeyring()),
				backups, &fakeMigrationNodePush{}, accountSvc, service.NewEventDispatcher(), nil)

			migration, err := svc.MigrateAccount(ctx, service.TenantMigrationInput{AccountID: accountID, ToNodeID: destNodeID})
			account, findErr := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
			require.NoError(t, findErr)
			require.NotNil(t, account)
			require.NotNil(t, account.NodeID)
			assert.Equal(t, models.StatusActive, account.Status)
			if outcome == "success" {
				require.NoError(t, err)
				assert.Equal(t, models.AccountMigrationStatusSuccess, migration.Status)
				assert.Equal(t, destNodeID, *account.NodeID)
				return
			}
			require.ErrorContains(t, err, "restore repo unavailable")
			assert.NotContains(t, err.Error(), "want ErrAccountBusy")
			assert.Equal(t, models.AccountMigrationStatusFailed, migration.Status)
			assert.Equal(t, sourceNodeID, *account.NodeID)
		})
	}
}
