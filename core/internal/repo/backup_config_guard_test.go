package repo_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestBackupConfigRepo_ConcurrentFirstSave(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, change := range []string{"empty credentials", "passphrase", "repository URL"} {
		t.Run(change, func(t *testing.T) {
			db := openTestDB(t)
			t.Cleanup(func() { assert.NoError(t, db.Close()) })
			nodeID, cleanup := createTestNode(t, db)
			t.Cleanup(cleanup)
			tenantID, cleanupAccount := seedBackupTestAccount(t, db, nodeID)
			t.Cleanup(cleanupAccount)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			r := repo.NewBackupConfigRepo(db, testKeyring())
			first, firstPID := backupConfigTestTx(t, ctx, db)
			initial := &models.BackupConfig{NodeID: nodeID, Enabled: true,
				RepoURL: "s3:example.test/backups", S3AccessKey: uuid.NewString(), S3SecretKey: uuid.NewString()}
			require.NoError(t, r.WithDB(first).Upsert(ctx, initial))
			require.NotEmpty(t, initial.RepoPassphrase)
			require.NoError(t, repo.NewBackupRepo(first).Insert(ctx, &models.Backup{
				TenantID: tenantID, NodeID: nodeID, Status: models.BackupStatusSuccess, ResticSnapshotID: "snap-first-save",
			}))

			second, secondPID := backupConfigTestTx(t, ctx, db)
			next := &models.BackupConfig{NodeID: nodeID, Enabled: true, RepoURL: initial.RepoURL, RetentionDailyDays: 14}
			switch change {
			case "passphrase":
				next.RepoPassphrase = uuid.NewString()
			case "repository URL":
				next.RepoURL = "s3:example.test/other"
			}
			done := make(chan error, 1)
			go func() { done <- r.WithDB(second).Upsert(ctx, next) }()
			waitForBackupConfigLock(t, ctx, db, firstPID, secondPID)
			require.NoError(t, first.Commit())
			err := <-done
			if change == "empty credentials" {
				require.NoError(t, err)
				require.NoError(t, second.Commit())
			} else {
				require.ErrorIs(t, err, repo.ErrBackupRepoHasSnapshots)
				require.NoError(t, second.Rollback())
			}

			got, err := r.Get(ctx, nodeID)
			require.NoError(t, err)
			assert.Equal(t, initial.RepoURL, got.RepoURL)
			assert.Equal(t, initial.RepoPassphrase, got.RepoPassphrase)
			assert.Equal(t, initial.S3AccessKey, got.S3AccessKey)
			assert.Equal(t, initial.S3SecretKey, got.S3SecretKey)
			if change == "empty credentials" {
				assert.Equal(t, 14, got.RetentionDailyDays)
			} else {
				assert.Equal(t, initial.RetentionDailyDays, got.RetentionDailyDays)
			}
		})
	}
}

func TestBackupConfigRepo_RekeyGuardTracksAllWork(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tc := range []struct {
		name     string
		status   string
		snapshot string
		queued   bool
		blocked  bool
	}{
		{name: "pending backup", status: models.BackupStatusPending, blocked: true},
		{name: "running backup", status: models.BackupStatusRunning, blocked: true},
		{name: "failed backup with snapshot", status: models.BackupStatusFailed, snapshot: "snap-failed", blocked: true},
		{name: "queued forget", queued: true, blocked: true},
		{name: "failed backup without snapshot", status: models.BackupStatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			t.Cleanup(func() { assert.NoError(t, db.Close()) })
			nodeID, cleanup := createTestNode(t, db)
			t.Cleanup(cleanup)
			tenantID, cleanupAccount := seedBackupTestAccount(t, db, nodeID)
			t.Cleanup(cleanupAccount)
			r := repo.NewBackupConfigRepo(db, testKeyring())
			ctx := t.Context()
			initial := &models.BackupConfig{NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/backups"}
			require.NoError(t, r.Upsert(ctx, initial))
			catalog := repo.NewBackupRepo(db)
			if tc.queued {
				require.NoError(t, catalog.QueueForget(ctx, nodeID, tenantID, "snap-queued"))
			} else {
				require.NoError(t, catalog.Insert(ctx, &models.Backup{
					TenantID: tenantID, NodeID: nodeID, Status: tc.status, ResticSnapshotID: tc.snapshot,
				}))
			}
			for _, change := range []string{"passphrase", "repository URL"} {
				before, err := r.Get(ctx, nodeID)
				require.NoError(t, err)
				next := *before
				if change == "passphrase" {
					next.RepoPassphrase = uuid.NewString()
				} else {
					next.RepoURL = "s3:example.test/other"
					next.RepoPassphrase = ""
				}
				err = r.Upsert(ctx, &next)
				if tc.blocked {
					require.ErrorIs(t, err, repo.ErrBackupRepoHasSnapshots, change)
					got, err := r.Get(ctx, nodeID)
					require.NoError(t, err)
					assert.Equal(t, before, got, "a refused save must leave every field unchanged")
				} else {
					require.NoError(t, err, change)
					got, err := r.Get(ctx, nodeID)
					require.NoError(t, err)
					assert.Equal(t, next.RepoURL, got.RepoURL)
					if change == "passphrase" {
						assert.Equal(t, next.RepoPassphrase, got.RepoPassphrase)
					} else {
						assert.Equal(t, before.RepoPassphrase, got.RepoPassphrase)
					}
				}
			}
		})
	}
}

func TestBackupConfigRepo_UpsertRechecksAfterHandoff(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, queued := range []bool{false, true} {
		name := "catalog snapshot"
		if queued {
			name = "queued forget"
		}
		t.Run(name, func(t *testing.T) {
			db := openTestDB(t)
			t.Cleanup(func() { assert.NoError(t, db.Close()) })
			nodeID, cleanup := createTestNode(t, db)
			t.Cleanup(cleanup)
			sourceID, cleanupSource := createTestNode(t, db)
			t.Cleanup(cleanupSource)
			tenantID, cleanupAccount := seedBackupTestAccount(t, db, sourceID)
			t.Cleanup(cleanupAccount)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			r := repo.NewBackupConfigRepo(db, testKeyring())
			initial := &models.BackupConfig{NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/backups"}
			require.NoError(t, r.Upsert(ctx, initial))
			catalog := repo.NewBackupRepo(db)
			if queued {
				require.NoError(t, catalog.QueueForget(ctx, sourceID, tenantID, "snap-handoff"))
			} else {
				require.NoError(t, catalog.Insert(ctx, &models.Backup{
					TenantID: tenantID, NodeID: sourceID, Status: models.BackupStatusSuccess, ResticSnapshotID: "snap-handoff",
				}))
			}
			handoff, handoffPID := backupConfigTestTx(t, ctx, db)
			_, err := r.WithDB(handoff).GetLocked(ctx, nodeID)
			require.NoError(t, err)
			writer, writerPID := backupConfigTestTx(t, ctx, db)
			next := &models.BackupConfig{NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/other"}
			done := make(chan error, 1)
			go func() { done <- r.WithDB(writer).Upsert(ctx, next) }()
			waitForBackupConfigLock(t, ctx, db, handoffPID, writerPID)
			require.NoError(t, repo.NewBackupRepo(handoff).MoveNodeSnapshots(ctx, sourceID, nodeID))
			require.NoError(t, handoff.Commit())
			require.ErrorIs(t, <-done, repo.ErrBackupRepoHasSnapshots)
			require.NoError(t, writer.Rollback())
			got, err := r.Get(ctx, nodeID)
			require.NoError(t, err)
			assert.Equal(t, initial.RepoURL, got.RepoURL)
			assert.Equal(t, initial.RepoPassphrase, got.RepoPassphrase)
			count, err := catalog.CountNodeSnapshots(ctx, nodeID)
			require.NoError(t, err)
			assert.Equal(t, 1, count)
		})
	}
}

func TestBackupConfigRepo_GetLockedRefusesConcurrentSave(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r := repo.NewBackupConfigRepo(db, testKeyring())
	initial := &models.BackupConfig{NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/backups"}
	require.NoError(t, r.Upsert(ctx, initial))
	writer, _ := backupConfigTestTx(t, ctx, db)
	next := &models.BackupConfig{NodeID: nodeID, Enabled: true, RepoURL: "s3:example.test/other"}
	require.NoError(t, r.WithDB(writer).Upsert(ctx, next))
	reader, _ := backupConfigTestTx(t, ctx, db)
	_, err := r.WithDB(reader).GetLocked(ctx, nodeID)
	var pgErr *pq.Error
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "55P03", string(pgErr.Code), "a handoff must fail immediately instead of reading stale settings")
	require.NoError(t, reader.Rollback())
	require.NoError(t, writer.Commit())
	retry, _ := backupConfigTestTx(t, ctx, db)
	got, err := r.WithDB(retry).GetLocked(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, next.RepoURL, got.RepoURL)
	assert.Equal(t, initial.RepoPassphrase, got.RepoPassphrase)
}

func TestBackupConfigRepo_FirstSaveRollsBackOnEncryptionFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	keyring, err := crypto.NewKeyring("", "")
	require.NoError(t, err)
	r := repo.NewBackupConfigRepo(db, keyring)
	err = r.Upsert(t.Context(), &models.BackupConfig{NodeID: nodeID, RepoURL: "s3:example.test/backups"})
	require.ErrorContains(t, err, "encrypt backup repo_passphrase")
	_, err = r.Get(t.Context(), nodeID)
	require.ErrorIs(t, err, repo.ErrBackupConfigNotFound, "a failed first save must not leave an empty config")
	r = repo.NewBackupConfigRepo(db, testKeyring())
	retry := &models.BackupConfig{NodeID: nodeID, RepoURL: "s3:example.test/backups"}
	require.NoError(t, r.Upsert(t.Context(), retry))
	got, err := r.Get(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotEmpty(t, got.RepoPassphrase)
	assert.Equal(t, retry.RepoPassphrase, got.RepoPassphrase)
}

func backupConfigTestTx(t *testing.T, ctx context.Context, db *sql.DB) (*sql.Tx, int) {
	t.Helper()
	// Only the cleanup ends the transaction. Bound to ctx, which the test
	// cancels on return, database/sql would roll it back concurrently and the
	// cleanup's Rollback could see a connection lib/pq has marked bad.
	tx, err := db.BeginTx(context.WithoutCancel(ctx), nil)
	require.NoError(t, err)
	t.Cleanup(func() {
		if err := tx.Rollback(); err != sql.ErrTxDone {
			assert.NoError(t, err)
		}
	})
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	return tx, pid
}

func waitForBackupConfigLock(t *testing.T, ctx context.Context, db *sql.DB, blocker, waiter int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT $1 = ANY(pg_blocking_pids($2))`, blocker, waiter).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond, "the config writer must wait for the competing transaction")
}
