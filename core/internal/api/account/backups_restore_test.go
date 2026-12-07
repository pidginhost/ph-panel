package account_test

import (
	"context"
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

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// restoreAgentStub answers RestoreTenant after the test releases it.
type restoreAgentStub struct {
	agentv1.UnimplementedProvisioningServiceServer
	release chan struct{}
	result  *agentv1.RestoreTenantResult
}

func (s *restoreAgentStub) RestoreTenant(ctx context.Context, _ *agentv1.RestoreTenantRequest) (*agentv1.RestoreTenantResult, error) {
	select {
	case <-s.release:
		return s.result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func startRestoreAgentStub(t *testing.T, stub *restoreAgentStub) func(uuid.UUID, string) (*agentclient.Client, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, stub)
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
		conn, err := grpc.NewClient("passthrough:///restore-bufnet",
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

func restoreRouter(t *testing.T, stub *restoreAgentStub) (*chi.Mux, func() (accountStatus, userStatus string), uuid.UUID, string) {
	t.Helper()
	_, db, userID, accountID := setupAccountRouter(t)
	nodeID := accountNodeID(t, db, accountID)
	// The restore records events on the node; other tests list backup
	// events fleet-wide and must not see these.
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, accountID)
		_, _ = db.Exec(`DELETE FROM node_events WHERE node_id = $1`, nodeID)
		_, _ = db.Exec(`DELETE FROM backups WHERE tenant_id = $1`, accountID)
		_ = db.Close()
	})
	seedSelfRestorePlan(t, db, accountID)
	backup := seedBackupRow(t, db, accountID, nodeID, models.BackupStatusSuccess, "snap-self-restore")

	backupSvc := service.NewBackupService(db, nil, nil, nil)
	backupSvc.WithDialer(startRestoreAgentStub(t, stub))
	jobs := service.NewBackgroundJobs(nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		assert.NoError(t, jobs.Shutdown(ctx))
	})

	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{testSecret}, repo.NewUserRepo(db), nil))
	router.Use(mw.RequireRole(models.RoleAccount))
	router.Use(mw.AccountScope(db))
	account.NewHandler(db, config.Load(), service.NewAuditLogger(db), service.NewEventDispatcher(), nil).
		WithBackups(repo.NewBackupRepo(db), backupSvc).
		WithJobs(jobs).
		Routes(router)

	statuses := func() (string, string) {
		var a, u string
		require.NoError(t, db.QueryRow(`SELECT a.status, u.status FROM accounts a JOIN users u ON u.id = a.user_id WHERE a.id = $1`,
			accountID).Scan(&a, &u))
		return a, u
	}
	return router, statuses, backup.ID, accountToken(t, userID)
}

func TestRestoreBackup_AcceptsThenReactivatesAfterEarlyFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	stub := &restoreAgentStub{
		release: make(chan struct{}),
		result:  &agentv1.RestoreTenantResult{Success: false, FailedStep: "restic_restore", Message: "repository locked"},
	}
	router, statuses, backupID, token := restoreRouter(t, stub)

	req := httptest.NewRequest(http.MethodPost, "/backups/"+backupID.String()+"/restore", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	served := make(chan struct{})
	go func() {
		router.ServeHTTP(rec, req)
		close(served)
	}()
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		close(stub.release)
		t.Fatal("the request must return once the restore is accepted, not when it ends")
	}
	require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
	var resp struct {
		Data struct {
			Restore models.BackupRestore `json:"restore"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	assert.Equal(t, models.BackupRestoreStatusRunning, resp.Data.Restore.Status)

	close(stub.release)
	require.Eventually(t, func() bool {
		a, u := statuses()
		return a == models.StatusActive && u == models.StatusActive && lastRestoreStatus(t, router, token) == models.BackupRestoreStatusFailed
	}, 30*time.Second, 50*time.Millisecond, "a restore that failed before touching files must hand the tenant back")
}

func lastRestoreStatus(t *testing.T, router http.Handler, token string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/backups", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		return ""
	}
	var resp struct {
		Data struct {
			LastRestore *models.BackupRestore `json:"last_restore"`
		} `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	if resp.Data.LastRestore == nil {
		return ""
	}
	return resp.Data.LastRestore.Status
}
