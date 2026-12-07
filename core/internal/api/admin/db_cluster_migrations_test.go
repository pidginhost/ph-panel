package admin_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestMigrateAccountToCluster_InvalidAccountID(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Post("/accounts/{id}/db-cluster-migrate", h.MigrateAccountToCluster)

	w := doRequest(t, r, "", "POST", "/accounts/not-a-uuid/db-cluster-migrate", map[string]any{
		"target_cluster_id": uuid.NewString(),
	})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

func TestMigrateAccountToCluster_MissingTargetCluster(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Post("/accounts/{id}/db-cluster-migrate", h.MigrateAccountToCluster)

	w := doRequest(t, r, "", "POST", "/accounts/"+uuid.NewString()+"/db-cluster-migrate", map[string]any{})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

func TestGetDbClusterMigration_InvalidID(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Get("/db-cluster-migrations/{id}", h.GetDbClusterMigration)

	w := doRequest(t, r, "", "GET", "/db-cluster-migrations/not-a-uuid", nil)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

func TestGetDbClusterMigration_DatabaseError(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Get("/db-cluster-migrations/{id}", h.GetDbClusterMigration)

	w := doRequest(t, r, "", "GET", "/db-cluster-migrations/"+uuid.NewString(), nil)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
}

func TestListDbClusterMigrations_DatabaseError(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Get("/db-cluster-migrations", h.ListDbClusterMigrations)

	w := doRequest(t, r, "", "GET", "/db-cluster-migrations", nil)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
}

// seedClusterMoveFixture seeds an active account on a node whose agent
// refuses connections, one PostgreSQL database, and an active target
// cluster.
func seedClusterMoveFixture(t *testing.T, db *sql.DB) (accountID, userID, nodeID, clusterID uuid.UUID) {
	t.Helper()
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	f := seedMigrationFixture(t, db, repo.NewBackupConfigRepo(db, keyring))
	require.NoError(t, repo.NewDatabaseRepo(db).Create(t.Context(), &models.Database{
		AccountID: f.accountID, Name: "pg_move", Engine: models.DbClusterEnginePostgreSQL, Username: "pg_move_u",
	}))
	cluster := &models.DbCluster{
		Name:         "move-" + uuid.NewString()[:8],
		Engine:       models.DbClusterEnginePostgreSQL,
		EndpointHost: "192.0.2.40",
		WritePort:    5000,
		ReadPort:     5001,
		SyncMode:     models.DbClusterSyncModeOn,
		EtcdTopology: models.DbClusterEtcdDedicated,
		Status:       models.DbClusterStatusActive,
	}
	_, err = db.Exec(`UPDATE nodes SET postgresql_enabled = true WHERE id IN ($1, $2)`, f.sourceNodeID, f.destNodeID)
	require.NoError(t, err)
	clusters := repo.NewDbClusterRepo(db)
	require.NoError(t, clusters.Create(t.Context(), cluster))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM db_cluster_migration_databases WHERE migration_id IN (SELECT id FROM db_cluster_migrations WHERE account_id = $1)`, f.accountID)
		_, _ = db.Exec(`DELETE FROM db_cluster_migrations WHERE account_id = $1`, f.accountID)
		_, _ = db.Exec(`DELETE FROM databases WHERE account_id = $1`, f.accountID)
		_, _ = db.Exec(`DELETE FROM db_cluster_members WHERE cluster_id = $1`, cluster.ID)
		_, _ = db.Exec(`UPDATE accounts SET db_cluster_id = NULL WHERE id = $1`, f.accountID)
		_, _ = db.Exec(`UPDATE nodes SET db_cluster_id = NULL WHERE db_cluster_id = $1`, cluster.ID)
		_, _ = db.Exec(`DELETE FROM db_clusters WHERE id = $1`, cluster.ID)
	})
	require.NoError(t, clusters.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID: cluster.ID, NodeID: f.destNodeID, PatroniName: "pg-1",
		RestURL: "http://192.0.2.41:8008", Role: models.DbClusterMemberRoleLeader,
	}))
	return f.accountID, f.userID, f.sourceNodeID, cluster.ID
}

func TestMigrateAccountToCluster_AcceptsThenRollsBackInTheBackground(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, _ := setupTestRouter(t)
	accountID, _, _, clusterID := seedClusterMoveFixture(t, db)
	jobs := service.NewBackgroundJobs(nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		assert.NoError(t, jobs.Shutdown(ctx))
	})
	h := newDbClusterHandlerForDB(t, db).WithJobs(jobs)
	r := chi.NewRouter()
	r.Post("/accounts/{id}/db-cluster-migrate", h.MigrateAccountToCluster)

	w := doRequest(t, r, "", "POST", "/accounts/"+accountID.String()+"/db-cluster-migrate", map[string]any{
		"target_cluster_id": clusterID.String(),
	})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var resp struct {
		Data struct {
			Migration models.DbClusterMigration `json:"migration"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, models.DbClusterMigrationStatusRunning, resp.Data.Migration.Status)

	// The source agent refuses the export, so the job rolls back.
	migrations := repo.NewDbClusterMigrationRepo(db)
	require.Eventually(t, func() bool {
		row, err := migrations.FindByID(context.Background(), resp.Data.Migration.ID)
		return err == nil && row.Status == models.DbClusterMigrationStatusFailed
	}, 60*time.Second, 50*time.Millisecond)
	var accountStatus, userStatus string
	require.NoError(t, db.QueryRow(`SELECT a.status, u.status FROM accounts a JOIN users u ON u.id = a.user_id WHERE a.id = $1`,
		accountID).Scan(&accountStatus, &userStatus))
	assert.Equal(t, models.StatusActive, accountStatus)
	assert.Equal(t, models.StatusActive, userStatus)
}

func TestMigrateAccountToCluster_RefusesWhileAnotherRunIsLive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, _ := setupTestRouter(t)
	accountID, _, nodeID, clusterID := seedClusterMoveFixture(t, db)
	_, err := db.Exec(`INSERT INTO db_cluster_migrations (account_id, target_cluster_id, source_node_id, status, phase)
		VALUES ($1, $2, $3, 'running', 'exporting')`, accountID, clusterID, nodeID)
	require.NoError(t, err)
	h := newDbClusterHandlerForDB(t, db).WithJobs(service.NewBackgroundJobs(nil))
	r := chi.NewRouter()
	r.Post("/accounts/{id}/db-cluster-migrate", h.MigrateAccountToCluster)

	w := doRequest(t, r, "", "POST", "/accounts/"+accountID.String()+"/db-cluster-migrate", map[string]any{
		"target_cluster_id": clusterID.String(),
	})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "db_cluster_migration_in_progress")
}
