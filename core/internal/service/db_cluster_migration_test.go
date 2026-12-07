package service_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/pidginhost/ph-panel/core"
	"github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// fakeClusterDataPlane records the data-plane calls the migration drives so a
// test can assert ordering and which databases were touched. The real
// implementations land with the agent cross-repo work.
type fakeClusterDataPlane struct {
	exported []string // db names exported, in order
	relayed  []string
	created  []string
	imported []string
	verified []string

	exportErr error
	relayErr  error
	createErr error
	importErr error
	parityErr error

	importErrByDB map[string]error

	// onExport, when set, runs before each export so a test can record
	// where the export sits relative to other side effects.
	onExport func(dbName string)
}

func (f *fakeClusterDataPlane) ExportDatabase(_ context.Context, _ *models.Account, dbRow *models.Database) (service.DBExportArtifact, error) {
	if f.onExport != nil {
		f.onExport(dbRow.Name)
	}
	if f.exportErr != nil {
		return service.DBExportArtifact{}, f.exportErr
	}
	f.exported = append(f.exported, dbRow.Name)
	return service.DBExportArtifact{Ref: "artifact-" + dbRow.Name, Bytes: 2048}, nil
}

func (f *fakeClusterDataPlane) SealedCredential(_ context.Context, _ *models.Account, dbRow *models.Database) (service.SealedCredential, error) {
	if f.relayErr != nil {
		return service.SealedCredential{}, f.relayErr
	}
	f.relayed = append(f.relayed, dbRow.Name)
	return service.SealedCredential{Username: dbRow.Username, Sealed: []byte("sealed-" + dbRow.Name)}, nil
}

func (f *fakeClusterDataPlane) CreateOnCluster(_ context.Context, _ *models.DbCluster, dbRow *models.Database, cred service.SealedCredential) error {
	if f.createErr != nil {
		return f.createErr
	}
	if len(cred.Sealed) == 0 {
		return errors.New("create without sealed credential")
	}
	f.created = append(f.created, dbRow.Name)
	return nil
}

func (f *fakeClusterDataPlane) ImportToCluster(_ context.Context, _ *models.DbCluster, dbRow *models.Database, artifact service.DBExportArtifact, cred service.SealedCredential) error {
	if f.importErr != nil {
		return f.importErr
	}
	if err := f.importErrByDB[dbRow.Name]; err != nil {
		return err
	}
	if artifact.Ref == "" {
		return errors.New("import without artifact")
	}
	if len(cred.Sealed) == 0 {
		return errors.New("import without sealed credential")
	}
	f.imported = append(f.imported, dbRow.Name)
	return nil
}

func (f *fakeClusterDataPlane) CheckParity(_ context.Context, _ *models.Account, _ *models.DbCluster, dbRow *models.Database, _ service.SealedCredential) error {
	if f.parityErr != nil {
		return f.parityErr
	}
	f.verified = append(f.verified, dbRow.Name)
	return nil
}

func TestDbClusterMigrationService_MigratesPostgresDatabasesAndFlipsPointer(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	dp := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)

	migration, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.NoError(t, err)
	require.NotNil(t, migration)
	assert.Equal(t, models.DbClusterMigrationStatusSuccess, migration.Status)
	assert.Equal(t, models.DbClusterMigrationPhaseCompleted, migration.Phase)

	// Only the two PostgreSQL databases move; the MariaDB one stays node-local.
	assert.ElementsMatch(t, []string{"pg_one", "pg_two"}, dp.exported)
	assert.ElementsMatch(t, []string{"pg_one", "pg_two"}, dp.relayed)
	assert.ElementsMatch(t, []string{"pg_one", "pg_two"}, dp.created)
	assert.ElementsMatch(t, []string{"pg_one", "pg_two"}, dp.imported)
	assert.ElementsMatch(t, []string{"pg_one", "pg_two"}, dp.verified)

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account.DbClusterID)
	assert.Equal(t, clusterID, *account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)

	row, err := repo.NewDbClusterMigrationRepo(dbConn).FindByID(ctx, migration.ID)
	require.NoError(t, err)
	assert.Len(t, row.Databases, 2)
	for _, d := range row.Databases {
		assert.Equal(t, models.DbClusterMigrationDBPhaseCompleted, d.Phase)
	}
}

func TestDbClusterMigrationService_ImportFailureRollsBackBeforeFlip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	dp := &fakeClusterDataPlane{importErr: errors.New("boom")}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)

	migration, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	require.NotNil(t, migration)
	assert.Equal(t, models.DbClusterMigrationStatusFailed, migration.Status)

	// Pointer must NOT have moved, and the account must be active again.
	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	assert.Nil(t, account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)
}

func TestDbClusterMigrationService_PrePointerRetryReactivatesOriginallyActiveAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	unblockActivation := blockAccountActivation(t, dbConn)

	firstDP := &fakeClusterDataPlane{importErr: errors.New("boom")}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), firstDP, firstDP, firstDP, firstDP, firstDP, nil)
	first, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	require.NotNil(t, first)
	assert.Equal(t, models.DbClusterMigrationStatusFailed, first.Status)

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	assert.Nil(t, account.DbClusterID)
	assert.Equal(t, models.StatusSuspended, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusSuspended)

	unblockActivation()

	secondDP := &fakeClusterDataPlane{importErr: errors.New("still boom")}
	svc = service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), secondDP, secondDP, secondDP, secondDP, secondDP, nil)
	second, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID)

	account, err = repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	assert.Nil(t, account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusActive)
}

func TestDbClusterMigrationService_ResumeRefreshesDatabaseProgress(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	firstDP := &fakeClusterDataPlane{importErrByDB: map[string]error{"pg_two": errors.New("boom")}}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), firstDP, firstDP, firstDP, firstDP, firstDP, nil)

	first, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	require.NotNil(t, first)
	assert.Equal(t, models.DbClusterMigrationStatusFailed, first.Status)
	assert.ElementsMatch(t, []string{"pg_one", "pg_two"}, firstDP.exported)
	assert.Equal(t, []string{"pg_one"}, firstDP.imported)

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	assert.Nil(t, account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)

	secondDP := &fakeClusterDataPlane{}
	svc = service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), secondDP, secondDP, secondDP, secondDP, secondDP, nil)
	second, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, models.DbClusterMigrationStatusSuccess, second.Status)

	// The source was reactivated after the failure, so pg_one may have new
	// writes. Its previous completion cannot authorize skipping a fresh copy.
	assert.Equal(t, []string{"pg_one", "pg_two"}, secondDP.exported)
	assert.Equal(t, []string{"pg_one", "pg_two"}, secondDP.relayed)
	assert.Equal(t, []string{"pg_one", "pg_two"}, secondDP.created)
	assert.Equal(t, []string{"pg_one", "pg_two"}, secondDP.imported)
	assert.Equal(t, []string{"pg_one", "pg_two"}, secondDP.verified)

	var rows int
	require.NoError(t, dbConn.QueryRow(
		`SELECT COUNT(*) FROM db_cluster_migrations WHERE account_id = $1 AND target_cluster_id = $2`,
		accountID, clusterID,
	).Scan(&rows))
	assert.Equal(t, 1, rows)
}

func TestDbClusterMigrationService_FailureAfterPointerFlipIsForwardOnly(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	unblockSuccess := blockDbClusterMigrationSuccess(t, dbConn)

	firstDP := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), firstDP, firstDP, firstDP, firstDP, firstDP, nil)

	first, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	require.NotNil(t, first)
	assert.Contains(t, err.Error(), "blocked migration success")

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account.DbClusterID)
	assert.Equal(t, clusterID, *account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)

	unblockSuccess()
	createFixtureDatabase(t, dbConn, accountID, "pg_after_pointer", models.DbClusterEnginePostgreSQL)
	_ = blockAccountDbClusterPointerWrite(t, dbConn)

	secondDP := &fakeClusterDataPlane{}
	svc = service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), secondDP, secondDP, secondDP, secondDP, secondDP, nil)
	second, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, models.DbClusterMigrationStatusSuccess, second.Status)
	assert.Empty(t, secondDP.exported)
	assert.Empty(t, secondDP.relayed)
	assert.Empty(t, secondDP.created)
	assert.Empty(t, secondDP.imported)
	assert.Empty(t, secondDP.verified)
}

func TestDbClusterMigrationService_ResumePreservesOriginallySuspendedAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	suspendFixtureAccount(t, dbConn, accountID)
	unblockSuccess := blockDbClusterMigrationSuccess(t, dbConn)

	firstDP := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), firstDP, firstDP, firstDP, firstDP, firstDP, nil)

	first, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	require.NotNil(t, first)
	assert.Contains(t, err.Error(), "blocked migration success")

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account.DbClusterID)
	assert.Equal(t, clusterID, *account.DbClusterID)
	assert.Equal(t, models.StatusSuspended, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusSuspended)

	unblockSuccess()

	secondDP := &fakeClusterDataPlane{}
	svc = service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), secondDP, secondDP, secondDP, secondDP, secondDP, nil)
	second, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, models.DbClusterMigrationStatusSuccess, second.Status)
	assert.Empty(t, secondDP.exported)
	assert.Empty(t, secondDP.relayed)
	assert.Empty(t, secondDP.created)
	assert.Empty(t, secondDP.imported)
	assert.Empty(t, secondDP.verified)

	account, err = repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account.DbClusterID)
	assert.Equal(t, clusterID, *account.DbClusterID)
	assert.Equal(t, models.StatusSuspended, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusSuspended)
}

func TestDbClusterMigrationService_ResumeRetriesActivationAfterPointerFlip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	unblockActivation := blockUserActivation(t, dbConn)

	firstDP := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), firstDP, firstDP, firstDP, firstDP, firstDP, nil)

	first, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	require.NotNil(t, first)
	assert.Contains(t, err.Error(), "blocked user activation")

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account.DbClusterID)
	assert.Equal(t, clusterID, *account.DbClusterID)
	// The account and its login change status together, so the failed
	// activation leaves both suspended for the resume to retry.
	assert.Equal(t, models.StatusSuspended, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusSuspended)

	unblockActivation()

	secondDP := &fakeClusterDataPlane{}
	svc = service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), secondDP, secondDP, secondDP, secondDP, secondDP, nil)
	second, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.Equal(t, first.ID, second.ID)
	assert.Equal(t, models.DbClusterMigrationStatusSuccess, second.Status)
	assert.Empty(t, secondDP.exported)
	assert.Empty(t, secondDP.relayed)
	assert.Empty(t, secondDP.created)
	assert.Empty(t, secondDP.imported)
	assert.Empty(t, secondDP.verified)

	account, err = repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	require.NotNil(t, account.DbClusterID)
	assert.Equal(t, clusterID, *account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusActive)
}

func TestDbClusterMigrationService_RejectsTargetCapacityOverrun(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)
	mustExec(t, dbConn, `UPDATE db_clusters SET max_databases = 1 WHERE id = $1`, clusterID)

	dp := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)

	migration, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	assert.Nil(t, migration)
	assert.Contains(t, err.Error(), "does not have room")
	assert.Empty(t, dp.exported)

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	assert.Nil(t, account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)
}

func TestDbClusterMigrationService_RejectsAccountAlreadyOnCluster(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	require.NoError(t, repo.NewAccountRepo(dbConn).SetDbCluster(ctx, accountID, &clusterID))

	dp := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)
	_, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	assert.Empty(t, dp.exported)
}

func TestDbClusterMigrationService_RejectsClusterToClusterMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	clusters := repo.NewDbClusterRepo(dbConn)
	other := &models.DbCluster{
		Name:         "mig-other-" + uuid.NewString()[:8],
		Engine:       models.DbClusterEnginePostgreSQL,
		EndpointHost: "10.0.0.31",
		WritePort:    5000,
		ReadPort:     5001,
		MaxDatabases: 0,
		SyncMode:     models.DbClusterSyncModeOn,
		EtcdTopology: models.DbClusterEtcdDedicated,
		Status:       models.DbClusterStatusActive,
	}
	require.NoError(t, clusters.Create(ctx, other))
	t.Cleanup(func() {
		_, _ = dbConn.Exec("UPDATE accounts SET db_cluster_id = NULL WHERE id = $1", accountID)
		_, _ = dbConn.Exec("DELETE FROM db_clusters WHERE id = $1", other.ID)
	})

	require.NoError(t, repo.NewAccountRepo(dbConn).SetDbCluster(ctx, accountID, &other.ID))

	dp := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, dbClusterTestAccountService(dbConn), dp, dp, dp, dp, dp, nil)
	_, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cluster-to-cluster migration is not supported")
	assert.Empty(t, dp.exported)
}

// dbClusterMigrationFixture seeds an active account on a source node with two
// PostgreSQL databases and one MariaDB database, plus an active, member-backed
// PostgreSQL target cluster. Returns the db handle, account id, source node id,
// target cluster id, and a cleanup.
func dbClusterMigrationFixture(t *testing.T) (*sql.DB, uuid.UUID, uuid.UUID, uuid.UUID, func()) {
	t.Helper()
	dbConn := openDbClusterMigrationTestDB(t)

	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()
	sourceNodeID := uuid.New()
	memberNodeID := uuid.New()

	mustExec(t, dbConn, `INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@mig.test")
	mustExec(t, dbConn, `INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@mig.test")
	mustExec(t, dbConn, `INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token, postgresql_enabled)
		VALUES ($1, $2, $3, $4, 'all_in_one', 'active', 100, $5, 'tok', true)`,
		sourceNodeID, "src-"+uuid.NewString()[:8], "src", "10.0.0.20", "https://src.invalid:9443")
	mustExec(t, dbConn, `INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token, postgresql_enabled)
		VALUES ($1, $2, $3, $4, 'all_in_one', 'active', 100, $5, 'tok', true)`,
		memberNodeID, "mem-"+uuid.NewString()[:8], "mem", "10.0.0.21", "https://mem.invalid:9443")
	mustExec(t, dbConn, `INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, $4, 'active', $5)`,
		accountID, userID, ownerID, sourceNodeID, "mig-"+uuid.NewString()[:8]+".test")

	dbRepo := repo.NewDatabaseRepo(dbConn)
	for _, d := range []*models.Database{
		{AccountID: accountID, Name: "pg_one", Engine: "postgresql", Username: "pg_one_u"},
		{AccountID: accountID, Name: "pg_two", Engine: "postgresql", Username: "pg_two_u"},
		{AccountID: accountID, Name: "maria_db", Engine: "mariadb", Username: "maria_u"},
	} {
		require.NoError(t, dbRepo.Create(context.Background(), d))
	}

	clusters := repo.NewDbClusterRepo(dbConn)
	cluster := &models.DbCluster{
		Name:         "mig-target-" + uuid.NewString()[:8],
		Engine:       models.DbClusterEnginePostgreSQL,
		EndpointHost: "10.0.0.30",
		WritePort:    5000,
		ReadPort:     5001,
		MaxDatabases: 0,
		SyncMode:     models.DbClusterSyncModeOn,
		EtcdTopology: models.DbClusterEtcdDedicated,
		Status:       models.DbClusterStatusActive,
	}
	require.NoError(t, clusters.Create(context.Background(), cluster))
	require.NoError(t, clusters.AddMember(context.Background(), &models.DbClusterMember{
		ClusterID:   cluster.ID,
		NodeID:      memberNodeID,
		PatroniName: "pg-1",
		RestURL:     "http://10.0.0.21:8008",
		Role:        models.DbClusterMemberRoleLeader,
	}))

	cleanup := func() {
		_, _ = dbConn.Exec("DELETE FROM db_cluster_migration_databases WHERE migration_id IN (SELECT id FROM db_cluster_migrations WHERE account_id = $1)", accountID)
		_, _ = dbConn.Exec("DELETE FROM db_cluster_migrations WHERE account_id = $1", accountID)
		_, _ = dbConn.Exec("DELETE FROM databases WHERE account_id = $1", accountID)
		_, _ = dbConn.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = dbConn.Exec("DELETE FROM db_cluster_members WHERE cluster_id = $1", cluster.ID)
		_, _ = dbConn.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID)
		_, _ = dbConn.Exec("DELETE FROM nodes WHERE id IN ($1, $2)", sourceNodeID, memberNodeID)
		_, _ = dbConn.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
		_ = dbConn.Close()
	}
	return dbConn, accountID, sourceNodeID, cluster.ID, cleanup
}

func blockDbClusterMigrationSuccess(t *testing.T, dbConn *sql.DB) func() {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "_")
	functionName := "fail_mig_success_" + suffix
	triggerName := "trg_mig_success_" + suffix
	mustExec(t, dbConn, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	RAISE EXCEPTION 'blocked migration success';
END;
$$`, functionName))
	mustExec(t, dbConn, fmt.Sprintf(`CREATE TRIGGER %s
BEFORE UPDATE OF status ON db_cluster_migrations
FOR EACH ROW
WHEN (NEW.status = 'success')
EXECUTE FUNCTION %s()`, triggerName, functionName))
	called := false
	unblock := func() {
		if called {
			return
		}
		called = true
		_, _ = dbConn.Exec(fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON db_cluster_migrations`, triggerName))
		_, _ = dbConn.Exec(fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, functionName))
	}
	t.Cleanup(unblock)
	return unblock
}

func blockUserActivation(t *testing.T, dbConn *sql.DB) func() {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "_")
	functionName := "fail_user_activation_" + suffix
	triggerName := "trg_user_activation_" + suffix
	mustExec(t, dbConn, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	RAISE EXCEPTION 'blocked user activation';
END;
$$`, functionName))
	mustExec(t, dbConn, fmt.Sprintf(`CREATE TRIGGER %s
BEFORE UPDATE OF status ON users
FOR EACH ROW
WHEN (NEW.status = 'active' AND OLD.status = 'suspended')
EXECUTE FUNCTION %s()`, triggerName, functionName))
	called := false
	unblock := func() {
		if called {
			return
		}
		called = true
		_, _ = dbConn.Exec(fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON users`, triggerName))
		_, _ = dbConn.Exec(fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, functionName))
	}
	t.Cleanup(unblock)
	return unblock
}

func blockAccountActivation(t *testing.T, dbConn *sql.DB) func() {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "_")
	functionName := "fail_account_activation_" + suffix
	triggerName := "trg_account_activation_" + suffix
	mustExec(t, dbConn, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	RAISE EXCEPTION 'blocked account activation';
END;
$$`, functionName))
	mustExec(t, dbConn, fmt.Sprintf(`CREATE TRIGGER %s
BEFORE UPDATE OF status ON accounts
FOR EACH ROW
WHEN (NEW.status = 'active' AND OLD.status = 'suspended')
EXECUTE FUNCTION %s()`, triggerName, functionName))
	called := false
	unblock := func() {
		if called {
			return
		}
		called = true
		_, _ = dbConn.Exec(fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON accounts`, triggerName))
		_, _ = dbConn.Exec(fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, functionName))
	}
	t.Cleanup(unblock)
	return unblock
}

func blockAccountDbClusterPointerWrite(t *testing.T, dbConn *sql.DB) func() {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "_")
	functionName := "fail_account_db_cluster_" + suffix
	triggerName := "trg_account_db_cluster_" + suffix
	mustExec(t, dbConn, fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
	RAISE EXCEPTION 'blocked db cluster pointer write';
END;
$$`, functionName))
	mustExec(t, dbConn, fmt.Sprintf(`CREATE TRIGGER %s
BEFORE UPDATE OF db_cluster_id ON accounts
FOR EACH ROW
EXECUTE FUNCTION %s()`, triggerName, functionName))
	called := false
	unblock := func() {
		if called {
			return
		}
		called = true
		_, _ = dbConn.Exec(fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON accounts`, triggerName))
		_, _ = dbConn.Exec(fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, functionName))
	}
	t.Cleanup(unblock)
	return unblock
}

func assertAccountUserStatus(t *testing.T, dbConn *sql.DB, accountID uuid.UUID, want string) {
	t.Helper()
	var got string
	require.NoError(t, dbConn.QueryRow(`
		SELECT u.status
		  FROM users u
		  JOIN accounts a ON a.user_id = u.id
		 WHERE a.id = $1`, accountID).Scan(&got))
	assert.Equal(t, want, got)
}

func createFixtureDatabase(t *testing.T, dbConn *sql.DB, accountID uuid.UUID, name, engine string) {
	t.Helper()
	require.NoError(t, repo.NewDatabaseRepo(dbConn).Create(context.Background(), &models.Database{
		AccountID: accountID,
		Name:      name,
		Engine:    engine,
		Username:  name + "_u",
	}))
}

func suspendFixtureAccount(t *testing.T, dbConn *sql.DB, accountID uuid.UUID) {
	t.Helper()
	mustExec(t, dbConn, `UPDATE accounts SET status = 'suspended' WHERE id = $1`, accountID)
	mustExec(t, dbConn, `
		UPDATE users
		   SET status = 'suspended'
		 WHERE id = (
		       SELECT user_id
		         FROM accounts
		        WHERE id = $1
		 )`, accountID)
}

func mustExec(t *testing.T, dbConn *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := dbConn.Exec(query, args...)
	require.NoError(t, err)
}

func openDbClusterMigrationTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:55432/phpanel?sslmode=disable"
	}
	conn, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	if err := conn.Ping(); err != nil {
		_ = conn.Close()
		t.Skipf("postgres not reachable: %v", err)
	}
	migrationsDir, err := fs.Sub(core.MigrationsFS, "migrations")
	require.NoError(t, err)
	require.NoError(t, db.RunMigrations(dsn, migrationsDir))
	return conn
}

// dbClusterTestAccountService is the account service the existing migration
// tests run with: a dispatcher with no subscribers, so suspend and activate
// only change panel rows.
func dbClusterTestAccountService(dbConn *sql.DB) *service.AccountService {
	return service.NewAccountService(dbConn, nil, service.NewEventDispatcher())
}

func TestDbClusterMigrationService_SuspendReachesAgentBeforeExport(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	var order []string
	events := service.NewEventDispatcher()
	events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) {
		require.NotNil(t, e.Account)
		order = append(order, "status:"+e.Account.Status)
	})
	dp := &fakeClusterDataPlane{onExport: func(name string) { order = append(order, "export:"+name) }}
	svc := service.NewDbClusterMigrationService(dbConn, service.NewAccountService(dbConn, nil, events), dp, dp, dp, dp, dp, nil)

	migration, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	require.NoError(t, err)
	require.NotNil(t, migration)

	require.Len(t, order, 4, "suspend, two exports, and the resume must all be observed: %v", order)
	assert.Equal(t, "status:suspended", order[0], "the agent must be told to suspend before any export starts")
	assert.ElementsMatch(t, []string{"export:pg_one", "export:pg_two"}, order[1:3])
	assert.Equal(t, "status:active", order[3])
}

func TestDbClusterMigrationService_AbortsWhenSuspendDoesNotReachAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := context.Background()
	dbConn, accountID, _, clusterID, cleanup := dbClusterMigrationFixture(t)
	t.Cleanup(cleanup)

	pusher := service.NewApplyChangePusher(dbConn, quietLogger(), nil)
	pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		return nil, errors.New("agent unreachable")
	})
	hooks := service.NewAgentPushHooks(pusher, dbConn, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	dp := &fakeClusterDataPlane{}
	svc := service.NewDbClusterMigrationService(dbConn, service.NewAccountService(dbConn, nil, events), dp, dp, dp, dp, dp, nil)

	migration, err := svc.MigrateAccount(ctx, service.DbClusterMigrationInput{
		AccountID:       accountID,
		TargetClusterID: clusterID,
	})
	wg.Wait()
	require.Error(t, err)
	require.ErrorIs(t, err, service.ErrAgentPush)
	require.NotNil(t, migration)
	assert.Equal(t, models.DbClusterMigrationStatusFailed, migration.Status)
	assert.Equal(t, models.DbClusterMigrationPhaseSuspending, migration.Phase)
	assert.Empty(t, dp.exported, "no export may run while the site can still take writes")

	account, err := repo.NewAccountRepo(dbConn).FindByID(ctx, accountID)
	require.NoError(t, err)
	assert.Nil(t, account.DbClusterID)
	assert.Equal(t, models.StatusActive, account.Status)
	assertAccountUserStatus(t, dbConn, accountID, models.StatusActive)
}
