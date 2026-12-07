package repo_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDbClusterMigrationRepo_Lifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()

	clusters := repo.NewDbClusterRepo(db)
	cluster := newTestCluster("ha-mig-" + uuid.NewString()[:8])
	if err := clusters.Create(t.Context(), cluster); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()

	dbRepo := repo.NewDatabaseRepo(db)
	dbRow := &models.Database{AccountID: accountID, Name: claimName("pg_app"), Engine: "postgresql", Username: claimName("pg_u")}
	if err := dbRepo.Create(t.Context(), dbRow); err != nil {
		t.Fatalf("create database: %v", err)
	}

	r := repo.NewDbClusterMigrationRepo(db)
	m := &models.DbClusterMigration{AccountID: accountID, TargetClusterID: cluster.ID, ReactivateAccount: true}
	if err := r.InsertRunning(t.Context(), m, time.Now().UTC().Add(-5*time.Minute)); err != nil {
		t.Fatalf("insert migration: %v", err)
	}
	if m.ID == uuid.Nil {
		t.Fatal("insert did not populate id")
	}
	if m.Status != models.DbClusterMigrationStatusRunning || m.Phase != models.DbClusterMigrationPhaseValidating {
		t.Fatalf("defaults wrong: status=%q phase=%q", m.Status, m.Phase)
	}

	// FindByID with no per-db rows yet.
	got, err := r.FindByID(t.Context(), m.ID)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if len(got.Databases) != 0 {
		t.Fatalf("expected no db rows, got %d", len(got.Databases))
	}

	if err := r.UpdatePhase(t.Context(), m.ID, m.RunID, models.DbClusterMigrationPhaseExporting); err != nil {
		t.Fatalf("update phase: %v", err)
	}

	// Per-db progress upsert (insert then update).
	d := &models.DbClusterMigrationDatabase{
		MigrationID: m.ID, DatabaseID: dbRow.ID,
		Phase: models.DbClusterMigrationDBPhaseExporting,
	}
	if err := r.UpsertDatabase(t.Context(), m.RunID, d); err != nil {
		t.Fatalf("upsert db: %v", err)
	}
	d.Phase = models.DbClusterMigrationDBPhaseCompleted
	d.Bytes = 4096
	if err := r.UpsertDatabase(t.Context(), m.RunID, d); err != nil {
		t.Fatalf("upsert db update: %v", err)
	}

	got, err = r.FindByID(t.Context(), m.ID)
	if err != nil {
		t.Fatalf("find after upsert: %v", err)
	}
	if got.Phase != models.DbClusterMigrationPhaseExporting || !got.ReactivateAccount {
		t.Fatalf("migration state wrong: phase=%q reactivate=%t", got.Phase, got.ReactivateAccount)
	}
	if len(got.Databases) != 1 || got.Databases[0].Phase != models.DbClusterMigrationDBPhaseCompleted || got.Databases[0].Bytes != 4096 {
		t.Fatalf("db progress wrong: %+v", got.Databases)
	}

	incomplete, err := r.FindLatestIncompleteForAccount(t.Context(), accountID, cluster.ID)
	if err != nil {
		t.Fatalf("find latest incomplete: %v", err)
	}
	if incomplete.ID != m.ID || len(incomplete.Databases) != 1 {
		t.Fatalf("latest incomplete wrong: %+v", incomplete)
	}

	if err := r.MarkSucceeded(t.Context(), m.ID, m.RunID); err != nil {
		t.Fatalf("mark succeeded: %v", err)
	}
	got, _ = r.FindByID(t.Context(), m.ID)
	if got.Status != models.DbClusterMigrationStatusSuccess || got.Phase != models.DbClusterMigrationPhaseCompleted {
		t.Fatalf("succeeded state wrong: status=%q phase=%q", got.Status, got.Phase)
	}
	if got.FinishedAt == nil {
		t.Fatal("finished_at should be set on success")
	}
	require.ErrorIs(t, r.MarkRunning(t.Context(), got, time.Now().Add(-5*time.Minute)), repo.ErrDbClusterMigrationInProgress,
		"a request that read the row before completion must not reopen it")
	require.ErrorIs(t, r.MarkFailed(t.Context(), m.ID, m.RunID, m.Phase, "late failure"), repo.ErrJobNotRunning)
	if _, err := r.FindLatestIncompleteForAccount(t.Context(), accountID, cluster.ID); !errors.Is(err, repo.ErrDbClusterMigrationNotFound) {
		t.Fatalf("latest incomplete should ignore success, got %v", err)
	}

	failed := &models.DbClusterMigration{AccountID: accountID, TargetClusterID: cluster.ID}
	if err := r.InsertRunning(t.Context(), failed, time.Now().UTC().Add(-5*time.Minute)); err != nil {
		t.Fatalf("insert failed migration: %v", err)
	}
	if err := r.MarkFailed(t.Context(), failed.ID, failed.RunID, models.DbClusterMigrationPhaseImporting, "boom"); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	incomplete, err = r.FindLatestIncompleteForAccount(t.Context(), accountID, cluster.ID)
	if err != nil {
		t.Fatalf("find failed incomplete: %v", err)
	}
	if incomplete.ID != failed.ID || incomplete.Status != models.DbClusterMigrationStatusFailed {
		t.Fatalf("failed incomplete wrong: %+v", incomplete)
	}
	oldRunID := failed.RunID
	if err := r.MarkRunning(t.Context(), failed, time.Now().UTC().Add(-5*time.Minute)); err != nil {
		t.Fatalf("mark running: %v", err)
	}
	require.NotEqual(t, oldRunID, failed.RunID, "each retry needs a distinct owner")
	require.ErrorIs(t, r.Heartbeat(t.Context(), failed.ID, oldRunID), repo.ErrJobNotRunning)
	require.ErrorIs(t, r.UpdatePhase(t.Context(), failed.ID, oldRunID, models.DbClusterMigrationPhaseResuming), repo.ErrJobNotRunning)
	require.ErrorIs(t, r.MarkFailed(t.Context(), failed.ID, oldRunID, failed.Phase, "late failure"), repo.ErrJobNotRunning)
	require.ErrorIs(t, r.MarkSucceeded(t.Context(), failed.ID, oldRunID), repo.ErrJobNotRunning)
	old := *failed
	old.RunID = oldRunID
	require.ErrorIs(t, r.MoveAccountToCluster(t.Context(), &old), repo.ErrJobNotRunning)
	var clusterID uuid.NullUUID
	require.NoError(t, db.QueryRow(`SELECT db_cluster_id FROM accounts WHERE id = $1`, failed.AccountID).Scan(&clusterID))
	require.False(t, clusterID.Valid, "the old worker must not move the successor's account")
	require.ErrorIs(t, r.UpsertDatabase(t.Context(), oldRunID, &models.DbClusterMigrationDatabase{
		MigrationID: failed.ID, DatabaseID: dbRow.ID, Phase: models.DbClusterMigrationDBPhaseFailed,
	}), repo.ErrJobNotRunning)
	got, err = r.FindByID(t.Context(), failed.ID)
	if err != nil {
		t.Fatalf("find running: %v", err)
	}
	if got.Status != models.DbClusterMigrationStatusRunning || got.Error != "" || got.FinishedAt != nil {
		t.Fatalf("running state wrong: %+v", got)
	}

	list, total, err := r.List(t.Context(), 50, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if total < 1 || len(list) < 1 {
		t.Fatalf("list empty: total=%d len=%d", total, len(list))
	}

	// Unknown id -> not found.
	if _, err := r.FindByID(t.Context(), uuid.New()); !errors.Is(err, repo.ErrDbClusterMigrationNotFound) {
		t.Fatalf("unknown id: want ErrDbClusterMigrationNotFound, got %v", err)
	}
	if err := r.MarkSucceeded(t.Context(), uuid.New(), uuid.New()); !errors.Is(err, repo.ErrJobNotRunning) {
		t.Fatalf("mark unknown: want ErrJobNotRunning, got %v", err)
	}
}
