package repo_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedBackupTestAccount inserts a disposable account the backup tests
// use as a tenant. Cleanup is the caller's responsibility (returned
// func reverses the insert).
func seedBackupTestAccount(t *testing.T, db *sql.DB, nodeID uuid.UUID) (uuid.UUID, func()) {
	t.Helper()
	userID := uuid.New()
	resellerID := uuid.New()
	accountID := uuid.New()
	suffix := uuid.NewString()[:8]
	uname := "bk-" + suffix
	resellerName := "bk-reseller-" + suffix
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account'),
		       ($4, $5, $6, 'x', 'reseller')`,
		userID, uname, uname+"@bk.test",
		resellerID, resellerName, resellerName+"@bk.test")
	if err != nil {
		t.Fatalf("seed backup users: %v", err)
	}
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
		accountID, userID, resellerID, nodeID, "bk-"+suffix+".test", "/home/"+uname)
	if err != nil {
		_, _ = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, userID, resellerID)
		t.Fatalf("seed backup account: %v", err)
	}
	return accountID, func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, userID, resellerID)
	}
}

func TestBackupConfigRepo_UpsertEncryptsAndCarriesPriorCredentials(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBackupConfigRepo(db, testKeyring())
	ctx := t.Context()

	first := &models.BackupConfig{
		NodeID:         nodeID,
		Enabled:        true,
		S3Endpoint:     "https://s3.wasabisys.com",
		S3Bucket:       "phpanel-backups",
		S3Region:       "us-east-1",
		RepoURL:        "s3:s3.wasabisys.com/phpanel-backups/" + nodeID.String(),
		S3AccessKey:    "AKIAIOSFODNN7EXAMPLE",
		S3SecretKey:    "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		RepoPassphrase: "panel-generated-deadbeef-passphrase",
	}
	require.NoError(t, r.Upsert(ctx, first))

	// Encrypted-at-rest assertion: the raw column should not contain
	// the plaintext access key.
	var raw string
	require.NoError(t, db.QueryRow(
		`SELECT s3_access_key_enc::text FROM backup_configs WHERE node_id = $1`, nodeID,
	).Scan(&raw))
	assert.NotContains(t, raw, "AKIAIOSFODNN7EXAMPLE")

	got, err := r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, first.S3AccessKey, got.S3AccessKey)
	assert.Equal(t, first.RepoPassphrase, got.RepoPassphrase)

	// Update with empty credentials must preserve the prior values.
	carry := &models.BackupConfig{
		NodeID:     nodeID,
		Enabled:    true,
		S3Endpoint: "https://nyc3.digitaloceanspaces.com",
		S3Bucket:   "phpanel-backups-do",
		RepoURL:    "s3:nyc3.digitaloceanspaces.com/phpanel-backups-do/" + nodeID.String(),
	}
	require.NoError(t, r.Upsert(ctx, carry))

	got, err = r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, "https://nyc3.digitaloceanspaces.com", got.S3Endpoint)
	assert.Equal(t, first.S3AccessKey, got.S3AccessKey, "empty plaintext on update must carry prior ciphertext")
	assert.Equal(t, first.RepoPassphrase, got.RepoPassphrase)
}

// TestBackupConfigRepo_RefusesRekeyWithSnapshots pins that a config save
// cannot swap the passphrase or the URL of a repository the catalog still has
// snapshots in: restic could no longer open them.
func TestBackupConfigRepo_RefusesRekeyWithSnapshots(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)

	r := repo.NewBackupConfigRepo(db, testKeyring())
	ctx := t.Context()
	initial := &models.BackupConfig{NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/bucket", RepoPassphrase: "first-passphrase"}
	require.NoError(t, r.Upsert(ctx, initial))

	// Before any snapshot exists the repository can still be re-keyed.
	require.NoError(t, r.Upsert(ctx, &models.BackupConfig{NodeID: nodeID, Enabled: true,
		RepoURL: "s3:example.test/bucket", RepoPassphrase: "second-passphrase"}))

	require.NoError(t, repo.NewBackupRepo(db).Insert(ctx, &models.Backup{
		TenantID: tenantID, NodeID: nodeID, Status: models.BackupStatusSuccess, ResticSnapshotID: "snap-1",
	}))
	var before []byte
	require.NoError(t, db.QueryRow(`SELECT repo_passphrase_enc FROM backup_configs WHERE node_id = $1`, nodeID).Scan(&before))

	for name, cfg := range map[string]*models.BackupConfig{
		"new passphrase": {NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/bucket", RepoPassphrase: "third-passphrase"},
		"new repo url":   {NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/other"},
		"blank repo url": {NodeID: nodeID, Enabled: true},
	} {
		err := r.Upsert(ctx, cfg)
		require.ErrorIs(t, err, repo.ErrBackupRepoHasSnapshots, name)
		var after []byte
		require.NoError(t, db.QueryRow(`SELECT repo_passphrase_enc FROM backup_configs WHERE node_id = $1`, nodeID).Scan(&after))
		assert.Equal(t, before, after, "%s: refused save rewrote the passphrase ciphertext", name)
		got, err := r.Get(ctx, nodeID)
		require.NoError(t, err)
		assert.Equal(t, "second-passphrase", got.RepoPassphrase, name)
		assert.Equal(t, "s3:example.test/bucket", got.RepoURL, name)
	}

	// Saving the same repository, with or without repeating the passphrase,
	// still works.
	require.NoError(t, r.Upsert(ctx, &models.BackupConfig{NodeID: nodeID, Enabled: false, RepoURL: "s3:example.test/bucket"}))
	require.NoError(t, r.Upsert(ctx, &models.BackupConfig{NodeID: nodeID, Enabled: true,
		RepoURL: "s3:example.test/bucket", RepoPassphrase: "second-passphrase"}))
	got, err := r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, "second-passphrase", got.RepoPassphrase)
}

func TestBackupConfigRepo_AutoGeneratesPassphraseOnFirstInsert(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBackupConfigRepo(db, testKeyring())
	in := &models.BackupConfig{NodeID: nodeID, RepoURL: "s3:foo/bar"}
	require.NoError(t, r.Upsert(t.Context(), in))
	assert.NotEmpty(t, in.RepoPassphrase, "first insert with empty passphrase must auto-generate")
	assert.Len(t, in.RepoPassphrase, 64, "32-byte hex passphrase = 64 chars")
}

func TestBackupConfigRepo_RetentionPolicyDefaultsAndUpdates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBackupConfigRepo(db, testKeyring())
	ctx := t.Context()

	require.NoError(t, r.Upsert(ctx, &models.BackupConfig{
		NodeID:         nodeID,
		Enabled:        true,
		RepoURL:        "s3:foo/bar",
		RepoPassphrase: "passphrase",
	}))
	got, err := r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, 7, got.RetentionDailyDays)
	assert.Equal(t, 28, got.RetentionWeeklyDays)
	assert.Equal(t, 90, got.RetentionMonthlyDays)

	require.NoError(t, r.Upsert(ctx, &models.BackupConfig{
		NodeID:               nodeID,
		Enabled:              true,
		RepoURL:              "s3:foo/bar",
		RetentionDailyDays:   14,
		RetentionWeeklyDays:  35,
		RetentionMonthlyDays: 180,
	}))
	got, err = r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, 14, got.RetentionDailyDays)
	assert.Equal(t, 35, got.RetentionWeeklyDays)
	assert.Equal(t, 180, got.RetentionMonthlyDays)
}

func TestBackupConfigRepo_DisableKeepsCredentials(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBackupConfigRepo(db, testKeyring())
	require.NoError(t, r.Upsert(t.Context(), &models.BackupConfig{
		NodeID:         nodeID,
		Enabled:        true,
		RepoURL:        "s3:foo/bar",
		S3AccessKey:    "key",
		S3SecretKey:    "secret",
		RepoPassphrase: "passphrase",
	}))
	require.NoError(t, r.Disable(t.Context(), nodeID))

	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.False(t, got.Enabled)
	assert.Equal(t, "key", got.S3AccessKey)
	assert.Equal(t, "secret", got.S3SecretKey)
	assert.Equal(t, "passphrase", got.RepoPassphrase)
}

func TestBackupRepo_InsertMarkResultListByTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)

	r := repo.NewBackupRepo(db)
	b := &models.Backup{TenantID: tenantID, NodeID: nodeID}
	require.NoError(t, r.Insert(t.Context(), b))
	assert.Equal(t, models.BackupStatusPending, b.Status)
	assert.Equal(t, models.BackupRetentionDaily, b.RetentionClass)

	require.NoError(t, r.MarkResult(t.Context(), b.ID, models.BackupStatusSuccess,
		"snapshot-abc123", "deadbeef", "", 1024))

	list, err := r.ListByTenant(t.Context(), tenantID, 10)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, models.BackupStatusSuccess, list[0].Status)
	assert.Equal(t, "snapshot-abc123", list[0].ResticSnapshotID)
	assert.Equal(t, int64(1024), list[0].Bytes)
	assert.NotNil(t, list[0].FinishedAt)
}

func TestBackupRepo_ListOrdersGloballyByTakenAt(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeA, cleanupA := createTestNode(t, db)
	t.Cleanup(cleanupA)
	nodeB, cleanupB := createTestNode(t, db)
	t.Cleanup(cleanupB)

	tenantA, accountCleanupA := seedBackupTestAccount(t, db, nodeA)
	t.Cleanup(accountCleanupA)
	tenantB, accountCleanupB := seedBackupTestAccount(t, db, nodeB)
	t.Cleanup(accountCleanupB)

	r := repo.NewBackupRepo(db)
	base := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	old := &models.Backup{
		TenantID:         tenantA,
		NodeID:           nodeA,
		Status:           models.BackupStatusSuccess,
		RetentionClass:   models.BackupRetentionDaily,
		ResticSnapshotID: "older-node-a",
		TakenAt:          base,
	}
	require.NoError(t, r.Insert(t.Context(), old))
	fresh := &models.Backup{
		TenantID:         tenantB,
		NodeID:           nodeB,
		Status:           models.BackupStatusSuccess,
		RetentionClass:   models.BackupRetentionDaily,
		ResticSnapshotID: "fresh-node-b",
		TakenAt:          base.Add(time.Hour),
	}
	require.NoError(t, r.Insert(t.Context(), fresh))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM backups WHERE id IN ($1, $2)`, old.ID, fresh.ID)
	})

	list, err := r.List(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, fresh.ID, list[0].ID, "fleet listing must be sorted globally, not by node walk order")
}

func TestBackupRepo_MarkSuccessRequiresSnapshotID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)

	r := repo.NewBackupRepo(db)
	b := &models.Backup{TenantID: tenantID, NodeID: nodeID}
	require.NoError(t, r.Insert(t.Context(), b))

	err := r.MarkResult(t.Context(), b.ID, models.BackupStatusSuccess, "", "deadbeef", "", 1024)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "successful backup requires restic snapshot id")
}

func TestBackupRepo_ListExpiredBoundsByClass(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)

	r := repo.NewBackupRepo(db)
	now := time.Now().UTC()
	old := &models.Backup{
		TenantID:         tenantID,
		NodeID:           nodeID,
		Status:           models.BackupStatusSuccess,
		RetentionClass:   models.BackupRetentionDaily,
		ResticSnapshotID: "old-snap",
		TakenAt:          now.AddDate(0, 0, -30),
	}
	require.NoError(t, r.Insert(t.Context(), old))
	fresh := &models.Backup{
		TenantID:         tenantID,
		NodeID:           nodeID,
		Status:           models.BackupStatusSuccess,
		RetentionClass:   models.BackupRetentionDaily,
		ResticSnapshotID: "fresh-snap",
		TakenAt:          now,
	}
	require.NoError(t, r.Insert(t.Context(), fresh))

	expired, err := r.ListExpired(t.Context(),
		now.AddDate(0, 0, -7),  // daily
		now.AddDate(0, 0, -28), // weekly
		now.AddDate(0, -3, 0),  // monthly
		0,                      // no newest-snapshot floor: this test is about the class bounds
	)
	require.NoError(t, err)

	ids := map[uuid.UUID]bool{}
	for _, b := range expired {
		ids[b.ID] = true
	}
	assert.True(t, ids[old.ID], "30-day-old daily snapshot must be expired")
	assert.False(t, ids[fresh.ID], "fresh snapshot must not be expired")
}

func TestBackupRepo_ListExpiredForNodeScopesByNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeA, cleanupA := createTestNode(t, db)
	t.Cleanup(cleanupA)
	nodeB, cleanupB := createTestNode(t, db)
	t.Cleanup(cleanupB)
	tenantA, accountCleanupA := seedBackupTestAccount(t, db, nodeA)
	t.Cleanup(accountCleanupA)
	tenantB, accountCleanupB := seedBackupTestAccount(t, db, nodeB)
	t.Cleanup(accountCleanupB)

	r := repo.NewBackupRepo(db)
	now := time.Now().UTC()
	oldA := &models.Backup{
		TenantID:         tenantA,
		NodeID:           nodeA,
		Status:           models.BackupStatusSuccess,
		RetentionClass:   models.BackupRetentionDaily,
		ResticSnapshotID: "old-a",
		TakenAt:          now.AddDate(0, 0, -30),
	}
	oldB := &models.Backup{
		TenantID:         tenantB,
		NodeID:           nodeB,
		Status:           models.BackupStatusSuccess,
		RetentionClass:   models.BackupRetentionDaily,
		ResticSnapshotID: "old-b",
		TakenAt:          now.AddDate(0, 0, -30),
	}
	require.NoError(t, r.Insert(t.Context(), oldA))
	require.NoError(t, r.Insert(t.Context(), oldB))

	expired, err := r.ListExpiredForNode(t.Context(), nodeA,
		now.AddDate(0, 0, -7),
		now.AddDate(0, 0, -28),
		now.AddDate(0, -3, 0),
		0, // no newest-snapshot floor: this test is about node scoping
	)
	require.NoError(t, err)

	ids := map[uuid.UUID]bool{}
	for _, b := range expired {
		ids[b.ID] = true
	}
	assert.True(t, ids[oldA.ID])
	assert.False(t, ids[oldB.ID], "node-scoped retention must not forget another node's snapshot")
}

// TestBackupRepo_ListExpiredKeepsNewestSnapshots pins the retention floor: a
// tenant whose backups stopped or kept failing keeps its newest successful
// snapshots even when every one of them is past its class cutoff.
func TestBackupRepo_ListExpiredKeepsNewestSnapshots(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)
	deletedID, deletedCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(deletedCleanup)
	_, err := db.Exec(`UPDATE accounts SET status = 'deleted' WHERE id = $1`, deletedID)
	require.NoError(t, err)

	r := repo.NewBackupRepo(db)
	now := time.Now().UTC()
	insert := func(tenant uuid.UUID, status, snapshot string, daysAgo int) uuid.UUID {
		b := &models.Backup{TenantID: tenant, NodeID: nodeID, Status: status,
			RetentionClass: models.BackupRetentionDaily, ResticSnapshotID: snapshot,
			TakenAt: now.AddDate(0, 0, -daysAgo)}
		require.NoError(t, r.Insert(t.Context(), b))
		return b.ID
	}
	oldest := insert(tenantID, models.BackupStatusSuccess, "snap-40", 40)
	older := insert(tenantID, models.BackupStatusSuccess, "snap-35", 35)
	keptOlder := insert(tenantID, models.BackupStatusSuccess, "snap-30", 30)
	keptNewest := insert(tenantID, models.BackupStatusSuccess, "snap-25", 25)
	// A failed run is not a restore point and must not use up the floor.
	insert(tenantID, models.BackupStatusFailed, "", 1)
	// A deleted tenant is no longer backed up; its snapshots age out.
	deletedSnap := insert(deletedID, models.BackupStatusSuccess, "snap-deleted", 30)

	cutoffs := []time.Time{now.AddDate(0, 0, -7), now.AddDate(0, 0, -28), now.AddDate(0, -3, 0)}
	forNode, err := r.ListExpiredForNode(t.Context(), nodeID, cutoffs[0], cutoffs[1], cutoffs[2], 2)
	require.NoError(t, err)
	global, err := r.ListExpired(t.Context(), cutoffs[0], cutoffs[1], cutoffs[2], 2)
	require.NoError(t, err)
	for name, expired := range map[string][]*models.Backup{"node": forNode, "global": global} {
		ids := map[uuid.UUID]bool{}
		for _, b := range expired {
			ids[b.ID] = true
		}
		assert.True(t, ids[oldest], name)
		assert.True(t, ids[older], name)
		assert.False(t, ids[keptOlder], "%s: the second newest snapshot must be kept", name)
		assert.False(t, ids[keptNewest], "%s: the newest snapshot must be kept", name)
		assert.True(t, ids[deletedSnap], "%s: a deleted tenant's snapshot must expire by age", name)
	}
}

func TestBackupRepo_HeartbeatRefreshesOnlyRunningRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)

	r := repo.NewBackupRepo(db)
	b := &models.Backup{TenantID: tenantID, NodeID: nodeID, Status: models.BackupStatusRunning}
	require.NoError(t, r.Insert(t.Context(), b))
	old := time.Now().UTC().Add(-time.Hour)
	_, err := db.Exec(`UPDATE backups SET heartbeat_at = $2 WHERE id = $1`, b.ID, old)
	require.NoError(t, err)

	require.NoError(t, r.Heartbeat(t.Context(), b.ID))
	var beat time.Time
	require.NoError(t, db.QueryRow(`SELECT heartbeat_at FROM backups WHERE id = $1`, b.ID).Scan(&beat))
	assert.True(t, beat.After(old.Add(30*time.Minute)), "heartbeat must move to now, got %s", beat)

	require.NoError(t, r.MarkResult(t.Context(), b.ID, models.BackupStatusSuccess, "snap-beat", "", "", 1))
	require.ErrorIs(t, r.Heartbeat(t.Context(), b.ID), repo.ErrJobNotRunning,
		"a finished row has no live run to keep alive")
}

func TestBackupRepo_FailStaleRunningTouchesOnlyOrphanedRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)

	now := time.Now().UTC()
	stale, live, done := uuid.New(), uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, restic_snapshot_id, retention_class, status, taken_at, heartbeat_at, finished_at)
		VALUES ($1, $4, $5, '', 'daily', 'running', $6, $6, NULL),
		       ($2, $4, $5, '', 'daily', 'running', $6, $7, NULL),
		       ($3, $4, $5, 'snap-done', 'daily', 'success', $6, $6, $6)`,
		stale, live, done, tenantID, nodeID, now.Add(-time.Hour), now)
	require.NoError(t, err)

	r := repo.NewBackupRepo(db)
	n, err := r.FailStaleRunning(t.Context(), now.Add(-5*time.Minute))
	require.NoError(t, err)
	assert.GreaterOrEqual(t, n, int64(1))

	staleRow, err := r.FindByID(t.Context(), stale)
	require.NoError(t, err)
	assert.Equal(t, models.BackupStatusFailed, staleRow.Status)
	assert.Contains(t, staleRow.Error, "interrupted")
	assert.NotNil(t, staleRow.FinishedAt)

	liveRow, err := r.FindByID(t.Context(), live)
	require.NoError(t, err)
	assert.Equal(t, models.BackupStatusRunning, liveRow.Status, "a run that is still beating is not orphaned")

	doneRow, err := r.FindByID(t.Context(), done)
	require.NoError(t, err)
	assert.Equal(t, models.BackupStatusSuccess, doneRow.Status)
}

func TestBackupRepo_HasRecentSnapshotIgnoresOrphanedRunningRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	tenantID, accountCleanup := seedBackupTestAccount(t, db, nodeID)
	t.Cleanup(accountCleanup)

	now := time.Now().UTC()
	dayStart := now.Add(-2 * time.Hour)
	liveAfter := now.Add(-5 * time.Minute)
	id := uuid.New()
	_, err := db.Exec(`INSERT INTO backups
		(id, tenant_id, node_id, retention_class, status, taken_at, heartbeat_at)
		VALUES ($1, $2, $3, 'daily', 'running', $4, $4)`,
		id, tenantID, nodeID, now.Add(-time.Hour))
	require.NoError(t, err)

	r := repo.NewBackupRepo(db)
	found, err := r.HasRecentSnapshot(t.Context(), tenantID, models.BackupRetentionDaily, dayStart, liveAfter)
	require.NoError(t, err)
	assert.False(t, found, "a running row nobody is beating for must not suppress today's backup")

	_, err = db.Exec(`UPDATE backups SET heartbeat_at = $2 WHERE id = $1`, id, now)
	require.NoError(t, err)
	found, err = r.HasRecentSnapshot(t.Context(), tenantID, models.BackupRetentionDaily, dayStart, liveAfter)
	require.NoError(t, err)
	assert.True(t, found, "a live run still suppresses a duplicate")
}
