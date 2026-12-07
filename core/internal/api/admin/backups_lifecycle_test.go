package admin

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestRestoreBackupRejectsUnrestorableCatalogBeforeSuspend(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openAdminBackupLifecycleDB(t)

	nodeID := seedAdminBackupLifecycleNode(t, db)
	owner := seedAdminBackupLifecycleUser(t, db, models.RoleOwner)
	user := seedAdminBackupLifecycleUser(t, db, models.RoleAccount)
	account := &models.Account{
		UserID:     user.ID,
		ResellerID: owner.ID,
		NodeID:     &nodeID,
		MainDomain: "restore-" + uuid.NewString()[:8] + ".test",
		HomeDir:    "/home/" + user.Username,
		Status:     models.StatusActive,
	}
	require.NoError(t, repo.NewAccountRepo(db).Create(t.Context(), account))

	catalog := &models.Backup{
		TenantID:       account.ID,
		NodeID:         nodeID,
		Status:         models.BackupStatusFailed,
		Error:          "previous backup failed",
		RetentionClass: models.BackupRetentionDaily,
	}
	require.NoError(t, repo.NewBackupRepo(db).Insert(t.Context(), catalog))
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM backups WHERE id = $1", catalog.ID)
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", account.ID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", owner.ID, user.ID)
		_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", nodeID)
	})

	h := &Handler{
		db:         db,
		backups:    repo.NewBackupRepo(db),
		accounts:   repo.NewAccountRepo(db),
		users:      repo.NewUserRepo(db),
		accountSvc: service.NewAccountService(db, nil, nil),
		backupSvc:  service.NewBackupService(db, nil, nil, nil),
		jobs:       service.NewBackgroundJobs(nil),
	}
	r := chi.NewRouter()
	r.Post("/backups/{id}/restore", h.RestoreBackup)
	req := httptest.NewRequest(http.MethodPost, "/backups/"+catalog.ID.String()+"/restore",
		strings.NewReader(`{"auto_suspend":true,"auto_resume":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "backup_not_restorable")

	got, err := repo.NewAccountRepo(db).FindByID(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.StatusActive, got.Status)
}

func TestRestoreBackupRejectsClusterMigration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openAdminBackupLifecycleDB(t)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	nodeID := seedAdminBackupLifecycleNode(t, db)
	owner := seedAdminBackupLifecycleUser(t, db, models.RoleOwner)
	user := seedAdminBackupLifecycleUser(t, db, models.RoleAccount)
	account := &models.Account{UserID: user.ID, ResellerID: owner.ID, NodeID: &nodeID,
		MainDomain: "restore-" + uuid.NewString() + ".test", HomeDir: "/home/" + user.Username, Status: models.StatusActive}
	require.NoError(t, repo.NewAccountRepo(db).Create(t.Context(), account))
	cluster := &models.DbCluster{Name: "restore-" + uuid.NewString(), Engine: models.DbClusterEnginePostgreSQL,
		EndpointHost: "192.0.2.40", WritePort: 5000, ReadPort: 5001, SyncMode: models.DbClusterSyncModeOn,
		EtcdTopology: models.DbClusterEtcdDedicated, Status: models.DbClusterStatusActive}
	require.NoError(t, repo.NewDbClusterRepo(db).Create(t.Context(), cluster))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, account.ID)
		_, _ = db.Exec(`DELETE FROM db_clusters WHERE id = $1`, cluster.ID)
		_, _ = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, owner.ID, user.ID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID)
	})
	_, err := db.Exec(`INSERT INTO db_cluster_migrations (account_id, target_cluster_id, status, phase)
		VALUES ($1, $2, 'running', 'exporting')`, account.ID, cluster.ID)
	require.NoError(t, err)
	catalog := &models.Backup{TenantID: account.ID, NodeID: nodeID, Status: models.BackupStatusSuccess,
		ResticSnapshotID: "snapshot", RetentionClass: models.BackupRetentionDaily}
	require.NoError(t, repo.NewBackupRepo(db).Insert(t.Context(), catalog))
	h := &Handler{db: db, accountSvc: service.NewAccountService(db, nil, nil),
		backupSvc: service.NewBackupService(db, nil, nil, nil), jobs: service.NewBackgroundJobs(nil)}
	r := chi.NewRouter()
	r.Post("/backups/{id}/restore", h.RestoreBackup)
	req := httptest.NewRequest(http.MethodPost, "/backups/"+catalog.ID.String()+"/restore",
		strings.NewReader(`{"auto_suspend":true}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "db_cluster_migration_in_progress")
	var status string
	require.NoError(t, db.QueryRow(`SELECT status FROM accounts WHERE id = $1`, account.ID).Scan(&status))
	assert.Equal(t, models.StatusActive, status)
}

func openAdminBackupLifecycleDB(t *testing.T) *sql.DB {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}
	return db
}

func seedAdminBackupLifecycleNode(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	node := &models.Node{
		Name:        "restore-" + uuid.NewString()[:8],
		Hostname:    "restore-" + uuid.NewString()[:8] + ".test",
		IPAddress:   "10.0.0.2",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 10,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	return node.ID
}

func seedAdminBackupLifecycleUser(t *testing.T, db *sql.DB, role string) *models.User {
	t.Helper()
	suffix := uuid.NewString()[:8]
	user := &models.User{
		Email:        "restore-" + suffix + "@test.local",
		Username:     "restore-" + suffix,
		PasswordHash: "x",
		Role:         role,
		DisplayName:  "Restore " + suffix,
		Status:       models.StatusActive,
	}
	require.NoError(t, repo.NewUserRepo(db).Create(t.Context(), user))
	return user
}
