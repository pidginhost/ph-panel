package admin_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// heldRestoreAgent completes a restore once the test releases it.
type heldRestoreAgent struct {
	agentv1.UnimplementedProvisioningServiceServer
	release chan struct{}
}

func (a *heldRestoreAgent) RestoreTenant(ctx context.Context, _ *agentv1.RestoreTenantRequest) (*agentv1.RestoreTenantResult, error) {
	select {
	case <-a.release:
		return &agentv1.RestoreTenantResult{Success: true, Message: "ok"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type adminRestoreFixture struct {
	router   *chi.Mux
	db       *sql.DB
	token    string
	f        migrationFixture
	backupID uuid.UUID
}

func newAdminRestoreFixture(t *testing.T, agent *heldRestoreAgent) adminRestoreFixture {
	t.Helper()
	_, db, ownerID := setupTestRouter(t)
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	configs := repo.NewBackupConfigRepo(db, keyring)
	f := seedMigrationFixture(t, db, configs)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, f.accountID) })
	backupID := uuid.New()
	_, err = db.Exec(`INSERT INTO backups (id, tenant_id, node_id, restic_snapshot_id, retention_class, status)
		VALUES ($1, $2, $3, 'snap-admin-restore', 'daily', 'success')`, backupID, f.accountID, f.sourceNodeID)
	require.NoError(t, err)

	backupSvc := service.NewBackupService(db, nil, nil, configs)
	backupSvc.WithDialer(startMigrationAgent(t, agent))
	jobs := service.NewBackgroundJobs(nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		assert.NoError(t, jobs.Shutdown(ctx))
	})

	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, repo.NewUserRepo(db), nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	cfg := &config.Config{EncryptionKey: migrateTestEncryptionKey, HeartbeatStaleAfter: 30 * time.Second}
	admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil).
		WithBackups(configs, repo.NewBackupRepo(db), backupSvc, nil).
		WithJobs(jobs).
		Routes(r)
	return adminRestoreFixture{router: r, db: db, token: ownerToken(t, ownerID), f: f, backupID: backupID}
}

func (a adminRestoreFixture) post(t *testing.T, body map[string]bool) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/backups/"+a.backupID.String()+"/restore", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+a.token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	a.router.ServeHTTP(rec, req)
	return rec
}

func TestRestoreBackup_AdminRunsRestoreInBackground(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	agent := &heldRestoreAgent{release: make(chan struct{})}
	a := newAdminRestoreFixture(t, agent)

	rec := a.post(t, map[string]bool{"auto_suspend": true, "auto_resume": true})
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var resp struct {
		Data struct {
			Restore models.BackupRestore `json:"restore"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	restoreID := resp.Data.Restore.ID
	assert.Equal(t, models.BackupRestoreStatusRunning, resp.Data.Restore.Status)

	second := a.post(t, map[string]bool{"auto_suspend": true, "auto_resume": true})
	assert.Equal(t, http.StatusConflict, second.Code, second.Body.String())
	assert.Contains(t, second.Body.String(), "restore_in_progress")

	close(agent.release)
	restores := repo.NewBackupRestoreRepo(a.db)
	require.Eventually(t, func() bool {
		row, err := restores.FindByID(context.Background(), restoreID)
		return err == nil && row.Status == models.BackupRestoreStatusSuccess
	}, 30*time.Second, 50*time.Millisecond)
	var accountStatus, userStatus string
	require.NoError(t, a.db.QueryRow(`SELECT a.status, u.status FROM accounts a JOIN users u ON u.id = a.user_id WHERE a.id = $1`,
		a.f.accountID).Scan(&accountStatus, &userStatus))
	assert.Equal(t, models.StatusActive, accountStatus)
	assert.Equal(t, models.StatusActive, userStatus)
}

func TestRestoreBackup_AdminRefusesActiveTenantWithoutAutoSuspend(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	agent := &heldRestoreAgent{release: make(chan struct{})}
	t.Cleanup(func() { close(agent.release) })
	a := newAdminRestoreFixture(t, agent)

	rec := a.post(t, map[string]bool{})
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	var running int
	require.NoError(t, a.db.QueryRow(`SELECT COUNT(*) FROM backup_restores WHERE tenant_id = $1`, a.f.accountID).Scan(&running))
	assert.Zero(t, running)
}

func TestListBackups_IncludesLatestRestoreOutcome(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	a := newAdminRestoreFixture(t, &heldRestoreAgent{release: make(chan struct{})})
	restores := repo.NewBackupRestoreRepo(a.db)
	var latest *models.BackupRestore
	for _, phase := range []string{models.BackupRestorePhaseSuspending, models.BackupRestorePhaseResuming} {
		latest = &models.BackupRestore{TenantID: a.f.accountID, BackupID: &a.backupID, SnapshotID: "snap-admin-restore"}
		require.NoError(t, restores.InsertRunning(t.Context(), latest, time.Now().Add(-service.JobStaleAfter)))
		require.NoError(t, restores.Finish(t.Context(), latest.ID, models.BackupRestoreStatusFailed, phase, "agent unavailable", true))
	}
	req := httptest.NewRequest(http.MethodGet, "/backups?account_id="+a.f.accountID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+a.token)
	rec := httptest.NewRecorder()
	a.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var rows []struct {
		models.Backup
		LastRestore *models.BackupRestore `json:"last_restore"`
	}
	decodeData(t, rec.Body.Bytes(), &rows)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].LastRestore)
	assert.Equal(t, latest.ID, rows[0].LastRestore.ID)
	assert.Equal(t, models.BackupRestorePhaseResuming, rows[0].LastRestore.Phase)
	assert.Equal(t, "agent unavailable", rows[0].LastRestore.Error)
}
