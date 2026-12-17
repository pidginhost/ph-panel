package account_test

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// backupArchiveStub is a bufconn ProvisioningService that answers only
// StreamBackupArchive, streaming a configured payload in small chunks so
// the panel handler's chunk-reassembly path is exercised.
type backupArchiveStub struct {
	agentv1.UnimplementedProvisioningServiceServer

	mu            sync.Mutex
	reqs          []*agentv1.StreamBackupArchiveRequest
	payload       []byte
	startErr      error
	terminalErr   error
	waitForCancel bool
	cancelled     chan struct{}
}

func (s *backupArchiveStub) StreamBackupArchive(req *agentv1.StreamBackupArchiveRequest, stream agentv1.ProvisioningService_StreamBackupArchiveServer) error {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	payload := s.payload
	startErr := s.startErr
	terminalErr := s.terminalErr
	waitForCancel := s.waitForCancel
	cancelled := s.cancelled
	s.mu.Unlock()
	if startErr != nil {
		return startErr
	}
	const chunk = 4
	for i := 0; i < len(payload); i += chunk {
		end := i + chunk
		if end > len(payload) {
			end = len(payload)
		}
		if err := stream.Send(&agentv1.BackupArchiveChunk{Data: payload[i:end]}); err != nil {
			if waitForCancel {
				// The client may cancel before the payload is sent; a
				// failed send is then the cancellation arriving.
				break
			}
			return err
		}
	}
	if waitForCancel {
		<-stream.Context().Done()
		close(cancelled)
		return stream.Context().Err()
	}
	return terminalErr
}

func (s *backupArchiveStub) firstReq(t *testing.T) *agentv1.StreamBackupArchiveRequest {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.reqs, "StreamBackupArchive was not called")
	return s.reqs[0]
}

func startBackupArchiveStub(t *testing.T, stub *backupArchiveStub) func(uuid.UUID, string) (*agentclient.Client, error) {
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
		srv.GracefulStop()
		<-done
	})

	return func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient(
			"passthrough:///bufnet",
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
}

// seedSelfRestorePlan gives the account a plan carrying the
// backup-self-restore feature so the download endpoint's plan gate opens.
func seedSelfRestorePlan(t *testing.T, db *sql.DB, accountID uuid.UUID) {
	t.Helper()
	plan := &models.Plan{
		Name:         "Self restore " + uuid.NewString()[:8],
		AppsEnabled:  []string{models.PlanFeatureBackupSelfRestore},
		DiskSpaceMB:  1024,
		BandwidthMB:  1024,
		MaxDomains:   1,
		MaxDatabases: 1,
	}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account)
	account.PlanID = &plan.ID
	require.NoError(t, repo.NewAccountRepo(db).Update(t.Context(), account))
}

func seedBackupRow(t *testing.T, db *sql.DB, accountID, nodeID uuid.UUID, status, snapshotID string) *models.Backup {
	t.Helper()
	finished := time.Now().UTC()
	backup := &models.Backup{
		TenantID:         accountID,
		NodeID:           nodeID,
		ResticSnapshotID: snapshotID,
		Status:           status,
		RetentionClass:   models.BackupRetentionDaily,
		FinishedAt:       &finished,
	}
	require.NoError(t, repo.NewBackupRepo(db).Insert(t.Context(), backup))
	return backup
}

func seedBackupNode(t *testing.T, db *sql.DB, agentURL string) *models.Node {
	t.Helper()
	suffix := uuid.NewString()[:8]
	node := &models.Node{
		Name:        "backup-download-node-" + suffix,
		Hostname:    "backup-download-" + suffix,
		IPAddress:   "10.0.0.51",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 1000,
		AgentURL:    agentURL,
		AgentToken:  "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	return node
}

var errClientDisconnected = errors.New("client disconnected")

type disconnectingResponseWriter struct {
	header http.Header
	status int
}

func (w *disconnectingResponseWriter) Header() http.Header { return w.header }

func (w *disconnectingResponseWriter) WriteHeader(status int) { w.status = status }

func (w *disconnectingResponseWriter) Write([]byte) (int, error) {
	return 0, errClientDisconnected
}

func accountNodeID(t *testing.T, db *sql.DB, accountID uuid.UUID) uuid.UUID {
	t.Helper()
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account)
	require.NotNil(t, account.NodeID, "account must be placed on a node")
	return *account.NodeID
}

func TestDownloadBackup_StreamsTarArchive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	seedSelfRestorePlan(t, db, accountID)
	nodeID := accountNodeID(t, db, accountID)
	backup := seedBackupRow(t, db, accountID, nodeID, models.BackupStatusSuccess, "snap-download-1")

	stub := &backupArchiveStub{payload: []byte("this-is-the-tar-archive-body")}
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, stub))

	req := httptest.NewRequest("GET", "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 200, rec.Code, rec.Body.String())
	assert.Equal(t, "this-is-the-tar-archive-body", rec.Body.String())
	assert.Contains(t, rec.Header().Get("Content-Type"), "tar")
	assert.Contains(t, rec.Header().Get("Content-Disposition"), "attachment")
	assert.Contains(t, rec.Header().Get("Content-Disposition"), "snap-download-1")
	assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))

	got := stub.firstReq(t)
	assert.Equal(t, accountID.String(), got.GetTenantId())
	assert.Equal(t, "snap-download-1", got.GetSnapshotId())
}

func TestDownloadBackup_DialsSnapshotSourceNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	seedSelfRestorePlan(t, db, accountID)
	accountNode, err := repo.NewNodeRepo(db).FindByID(t.Context(), accountNodeID(t, db, accountID))
	require.NoError(t, err)
	require.NotNil(t, accountNode)
	sourceNode := seedBackupNode(t, db, "bufnet://backup-source-"+uuid.NewString())
	backup := seedBackupRow(t, db, accountID, sourceNode.ID, models.BackupStatusSuccess, "snap-source")

	stub := &backupArchiveStub{payload: []byte("archive")}
	stubDialer := startBackupArchiveStub(t, stub)
	var dialedEndpoint string
	var dialedNode uuid.UUID
	router := accountRouterWithInstallDialer(t, db, func(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
		dialedEndpoint = endpoint
		dialedNode = nodeID
		return stubDialer(nodeID, endpoint)
	})

	req := httptest.NewRequest(http.MethodGet, "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, sourceNode.AgentURL, dialedEndpoint)
	assert.NotEqual(t, accountNode.AgentURL, dialedEndpoint)
	assert.Equal(t, sourceNode.ID, dialedNode, "the dial must expect the source node's identity")
}

func TestDownloadBackup_RejectsEmptyArchive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	seedSelfRestorePlan(t, db, accountID)
	nodeID := accountNodeID(t, db, accountID)
	backup := seedBackupRow(t, db, accountID, nodeID, models.BackupStatusSuccess, "snap-empty")
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, &backupArchiveStub{}))

	req := httptest.NewRequest(http.MethodGet, "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"agent_call_failed"}`, rec.Body.String())
	assert.Empty(t, rec.Header().Get("Content-Disposition"))
}

func TestDownloadBackup_DoesNotExposeAgentFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	seedSelfRestorePlan(t, db, accountID)
	nodeID := accountNodeID(t, db, accountID)
	backup := seedBackupRow(t, db, accountID, nodeID, models.BackupStatusSuccess, "snap-error")
	stub := &backupArchiveStub{startErr: errors.New("repository secret must stay internal")}
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, stub))

	req := httptest.NewRequest(http.MethodGet, "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"error":"agent_call_failed"}`, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "repository secret")
}

func TestDownloadBackup_DoesNotAppendErrorToPartialArchive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	seedSelfRestorePlan(t, db, accountID)
	nodeID := accountNodeID(t, db, accountID)
	backup := seedBackupRow(t, db, accountID, nodeID, models.BackupStatusSuccess, "snap-partial")
	stub := &backupArchiveStub{payload: []byte("partial-tar"), terminalErr: errors.New("restic failed")}
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, stub))

	req := httptest.NewRequest(http.MethodGet, "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
		router.ServeHTTP(rec, req)
	})

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "partial-tar", rec.Body.String())
}

func TestDownloadBackup_ClientWriteFailureCancelsAgentStream(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	seedSelfRestorePlan(t, db, accountID)
	nodeID := accountNodeID(t, db, accountID)
	backup := seedBackupRow(t, db, accountID, nodeID, models.BackupStatusSuccess, "snap-cancel")
	cancelled := make(chan struct{})
	stub := &backupArchiveStub{
		payload:       []byte("first-frame"),
		waitForCancel: true,
		cancelled:     cancelled,
	}
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, stub))

	req := httptest.NewRequest(http.MethodGet, "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := &disconnectingResponseWriter{header: make(http.Header)}
	assert.PanicsWithValue(t, http.ErrAbortHandler, func() {
		router.ServeHTTP(w, req)
	})

	assert.Equal(t, http.StatusOK, w.status)
	// Cancellation crosses a real gRPC stream, so it is observed
	// asynchronously. The bound only has to be long enough that a loaded CI
	// runner (this job also runs Postgres) cannot be mistaken for a broken
	// propagation path — the test still fails if cancellation never arrives.
	select {
	case <-cancelled:
	case <-time.After(30 * time.Second):
		t.Fatal("agent stream context was not cancelled after client write failure")
	}
}

func TestDownloadBackup_PlanGated(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	// No self-restore plan feature attached.
	nodeID := accountNodeID(t, db, accountID)
	backup := seedBackupRow(t, db, accountID, nodeID, models.BackupStatusSuccess, "snap-x")

	stub := &backupArchiveStub{payload: []byte("nope")}
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, stub))

	req := httptest.NewRequest("GET", "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 403, rec.Code, rec.Body.String())
	stub.mu.Lock()
	assert.Empty(t, stub.reqs, "gate must reject before dialing the agent")
	stub.mu.Unlock()
}

func TestDownloadBackup_RejectsOtherTenantsBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	seedSelfRestorePlan(t, db, accountID)
	_, otherDB, _, otherAccountID := setupAccountRouter(t)
	defer otherDB.Close() //nolint:errcheck
	nodeID := accountNodeID(t, db, accountID)
	// Backup owned by a different tenant.
	backup := seedBackupRow(t, db, otherAccountID, nodeID, models.BackupStatusSuccess, "snap-other")

	stub := &backupArchiveStub{payload: []byte("secret")}
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, stub))

	req := httptest.NewRequest("GET", "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 404, rec.Code, rec.Body.String())
	stub.mu.Lock()
	assert.Empty(t, stub.reqs, "ownership check must reject before dialing the agent")
	stub.mu.Unlock()
}

func TestDownloadBackup_RejectsUnfinishedBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	seedSelfRestorePlan(t, db, accountID)
	nodeID := accountNodeID(t, db, accountID)
	backup := seedBackupRow(t, db, accountID, nodeID, models.BackupStatusRunning, "")

	stub := &backupArchiveStub{}
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, stub))

	req := httptest.NewRequest("GET", "/backups/"+backup.ID.String()+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 409, rec.Code, rec.Body.String())
}

func TestDownloadBackup_RejectsBadID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)
	seedSelfRestorePlan(t, db, accountID)

	stub := &backupArchiveStub{}
	router := accountRouterWithInstallDialer(t, db, startBackupArchiveStub(t, stub))

	req := httptest.NewRequest("GET", "/backups/not-a-uuid/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, 400, rec.Code, rec.Body.String())
}
