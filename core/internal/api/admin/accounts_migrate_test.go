package admin_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

const migrateTestEncryptionKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// migrationAgent is the agent both nodes talk to. The backup waits for the
// test to let it finish, the destination accepts its provisioning, and the
// restore on the destination fails before it touches anything.
type migrationAgent struct {
	agentv1.UnimplementedProvisioningServiceServer
	backupEntered chan struct{}
	releaseBackup chan struct{}
}

func (a *migrationAgent) BackupTenant(ctx context.Context, _ *agentv1.BackupTenantRequest) (*agentv1.BackupTenantResult, error) {
	close(a.backupEntered)
	select {
	case <-a.releaseBackup:
		return &agentv1.BackupTenantResult{Success: true, SnapshotId: "snap-" + uuid.NewString()[:8], Bytes: 1}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (a *migrationAgent) ApplyChange(context.Context, *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	return &agentv1.ChangeResult{Success: true}, nil
}

func (a *migrationAgent) RestoreTenant(context.Context, *agentv1.RestoreTenantRequest) (*agentv1.RestoreTenantResult, error) {
	return &agentv1.RestoreTenantResult{Success: false, FailedStep: "restic_restore", Message: "repository locked"}, nil
}

func startMigrationAgent(t *testing.T, agent agentv1.ProvisioningServiceServer) func(uuid.UUID, string) (*agentclient.Client, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, agent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		<-done
	})
	return func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient("passthrough:///migration-bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
}

type migrationFixture struct {
	accountID, userID, sourceNodeID, destNodeID uuid.UUID
}

func seedMigrationFixture(t *testing.T, db *sql.DB, configs *repo.BackupConfigRepo) migrationFixture {
	t.Helper()
	f := migrationFixture{accountID: uuid.New(), userID: uuid.New(), sourceNodeID: uuid.New(), destNodeID: uuid.New()}
	resellerID := uuid.New()
	suffix := uuid.NewString()[:8]
	// Port 1 refuses at once: any agent call a test does not route to its
	// fake agent fails fast instead of hanging.
	for _, n := range []struct {
		id   uuid.UUID
		name string
	}{{f.sourceNodeID, "mig-src-" + suffix}, {f.destNodeID, "mig-dst-" + suffix}} {
		_, err := db.Exec(`INSERT INTO nodes (id, name, hostname, ip_address, mode, status, max_accounts, agent_url, agent_token)
			VALUES ($1, $2, $2, '192.0.2.10', 'all_in_one', 'active', 100, 'https://127.0.0.1:1', 'tok')`, n.id, n.name)
		require.NoError(t, err)
	}
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account'), ($4, $5, $6, 'x', 'reseller')`,
		f.userID, "mig-u-"+suffix, "mig-u-"+suffix+"@test.local", resellerID, "mig-r-"+suffix, "mig-r-"+suffix+"@test.local")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
		f.accountID, f.userID, resellerID, f.sourceNodeID, "mig-"+suffix+".test", "/home/mig-u-"+suffix)
	require.NoError(t, err)
	for _, nodeID := range []uuid.UUID{f.sourceNodeID, f.destNodeID} {
		require.NoError(t, configs.Upsert(context.Background(), &models.BackupConfig{
			NodeID: nodeID, Enabled: true, S3Endpoint: "https://s3.test", S3Bucket: "mig",
			RepoURL: "s3:s3.test/mig/shared", RepoPassphrase: "passphrase",
		}))
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, f.accountID)
		_, _ = db.Exec(`DELETE FROM backups WHERE tenant_id = $1`, f.accountID)
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, f.accountID)
		_, _ = db.Exec(`DELETE FROM users WHERE id IN ($1, $2)`, f.userID, resellerID)
		_, _ = db.Exec(`DELETE FROM node_events WHERE node_id IN ($1, $2)`, f.sourceNodeID, f.destNodeID)
		_, _ = db.Exec(`DELETE FROM backup_configs WHERE node_id IN ($1, $2)`, f.sourceNodeID, f.destNodeID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id IN ($1, $2)`, f.sourceNodeID, f.destNodeID)
	})
	return f
}

func TestMigrateAccount_RunsDetachedFromTheRequest(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, ownerID := setupTestRouter(t)
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	configs := repo.NewBackupConfigRepo(db, keyring)
	f := seedMigrationFixture(t, db, configs)

	agent := &migrationAgent{backupEntered: make(chan struct{}), releaseBackup: make(chan struct{})}
	dial := startMigrationAgent(t, agent)
	backupSvc := service.NewBackupService(db, nil, nil, configs)
	backupSvc.WithDialer(dial)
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
	// The destination must accept its provisioning: a resync that cannot
	// reach it stops the migration before the restore this test drives.
	admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil).
		WithApplyDialer(dial).
		WithBackups(configs, repo.NewBackupRepo(db), backupSvc, nil).
		WithJobs(jobs).
		Routes(r)

	reqCtx, cancelRequest := context.WithCancel(context.Background())
	body, err := json.Marshal(map[string]string{"to_node_id": f.destNodeID.String()})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(reqCtx, http.MethodPost, "/accounts/"+f.accountID.String()+"/migrate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		r.ServeHTTP(rec, req)
		close(served)
	}()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		close(agent.releaseBackup)
		t.Fatal("the request must return once the migration is accepted, not when it ends")
	}
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var resp struct {
		Data struct {
			Migration models.AccountMigration `json:"migration"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	migrationID := resp.Data.Migration.ID
	require.NotEqual(t, uuid.Nil, migrationID)
	assert.Equal(t, models.AccountMigrationStatusRunning, resp.Data.Migration.Status)

	// The proxy gives up on the request while the source snapshot runs.
	<-agent.backupEntered
	cancelRequest()
	close(agent.releaseBackup)

	migrations := repo.NewAccountMigrationRepo(db)
	var row *models.AccountMigration
	require.Eventually(t, func() bool {
		row, err = migrations.FindByID(context.Background(), migrationID)
		return err == nil && row.Status != models.AccountMigrationStatusRunning
	}, 30*time.Second, 50*time.Millisecond)
	assert.Equal(t, models.AccountMigrationStatusFailed, row.Status)
	assert.Equal(t, models.AccountMigrationPhaseRestoringDestination, row.Phase,
		"the job must carry on past the snapshot after the request is gone")

	account, err := repo.NewAccountRepo(db).FindByID(context.Background(), f.accountID)
	require.NoError(t, err)
	require.NotNil(t, account.NodeID)
	assert.Equal(t, f.sourceNodeID, *account.NodeID)
	assert.Equal(t, models.StatusActive, account.Status)
	user, err := repo.NewUserRepo(db).FindByID(context.Background(), f.userID)
	require.NoError(t, err)
	assert.Equal(t, models.StatusActive, user.Status)
}

func TestMigrateAccount_RefusesAccountWithMigrationInFlight(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, ownerID := setupTestRouter(t)
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	configs := repo.NewBackupConfigRepo(db, keyring)
	f := seedMigrationFixture(t, db, configs)
	_, err = db.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id, status, phase)
		VALUES ($1, $2, $3, 'running', 'backing_up')`, f.accountID, f.sourceNodeID, f.destNodeID)
	require.NoError(t, err)

	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, repo.NewUserRepo(db), nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	cfg := &config.Config{EncryptionKey: migrateTestEncryptionKey, HeartbeatStaleAfter: 30 * time.Second}
	admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil).
		WithBackups(configs, repo.NewBackupRepo(db), service.NewBackupService(db, nil, nil, configs), nil).
		WithJobs(service.NewBackgroundJobs(nil)).
		Routes(r)

	body, err := json.Marshal(map[string]string{"to_node_id": f.destNodeID.String()})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/accounts/"+f.accountID.String()+"/migrate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "account_migration_in_progress")
	account, err := repo.NewAccountRepo(db).FindByID(context.Background(), f.accountID)
	require.NoError(t, err)
	assert.Equal(t, models.StatusActive, account.Status)
}

func TestMigrateAccount_RefusesAccountWithRestoreInFlight(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, ownerID := setupTestRouter(t)
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	configs := repo.NewBackupConfigRepo(db, keyring)
	f := seedMigrationFixture(t, db, configs)
	_, err = db.Exec(`INSERT INTO backup_restores (tenant_id, snapshot_id, status, phase)
		VALUES ($1, 'snap-busy', 'running', 'restoring')`, f.accountID)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, f.accountID) })

	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, repo.NewUserRepo(db), nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	cfg := &config.Config{EncryptionKey: migrateTestEncryptionKey, HeartbeatStaleAfter: 30 * time.Second}
	admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil).
		WithBackups(configs, repo.NewBackupRepo(db), service.NewBackupService(db, nil, nil, configs), nil).
		WithJobs(service.NewBackgroundJobs(nil)).
		Routes(r)

	body, err := json.Marshal(map[string]string{"to_node_id": f.destNodeID.String()})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/accounts/"+f.accountID.String()+"/migrate", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "restore_in_progress")
	var migrations int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM account_migrations WHERE account_id = $1`, f.accountID).Scan(&migrations))
	assert.Zero(t, migrations, "a refused migration must not leave a row behind")
}

// A refused move answers with a code the UI translates and nothing else:
// no Go error text, no node ids.
func TestMigrateAccount_RefusalsAnswerStableCodes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, ownerID := setupTestRouter(t)
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	configs := repo.NewBackupConfigRepo(db, keyring)
	f := seedMigrationFixture(t, db, configs)
	dnsOnly := seedDNSOnlyNode(t, db)
	_, err = db.Exec(`UPDATE nodes SET agent_url = 'https://127.0.0.1:1' WHERE id = $1`, dnsOnly)
	require.NoError(t, err)

	router := func(jobs *service.BackgroundJobs) http.Handler {
		r := chi.NewRouter()
		r.Use(mw.Authenticator([]string{"test-secret"}, repo.NewUserRepo(db), nil))
		r.Use(mw.RequireRole(models.RoleOwner))
		cfg := &config.Config{EncryptionKey: migrateTestEncryptionKey, HeartbeatStaleAfter: 30 * time.Second}
		admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil).
			WithBackups(configs, repo.NewBackupRepo(db), service.NewBackupService(db, nil, nil, configs), nil).
			WithJobs(jobs).
			Routes(r)
		return r
	}
	move := func(t *testing.T, r http.Handler, accountID, toNodeID uuid.UUID) (int, map[string]json.RawMessage) {
		t.Helper()
		rec := doRequest(t, r, ownerToken(t, ownerID), http.MethodPost,
			"/accounts/"+accountID.String()+"/migrate", map[string]string{"to_node_id": toNodeID.String()})
		var body map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
		return rec.Code, body
	}
	migrationRows := func(t *testing.T) int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM account_migrations WHERE account_id = $1`, f.accountID).Scan(&n))
		return n
	}

	open := router(service.NewBackgroundJobs(nil))
	for _, tc := range []struct {
		name      string
		accountID uuid.UUID
		toNodeID  uuid.UUID
		status    int
		code      string
	}{
		{"already on that server", f.accountID, f.sourceNodeID, http.StatusConflict, "account_already_on_node"},
		{"unknown account", uuid.New(), f.destNodeID, http.StatusNotFound, "account_not_found"},
		{"unknown destination", f.accountID, uuid.New(), http.StatusConflict, "migration_node_unavailable"},
		{"DNS-only destination", f.accountID, dnsOnly, http.StatusConflict, "node_dns_only"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := move(t, open, tc.accountID, tc.toNodeID)
			assert.Equal(t, tc.status, status)
			require.Len(t, body, 1, "only the code is sent: %v", body)
			assert.JSONEq(t, `"`+tc.code+`"`, string(body["error"]))
			assert.Zero(t, migrationRows(t), "a refused move must not leave a row behind")
		})
	}

	t.Run("backup repositories that do not match", func(t *testing.T) {
		require.NoError(t, configs.Upsert(context.Background(), &models.BackupConfig{
			NodeID: f.destNodeID, Enabled: false, S3Endpoint: "https://s3.test", S3Bucket: "mig",
			RepoURL: "s3:s3.test/mig/shared", RepoPassphrase: "passphrase",
		}))
		t.Cleanup(func() {
			_, _ = db.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, f.accountID)
			require.NoError(t, configs.Upsert(context.Background(), &models.BackupConfig{
				NodeID: f.destNodeID, Enabled: true, S3Endpoint: "https://s3.test", S3Bucket: "mig",
				RepoURL: "s3:s3.test/mig/shared", RepoPassphrase: "passphrase",
			}))
		})
		status, body := move(t, open, f.accountID, f.destNodeID)
		assert.Equal(t, http.StatusConflict, status)
		assert.JSONEq(t, `"backup_repository_mismatch"`, string(body["error"]))
		var data struct {
			Migration models.AccountMigration `json:"migration"`
		}
		require.NoError(t, json.Unmarshal(body["data"], &data))
		assert.Empty(t, data.Migration.Error, "the refusal must not include internal failure details")
		assert.Equal(t, models.AccountMigrationStatusFailed, data.Migration.Status,
			"the failed attempt is returned so the page can show it")
	})

	t.Run("panel shutting down", func(t *testing.T) {
		jobs := service.NewBackgroundJobs(nil)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require.NoError(t, jobs.Shutdown(ctx))

		status, body := move(t, router(jobs), f.accountID, f.destNodeID)
		assert.Equal(t, http.StatusServiceUnavailable, status)
		require.Len(t, body, 1, "only the code is sent: %v", body)
		assert.JSONEq(t, `"panel_shutting_down"`, string(body["error"]))

		var running int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM account_migrations WHERE account_id = $1 AND status = 'running'`,
			f.accountID).Scan(&running))
		assert.Zero(t, running, "a move that never started must not hold the account")
		account, err := repo.NewAccountRepo(db).FindByID(context.Background(), f.accountID)
		require.NoError(t, err)
		assert.Equal(t, models.StatusActive, account.Status)
	})
}
