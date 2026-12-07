package service_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// movedAccount is the state an account migration leaves behind: the snapshot
// row still names the node that took it, while the account lives on another
// node. The account is suspended so a restore may run.
type movedAccount struct {
	db            *sql.DB
	accountID     uuid.UUID
	catalogID     uuid.UUID
	sourceNodeID  uuid.UUID
	currentNodeID uuid.UUID
	currentAgent  string
}

// movedAccountFixture builds a movedAccount. currentConfig returns the backup
// config of the account's current node given the snapshot node's id.
func movedAccountFixture(t *testing.T, currentConfig func(currentNodeID, sourceNodeID uuid.UUID) *models.BackupConfig) movedAccount {
	t.Helper()
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)
	m := movedAccount{
		db:            db,
		accountID:     accounts[0],
		catalogID:     uuid.New(),
		currentNodeID: uuid.New(),
		currentAgent:  "https://restore-current.invalid:9443",
	}
	m.sourceNodeID = backupNodeForAccount(t, db, m.accountID)

	_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token)
		VALUES ($1, $2, $3, $4, 'all_in_one', 'active', 100, $5, 'tok')`,
		m.currentNodeID, "restore-current-"+uuid.NewString()[:8], "restore-current", "10.0.0.7", m.currentAgent)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, m.sourceNodeID, m.accountID)
		_, _ = db.Exec(`DELETE FROM node_events WHERE node_id IN ($1, $2)`, m.sourceNodeID, m.currentNodeID)
		_, _ = db.Exec(`DELETE FROM backup_configs WHERE node_id = $1`, m.currentNodeID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, m.currentNodeID)
	})
	require.NoError(t, repo.NewBackupConfigRepo(db, schedulerTestKeyring()).
		Upsert(context.Background(), currentConfig(m.currentNodeID, m.sourceNodeID)))

	_, err = db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, 'snap-before-move', 'daily', 'success')`,
		m.catalogID, m.accountID, m.sourceNodeID)
	require.NoError(t, err)

	_, err = db.Exec(`UPDATE accounts SET node_id = $1, status = 'suspended' WHERE id = $2`, m.currentNodeID, m.accountID)
	require.NoError(t, err)
	return m
}

// sameRepositoryConfig points the current node at the repository the
// scheduler fixture configured for the snapshot node.
func sameRepositoryConfig(currentNodeID, sourceNodeID uuid.UUID) *models.BackupConfig {
	return &models.BackupConfig{
		NodeID:         currentNodeID,
		Enabled:        true,
		S3Endpoint:     "https://s3.test",
		S3Bucket:       "phpanel-test",
		RepoURL:        "s3:s3.test/phpanel-test/" + sourceNodeID.String(),
		RepoPassphrase: "passphrase",
	}
}

func otherRepositoryConfig(currentNodeID, _ uuid.UUID) *models.BackupConfig {
	return &models.BackupConfig{
		NodeID:         currentNodeID,
		Enabled:        true,
		S3Endpoint:     "https://s3.other",
		S3Bucket:       "other-bucket",
		RepoURL:        "s3:s3.other/other-bucket/backups",
		RepoPassphrase: "other-passphrase",
	}
}

func TestBackupService_RunRestoreOfPreMigrationSnapshotTargetsCurrentNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	m := movedAccountFixture(t, sameRepositoryConfig)

	svc := service.NewBackupService(m.db, nil, nil, repo.NewBackupConfigRepo(m.db, schedulerTestKeyring()))
	stub, dialer := startBackupAgent(t, &backupProvisioning{})
	var endpoints []string
	svc.WithDialer(func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		endpoints = append(endpoints, endpoint)
		return dialer(nodeID, endpoint)
	})

	require.NoError(t, svc.RunRestore(context.Background(), m.catalogID))

	assert.Equal(t, []string{m.currentAgent}, endpoints, "the node that took the snapshot no longer hosts the tenant")
	require.NotNil(t, stub.restoreReq)
	assert.Equal(t, "snap-before-move", stub.restoreReq.GetSnapshotId())
	assert.Equal(t, m.accountID.String(), stub.restoreReq.GetTenantId())

	currentEvents, err := repo.NewNodeEventRepo(m.db).ListByNode(context.Background(), m.currentNodeID, 10)
	require.NoError(t, err)
	assert.Contains(t, nodeEventTypes(currentEvents), "restore_completed")
	sourceEvents, err := repo.NewNodeEventRepo(m.db).ListByNode(context.Background(), m.sourceNodeID, 10)
	require.NoError(t, err)
	assert.NotContains(t, nodeEventTypes(sourceEvents), "restore_started")
}

func TestBackupService_RunRestoreRefusesCurrentNodeOnAnotherRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	m := movedAccountFixture(t, otherRepositoryConfig)

	svc := service.NewBackupService(m.db, nil, nil, repo.NewBackupConfigRepo(m.db, schedulerTestKeyring()))
	dialed := false
	svc.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		dialed = true
		return nil, assert.AnError
	})

	err := svc.RunRestore(context.Background(), m.catalogID)
	require.ErrorIs(t, err, service.ErrRestoreSnapshotUnreachable)
	require.ErrorIs(t, err, service.ErrBackupRepositoryMismatch)
	assert.False(t, dialed, "an unreadable snapshot must be refused before any agent is dialed")
}

func TestBackupService_RunRestoreWithDisabledSnapshotNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	m := movedAccountFixture(t, sameRepositoryConfig)
	configs := repo.NewBackupConfigRepo(m.db, schedulerTestKeyring())
	require.NoError(t, configs.Disable(t.Context(), m.sourceNodeID))

	svc := service.NewBackupService(m.db, nil, nil, configs)
	stub, dialer := startBackupAgent(t, &backupProvisioning{})
	var endpoints []string
	svc.WithDialer(func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		endpoints = append(endpoints, endpoint)
		return dialer(nodeID, endpoint)
	})

	require.NoError(t, svc.RunRestore(t.Context(), m.catalogID))
	assert.Equal(t, []string{m.currentAgent}, endpoints, "only the current node needs backups enabled to restore")
	require.NotNil(t, stub.restoreReq)
	assert.Equal(t, "snap-before-move", stub.restoreReq.GetSnapshotId())
}

func TestBackupService_RunRestoreRefusesUnsharedRepositories(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tt := range []struct {
		name      string
		configure func(source, dest *models.BackupConfig)
	}{
		{"disabled destination", func(_, dest *models.BackupConfig) { dest.Enabled = false }},
		{"repository trailing space", func(_, dest *models.BackupConfig) { dest.RepoURL += " " }},
		{"endpoint trailing space", func(_, dest *models.BackupConfig) { dest.S3Endpoint += " " }},
		{"bucket trailing space", func(_, dest *models.BackupConfig) { dest.S3Bucket += " " }},
		{"region trailing space", func(source, dest *models.BackupConfig) {
			source.S3Region, dest.S3Region = "us-east-1", "us-east-1 "
		}},
		{"passphrase trailing space", func(_, dest *models.BackupConfig) { dest.RepoPassphrase += " " }},
		{"absolute local path", func(source, dest *models.BackupConfig) {
			source.RepoURL, dest.RepoURL = "/srv/backups", "/srv/backups"
		}},
		{"relative local path", func(source, dest *models.BackupConfig) {
			source.RepoURL, dest.RepoURL = "backups", "backups"
		}},
		{"explicit local backend", func(source, dest *models.BackupConfig) {
			source.RepoURL, dest.RepoURL = "local:/srv/backups", "local:/srv/backups"
		}},
		{"local path with colon", func(source, dest *models.BackupConfig) {
			source.RepoURL, dest.RepoURL = "/srv/backups:daily", "/srv/backups:daily"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := movedAccountFixture(t, sameRepositoryConfig)
			configs := repo.NewBackupConfigRepo(m.db, schedulerTestKeyring())
			source, err := configs.Get(t.Context(), m.sourceNodeID)
			require.NoError(t, err)
			dest, err := configs.Get(t.Context(), m.currentNodeID)
			require.NoError(t, err)
			tt.configure(source, dest)
			// The source node already has a snapshot, so a config save can no
			// longer move its repository; place the URL as if it was set first.
			_, err = m.db.Exec(`UPDATE backup_configs SET repo_url = $2 WHERE node_id = $1`, m.sourceNodeID, source.RepoURL)
			require.NoError(t, err)
			require.NoError(t, configs.Upsert(t.Context(), source))
			require.NoError(t, configs.Upsert(t.Context(), dest))

			svc := service.NewBackupService(m.db, nil, nil, configs)
			dialed := false
			svc.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
				dialed = true
				return nil, assert.AnError
			})

			err = svc.RunRestore(t.Context(), m.catalogID)
			require.ErrorIs(t, err, service.ErrRestoreSnapshotUnreachable)
			require.ErrorIs(t, err, service.ErrBackupRepositoryMismatch)
			assert.False(t, dialed, "unshared repositories must be refused before dialing an agent")
		})
	}
}

func TestBackupService_RunRestoreOnSnapshotNodeAllowsLocalRepository(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	m := movedAccountFixture(t, sameRepositoryConfig)
	_, err := m.db.Exec(`UPDATE accounts SET node_id = $1 WHERE id = $2`, m.sourceNodeID, m.accountID)
	require.NoError(t, err)
	configs := repo.NewBackupConfigRepo(m.db, schedulerTestKeyring())
	source, err := configs.Get(t.Context(), m.sourceNodeID)
	require.NoError(t, err)
	// The source node already has a snapshot, so a config save can no longer
	// move its repository; place the URL as if it was set first.
	source.RepoURL = "/srv/backups"
	_, err = m.db.Exec(`UPDATE backup_configs SET repo_url = $2 WHERE node_id = $1`, m.sourceNodeID, source.RepoURL)
	require.NoError(t, err)
	require.NoError(t, configs.Upsert(t.Context(), source))
	node, err := repo.NewNodeRepo(m.db).FindByID(t.Context(), m.sourceNodeID)
	require.NoError(t, err)
	require.NotNil(t, node)

	svc := service.NewBackupService(m.db, nil, nil, configs)
	stub, dialer := startBackupAgent(t, &backupProvisioning{})
	var endpoints []string
	svc.WithDialer(func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		endpoints = append(endpoints, endpoint)
		return dialer(nodeID, endpoint)
	})

	require.NoError(t, svc.RunRestore(t.Context(), m.catalogID))
	assert.Equal(t, []string{node.AgentURL}, endpoints)
	require.NotNil(t, stub.restoreReq)
	assert.Equal(t, "snap-before-move", stub.restoreReq.GetSnapshotId())
}
