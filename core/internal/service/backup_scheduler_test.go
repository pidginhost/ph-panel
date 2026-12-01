package service_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/crypto"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

const schedulerTestEncryptionKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// schedulerTestKeyring wraps schedulerTestEncryptionKey for repos that now
// take a *crypto.Keyring. It panics only on a malformed constant.
func schedulerTestKeyring() *crypto.Keyring {
	kr, err := crypto.NewKeyring(schedulerTestEncryptionKey, "")
	if err != nil {
		panic(err)
	}
	return kr
}

// recordingExecutor is a BackupExecutor stub that records every
// call so tests assert on (account, retention) tuples and forget
// invocations without standing up real agents.
type recordingExecutor struct {
	mu        sync.Mutex
	backups   []recordedBackup
	forgets   []uuid.UUID
	pending   []uuid.UUID
	failOn    map[uuid.UUID]error
	forgetErr error
	// onBackup, when set, runs inside every RunBackupForAccount call.
	onBackup func()
}

type recordedBackup struct {
	accountID uuid.UUID
	retention string
}

func (r *recordingExecutor) RunBackupForAccount(_ context.Context, accountID uuid.UUID, retention string) (*models.Backup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backups = append(r.backups, recordedBackup{accountID: accountID, retention: retention})
	if r.onBackup != nil {
		r.onBackup()
	}
	if err, ok := r.failOn[accountID]; ok {
		return nil, err
	}
	return &models.Backup{ID: uuid.New(), TenantID: accountID, RetentionClass: retention, Status: models.BackupStatusSuccess}, nil
}

func (r *recordingExecutor) Forget(_ context.Context, catalogID uuid.UUID) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forgets = append(r.forgets, catalogID)
	return r.forgetErr
}

func (r *recordingExecutor) ForgetPending(_ context.Context, p *models.PendingBackupForget) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append(r.pending, p.ID)
	return r.forgetErr
}

func (r *recordingExecutor) snapshot() ([]recordedBackup, []uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bs := append([]recordedBackup(nil), r.backups...)
	fs := append([]uuid.UUID(nil), r.forgets...)
	return bs, fs
}

// schedulerFixture seeds a node with backup_configs.enabled=true
// plus N active accounts, returns the scheduler, recording exec,
// and a cleanup func.
func schedulerFixture(t *testing.T, accountCount int) (*service.BackupScheduler, *recordingExecutor, *sql.DB, []uuid.UUID, func()) {
	t.Helper()
	db := openFleetTestDB(t)

	nodeID := uuid.New()
	_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token)
		VALUES ($1, $2, $3, $4, 'all_in_one', 'active', 100, $5, 'tok')`,
		nodeID, "sched-"+uuid.NewString()[:8], "sched-host", "10.0.0.5", "https://127.0.0.1:0")
	require.NoError(t, err)

	configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
	require.NoError(t, configs.Upsert(context.Background(), &models.BackupConfig{
		NodeID:         nodeID,
		Enabled:        true,
		S3Endpoint:     "https://s3.test",
		S3Bucket:       "phpanel-test",
		RepoURL:        "s3:s3.test/phpanel-test/" + nodeID.String(),
		RepoPassphrase: "passphrase",
	}))

	accounts := make([]uuid.UUID, 0, accountCount)
	users := make([]uuid.UUID, 0, accountCount*2)
	for i := 0; i < accountCount; i++ {
		userID := uuid.New()
		resellerID := uuid.New()
		accountID := uuid.New()
		suffix := uuid.NewString()[:8]
		uname := "u-" + suffix
		rname := "r-" + suffix
		_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
			VALUES ($1, $2, $3, 'x', 'account'), ($4, $5, $6, 'x', 'reseller')`,
			userID, uname, uname+"@test", resellerID, rname, rname+"@test")
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status)
			VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
			accountID, userID, resellerID, nodeID, "d-"+suffix+".test", "/home/"+uname)
		require.NoError(t, err)
		accounts = append(accounts, accountID)
		users = append(users, userID, resellerID)
	}

	exec := &recordingExecutor{}
	sched := service.NewBackupScheduler(db, configs, exec, nil)

	cleanup := func() {
		for _, a := range accounts {
			_, _ = db.Exec(`DELETE FROM backups WHERE tenant_id = $1`, a)
			_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, a)
		}
		for _, u := range users {
			_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, u)
		}
		_, _ = db.Exec(`DELETE FROM backup_configs WHERE node_id = $1`, nodeID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID)
		_ = db.Close()
	}
	return sched, exec, db, accounts, cleanup
}

func TestBackupScheduler_BackupNowVisitsEveryActiveAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, _, accounts, cleanup := schedulerFixture(t, 3)
	t.Cleanup(cleanup)

	attempted, failed := sched.BackupNow(context.Background())
	assert.Equal(t, 3, attempted)
	assert.Equal(t, 0, failed)

	got, _ := exec.snapshot()
	require.Len(t, got, 3)
	seen := map[uuid.UUID]bool{}
	for _, b := range got {
		seen[b.accountID] = true
		assert.NotEmpty(t, b.retention)
	}
	for _, a := range accounts {
		assert.True(t, seen[a], "account %s must be visited", a)
	}
}

// insertRecentSnapshots records n successful daily snapshots for tenant,
// one every 12 hours from a day before now, so none counts as today's.
func insertRecentSnapshots(t *testing.T, db *sql.DB, nodeID, tenant uuid.UUID, now time.Time, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		taken := now.Add(-24*time.Hour - time.Duration(i)*12*time.Hour)
		_, err := db.Exec(`INSERT INTO backups
			(tenant_id, node_id, restic_snapshot_id, retention_class, status, taken_at, finished_at)
			VALUES ($1, $2, $3, 'daily', 'success', $4, $4)`,
			tenant, nodeID, "snap-recent-"+uuid.NewString()[:8], taken)
		require.NoError(t, err)
	}
}

// TestBackupScheduler_BackupNowIncludesSuspendedAccounts pins that a
// suspended tenant keeps getting backups: suspension stops serving the
// account, not its data, and retention would otherwise age out every
// snapshot it has. A deleted account is not backed up.
func TestBackupScheduler_BackupNowIncludesSuspendedAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 3)
	t.Cleanup(cleanup)
	_, err := db.Exec(`UPDATE accounts SET status = 'suspended' WHERE id = $1`, accounts[1])
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET status = 'deleted' WHERE id = $1`, accounts[2])
	require.NoError(t, err)

	attempted, failed := sched.BackupNow(context.Background())
	assert.Equal(t, 2, attempted)
	assert.Equal(t, 0, failed)

	got, _ := exec.snapshot()
	seen := map[uuid.UUID]bool{}
	for _, b := range got {
		seen[b.accountID] = true
	}
	assert.True(t, seen[accounts[0]], "active account must be backed up")
	assert.True(t, seen[accounts[1]], "suspended account must be backed up")
	assert.False(t, seen[accounts[2]], "deleted account must not be backed up")
}

func TestBackupScheduler_SkipsAccountAlreadyBackedUpToday(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 2)
	t.Cleanup(cleanup)

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	sched.SetNowForTest(now)
	sched.SetClassifyDayForTest(func(time.Time) string { return models.BackupRetentionDaily })

	nodeID := backupNodeForAccount(t, db, accounts[0])
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status, taken_at, finished_at)
		VALUES ($1, $2, $3, 'snap-today', 'daily', 'success', $4, $4),
		       ($5, $6, $3, 'snap-yesterday', 'daily', 'success', $7, $7)`,
		uuid.New(), accounts[0], nodeID, now.Add(-2*time.Hour),
		uuid.New(), accounts[1], now.AddDate(0, 0, -1))
	require.NoError(t, err)

	attempted, failed := sched.BackupNow(context.Background())
	assert.Equal(t, 1, attempted)
	assert.Equal(t, 0, failed)

	got, _ := exec.snapshot()
	require.Len(t, got, 1)
	assert.Equal(t, accounts[1], got[0].accountID, "stale rows from prior days must not suppress today's backup")
}

func TestBackupScheduler_BackupConfigDisabledIsSkipped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 2)
	t.Cleanup(cleanup)

	// Flip the node config off. Should produce zero attempts.
	_, err := db.Exec(`UPDATE backup_configs SET enabled = FALSE WHERE node_id = (SELECT node_id FROM accounts WHERE id = $1)`, accounts[0])
	require.NoError(t, err)

	attempted, failed := sched.BackupNow(context.Background())
	assert.Equal(t, 0, attempted)
	assert.Equal(t, 0, failed)
	got, _ := exec.snapshot()
	assert.Empty(t, got)
}

func TestBackupScheduler_DisabledNodeStatusIsSkipped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 2)
	t.Cleanup(cleanup)

	nodeID := backupNodeForAccount(t, db, accounts[0])
	_, err := db.Exec(`UPDATE nodes SET status = 'disabled' WHERE id = $1`, nodeID)
	require.NoError(t, err)

	attempted, failed := sched.BackupNow(context.Background())
	assert.Equal(t, 0, attempted)
	assert.Equal(t, 0, failed)
	got, _ := exec.snapshot()
	assert.Empty(t, got)
}

func TestBackupScheduler_NodeWithoutAgentURLIsSkipped(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 2)
	t.Cleanup(cleanup)

	nodeID := backupNodeForAccount(t, db, accounts[0])
	_, err := db.Exec(`UPDATE nodes SET agent_url = '' WHERE id = $1`, nodeID)
	require.NoError(t, err)

	attempted, failed := sched.BackupNow(context.Background())
	assert.Equal(t, 0, attempted)
	assert.Equal(t, 0, failed)
	got, _ := exec.snapshot()
	assert.Empty(t, got)
}

func TestBackupScheduler_AccountFailureDoesNotStopTick(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, _, accounts, cleanup := schedulerFixture(t, 3)
	t.Cleanup(cleanup)

	exec.failOn = map[uuid.UUID]error{accounts[1]: errors.New("agent dial: connection refused")}

	attempted, failed := sched.BackupNow(context.Background())
	assert.Equal(t, 3, attempted)
	assert.Equal(t, 1, failed)
	got, _ := exec.snapshot()
	assert.Len(t, got, 3, "tick must continue past the failing account")
}

func TestBackupScheduler_RetentionSweepCallsForgetForExpired(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	// Insert two snapshot rows: one 10-day-old daily (should
	// expire), one fresh daily (should survive).
	now := time.Now().UTC()
	old := uuid.New()
	fresh := uuid.New()
	nodeID := backupNodeForAccount(t, db, accounts[0])

	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status, taken_at, finished_at)
		VALUES ($1, $2, $3, $4, 'daily', 'success', $5, $6),
		       ($7, $2, $3, $8, 'daily', 'success', $9, $9)`,
		old, accounts[0], nodeID, "snap-old", now.AddDate(0, 0, -10), now.AddDate(0, 0, -10),
		fresh, "snap-fresh", now)
	require.NoError(t, err)
	// The default 7-day policy keeps the newest 7 snapshots whatever their
	// age, so fill the floor for the old one to fall out of it.
	insertRecentSnapshots(t, db, nodeID, accounts[0], now, 6)

	forgotten, errored := sched.RetentionSweepNow(context.Background())
	assert.Equal(t, 1, forgotten)
	assert.Equal(t, 0, errored)

	_, fs := exec.snapshot()
	require.Len(t, fs, 1)
	assert.Equal(t, old, fs[0])
}

func TestBackupScheduler_RetentionSweepUsesNodeRetentionPolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	sched, exec, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	sched.SetNowForTest(now)
	nodeID := backupNodeForAccount(t, db, accounts[0])
	_, err := db.Exec(`UPDATE backup_configs
		SET retention_daily_days = 14,
		    retention_weekly_days = 35,
		    retention_monthly_days = 180
		WHERE node_id = $1`, nodeID)
	require.NoError(t, err)

	tenDay := uuid.New()
	twentyDay := uuid.New()
	_, err = db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status, taken_at, finished_at)
		VALUES ($1, $2, $3, 'snap-ten-day', 'daily', 'success', $4, $4),
		       ($5, $2, $3, 'snap-twenty-day', 'daily', 'success', $6, $6)`,
		tenDay, accounts[0], nodeID, now.AddDate(0, 0, -10),
		twentyDay, now.AddDate(0, 0, -20))
	require.NoError(t, err)
	// The 14-day policy keeps the newest 14 snapshots whatever their age.
	insertRecentSnapshots(t, db, nodeID, accounts[0], now, 13)

	forgotten, errored := sched.RetentionSweepNow(context.Background())
	assert.Equal(t, 1, forgotten)
	assert.Equal(t, 0, errored)

	_, fs := exec.snapshot()
	require.Len(t, fs, 1)
	assert.Equal(t, twentyDay, fs[0])
}

func TestBackupService_ForgetDeletesCatalogRowWithoutNodeScan(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	nodeID := backupNodeForAccount(t, db, accounts[0])
	catalogID := uuid.New()
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status, error)
		VALUES ($1, $2, $3, '', 'daily', 'failed', 'agent failed before snapshot')`,
		catalogID, accounts[0], nodeID)
	require.NoError(t, err)

	configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
	svc := service.NewBackupService(db, nil, nil, configs)
	require.NoError(t, svc.Forget(context.Background(), catalogID))

	_, err = repo.NewBackupRepo(db).FindByID(context.Background(), catalogID)
	require.ErrorIs(t, err, repo.ErrBackupNotFound)
}

func TestBackupService_RunRestoreRequiresSuspendedAccount(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	nodeID := backupNodeForAccount(t, db, accounts[0])
	catalogID := uuid.New()
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, 'snap-active-account', 'daily', 'success')`,
		catalogID, accounts[0], nodeID)
	require.NoError(t, err)

	configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
	svc := service.NewBackupService(db, nil, nil, configs)
	err = svc.RunRestore(context.Background(), catalogID)
	require.ErrorIs(t, err, service.ErrRestoreRequiresSuspendedAccount)
}

func TestBackupService_RunRestoreToNodeUsesDestinationNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	sourceNodeID := backupNodeForAccount(t, db, accounts[0])
	destNodeID := uuid.New()
	destAgentURL := "https://dest-node.invalid:9443"
	_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token)
		VALUES ($1, $2, $3, $4, 'all_in_one', 'active', 100, $5, 'tok')`,
		destNodeID, "restore-dest-"+uuid.NewString()[:8], "restore-dest", "10.0.0.6", destAgentURL)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM node_events WHERE node_id = $1`, destNodeID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, destNodeID)
	})

	_, err = db.Exec(`UPDATE accounts SET status = 'suspended' WHERE id = $1`, accounts[0])
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE users SET status = 'suspended' WHERE id = (SELECT user_id FROM accounts WHERE id = $1)`, accounts[0])
	require.NoError(t, err)

	catalogID := uuid.New()
	_, err = db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, 'snap-cross-node', 'daily', 'success')`,
		catalogID, accounts[0], sourceNodeID)
	require.NoError(t, err)

	configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
	svc := service.NewBackupService(db, nil, nil, configs)
	stub, dialer := startBackupAgent(t, &backupProvisioning{})
	var endpoints []string
	var dialedNodes []uuid.UUID
	svc.WithDialer(func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		endpoints = append(endpoints, endpoint)
		dialedNodes = append(dialedNodes, nodeID)
		return dialer(nodeID, endpoint)
	})

	require.NoError(t, svc.RunRestoreToNode(context.Background(), catalogID, destNodeID))

	require.Equal(t, []string{destAgentURL}, endpoints)
	require.Equal(t, []uuid.UUID{destNodeID}, dialedNodes,
		"the dial must expect the destination node's identity, not the source's")
	require.NotNil(t, stub.restoreReq)
	assert.Equal(t, accounts[0].String(), stub.restoreReq.GetTenantId())
	assert.Equal(t, "snap-cross-node", stub.restoreReq.GetSnapshotId())
	assert.NotEmpty(t, stub.restoreReq.GetUsername())

	destEvents, err := repo.NewNodeEventRepo(db).ListByNode(context.Background(), destNodeID, 10)
	require.NoError(t, err)
	assert.Contains(t, nodeEventTypes(destEvents), "restore_started")
	assert.Contains(t, nodeEventTypes(destEvents), "restore_completed")

	sourceEvents, err := repo.NewNodeEventRepo(db).ListByNode(context.Background(), sourceNodeID, 10)
	require.NoError(t, err)
	assert.NotContains(t, nodeEventTypes(sourceEvents), "restore_started")
}

// A restore never lands a tenant on a DNS-only node: it is refused before
// any event is recorded or the node dialled.
func TestBackupService_RunRestoreToNodeRefusesDNSOnlyNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	sourceNodeID := backupNodeForAccount(t, db, accounts[0])
	destNodeID := uuid.New()
	_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token, node_type)
		VALUES ($1, $2, 'restore-ns', '10.0.0.7', 'all_in_one', 'active', 100, 'https://ns.invalid:9443', 'tok', 'dns_only')`,
		destNodeID, "restore-ns-"+uuid.NewString()[:8])
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM node_events WHERE node_id = $1`, destNodeID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, destNodeID)
	})
	_, err = db.Exec(`UPDATE accounts SET status = 'suspended' WHERE id = $1`, accounts[0])
	require.NoError(t, err)
	catalogID := uuid.New()
	_, err = db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, 'snap-dns-only', 'daily', 'success')`,
		catalogID, accounts[0], sourceNodeID)
	require.NoError(t, err)

	svc := service.NewBackupService(db, nil, nil, repo.NewBackupConfigRepo(db, schedulerTestKeyring()))
	svc.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		t.Fatal("a DNS-only node must not be dialled")
		return nil, nil
	})

	err = svc.RunRestoreToNode(context.Background(), catalogID, destNodeID)
	require.ErrorIs(t, err, models.ErrNodeDNSOnly)
	require.ErrorIs(t, err, service.ErrRestoreLiveDataUntouched)
	destEvents, err := repo.NewNodeEventRepo(db).ListByNode(context.Background(), destNodeID, 10)
	require.NoError(t, err)
	assert.Empty(t, destEvents)
}

func TestBackupService_RunBackupForAccountEmitsStatusEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	nodeID := backupNodeForAccount(t, db, accounts[0])
	configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
	svc := service.NewBackupService(db, nil, nil, configs)
	_, dialer := startBackupAgent(t, &backupProvisioning{
		backupResult: &agentv1.BackupTenantResult{
			Success:    true,
			SnapshotId: "snap-status-events",
			Sha256:     "deadbeef",
			Bytes:      1234,
		},
	})
	svc.WithDialer(dialer)

	backup, err := svc.RunBackupForAccount(context.Background(), accounts[0], models.BackupRetentionDaily)
	require.NoError(t, err)

	events, err := repo.NewNodeEventRepo(db).ListByNode(context.Background(), nodeID, 10)
	require.NoError(t, err)
	types := nodeEventTypes(events)
	assert.Contains(t, types, "backup_started")
	assert.Contains(t, types, "backup_completed")
	for _, ev := range events {
		if ev.EventType == "backup_completed" {
			assert.Equal(t, "backup", ev.ResourceType)
			assert.Equal(t, backup.ID.String(), ev.ResourceID)
			assert.Contains(t, string(ev.Metadata), "snap-status-events")
		}
	}
}

func TestBackupService_RunBackupForAccountEmitsFailureEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, _, db, accounts, cleanup := schedulerFixture(t, 1)
	t.Cleanup(cleanup)

	nodeID := backupNodeForAccount(t, db, accounts[0])
	configs := repo.NewBackupConfigRepo(db, schedulerTestKeyring())
	svc := service.NewBackupService(db, nil, nil, configs)
	_, dialer := startBackupAgent(t, &backupProvisioning{
		backupResult: &agentv1.BackupTenantResult{
			Success:    false,
			FailedStep: "restic",
			Message:    "repository unavailable",
		},
	})
	svc.WithDialer(dialer)

	_, err := svc.RunBackupForAccount(context.Background(), accounts[0], models.BackupRetentionDaily)
	require.Error(t, err)

	events, err := repo.NewNodeEventRepo(db).ListByNode(context.Background(), nodeID, 10)
	require.NoError(t, err)
	var failed *models.NodeEvent
	for i := range events {
		if events[i].EventType == "backup_failed" {
			failed = &events[i]
			break
		}
	}
	require.NotNil(t, failed)
	assert.Equal(t, models.EventSeverityError, failed.Severity)
	assert.Contains(t, failed.Message, "repository unavailable")
}

// backupNodeForAccount looks up the node_id we seeded in the
// fixture without re-walking the cleanup hooks.
func backupNodeForAccount(t *testing.T, db *sql.DB, accountID uuid.UUID) uuid.UUID {
	t.Helper()
	var nodeID uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT node_id FROM accounts WHERE id = $1`, accountID).Scan(&nodeID))
	return nodeID
}

func nodeEventTypes(events []models.NodeEvent) []string {
	out := make([]string, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.EventType)
	}
	return out
}

type backupProvisioning struct {
	agentv1.UnimplementedProvisioningServiceServer

	backupResult *agentv1.BackupTenantResult
	backupErr    error
	// onBackup, when set, runs inside BackupTenant before it answers.
	onBackup      func()
	restoreReq    *agentv1.RestoreTenantRequest
	restoreResult *agentv1.RestoreTenantResult
	restoreErr    error

	// backupEntered, when set, makes BackupTenant close it and then hold
	// the call until the caller goes away, so a test can cancel mid-run.
	backupEntered chan struct{}
	// restoreEntered does the same for RestoreTenant.
	restoreEntered chan struct{}
	restoreCalls   int

	forgetCalls []string
	forgetErr   error
	onForget    func()
}

func (s *backupProvisioning) ForgetBackup(_ context.Context, req *agentv1.ForgetBackupRequest) (*agentv1.ForgetBackupResult, error) {
	s.forgetCalls = append(s.forgetCalls, req.GetSnapshotId())
	if s.onForget != nil {
		s.onForget()
	}
	if s.forgetErr != nil {
		return nil, s.forgetErr
	}
	return &agentv1.ForgetBackupResult{Success: true}, nil
}

func (s *backupProvisioning) BackupTenant(ctx context.Context, _ *agentv1.BackupTenantRequest) (*agentv1.BackupTenantResult, error) {
	if s.onBackup != nil {
		s.onBackup()
	}
	if s.backupEntered != nil {
		close(s.backupEntered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.backupErr != nil {
		return nil, s.backupErr
	}
	if s.backupResult != nil {
		return s.backupResult, nil
	}
	return &agentv1.BackupTenantResult{Success: true, SnapshotId: "snap-test", Sha256: "sha", Bytes: 1}, nil
}

func (s *backupProvisioning) RestoreTenant(ctx context.Context, req *agentv1.RestoreTenantRequest) (*agentv1.RestoreTenantResult, error) {
	s.restoreReq = req
	s.restoreCalls++
	if s.restoreEntered != nil {
		close(s.restoreEntered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.restoreErr != nil {
		return nil, s.restoreErr
	}
	if s.restoreResult != nil {
		return s.restoreResult, nil
	}
	return &agentv1.RestoreTenantResult{Success: true, Message: "restored"}, nil
}

func startBackupAgent(t *testing.T, stub *backupProvisioning) (*backupProvisioning, func(uuid.UUID, string) (*agentclient.Client, error)) {
	t.Helper()
	if stub == nil {
		stub = &backupProvisioning{}
	}
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, stub)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-done
	})

	dialer := func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient(
			"passthrough:///backup-bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
	return stub, dialer
}

func TestDefaultClassifyDay_Boundaries(t *testing.T) {
	cases := []struct {
		when string
		want string
	}{
		{"2026-05-01T12:00:00Z", models.BackupRetentionMonthly},
		{"2026-05-03T12:00:00Z", models.BackupRetentionWeekly}, // Sunday
		{"2026-05-05T12:00:00Z", models.BackupRetentionDaily},  // Tuesday
	}
	for _, c := range cases {
		t.Run(c.when, func(t *testing.T) {
			d, err := time.Parse(time.RFC3339, c.when)
			require.NoError(t, err)
			assert.Equal(t, c.want, service.DefaultClassifyDay(d))
		})
	}
}
