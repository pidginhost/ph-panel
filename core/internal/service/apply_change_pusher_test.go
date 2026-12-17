package service_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

var (
	testMigrateOnce sync.Once
	testMigrateErr  error
)

// migrationsDirFS resolves the migrations directory relative to the
// package under test. service_test runs with cwd =
// core/internal/service, so ../../migrations is the embedded migrations
// tree. We use os.DirFS rather than importing the top-level core
// package (which depends on service and would form an import cycle).
func migrationsDirFS() (string, error) {
	for _, candidate := range []string{"../../migrations", "../../../core/migrations"} {
		if stat, err := os.Stat(candidate); err == nil && stat.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("migrations directory not found relative to %s", mustGetwd())
}

func mustGetwd() string {
	wd, _ := os.Getwd()
	return wd
}

func openPusherTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	// Not every caller closes it, and the server runs out of connections.
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}
	testMigrateOnce.Do(func() {
		dir, err := migrationsDirFS()
		if err != nil {
			testMigrateErr = err
			return
		}
		if err := coredb.RunMigrations(dbURL, os.DirFS(dir)); err != nil {
			testMigrateErr = fmt.Errorf("run migrations from %s: %w", dir, err)
		}
	})
	if testMigrateErr != nil {
		t.Fatalf("test DB migration failed: %v", testMigrateErr)
	}
	return db
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// countingProvisioning is a test stub for ProvisioningService.
// Records each ApplyChange call so tests can assert on op_id
// handling.
type countingProvisioning struct {
	agentv1.UnimplementedProvisioningServiceServer

	mu         sync.Mutex // guards opIDs + failN
	calls      atomic.Int64
	opIDs      []string
	failN      int
	failErr    error
	lastResult *agentv1.ChangeResult
}

func (s *countingProvisioning) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	n := s.calls.Add(1)
	s.mu.Lock()
	s.opIDs = append(s.opIDs, req.OperationId)
	shouldFail := n <= int64(s.failN)
	failErr := s.failErr
	s.mu.Unlock()
	if shouldFail {
		return nil, failErr
	}
	result := s.lastResult
	if result == nil {
		result = &agentv1.ChangeResult{Success: true, Message: "ok"}
	}
	return result, nil
}

func (s *countingProvisioning) setFailFirstN(n int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failN = n
	s.failErr = err
}

func (s *countingProvisioning) snapshotOpIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.opIDs))
	copy(out, s.opIDs)
	return out
}

type recordingDNS struct {
	agentv1.UnimplementedDNSServiceServer

	mu              sync.Mutex
	promoteReq      *agentv1.PromoteZoneRequest
	statusReq       *agentv1.DNSSECStatusRequest
	setDNSSECReq    *agentv1.SetDNSSECRequest
	rolloverReq     *agentv1.RotateDNSSECKeyRequest
	kskSubmittedReq *agentv1.ConfirmDNSSECKSKSubmittedRequest
}

func (s *recordingDNS) PromoteZone(_ context.Context, req *agentv1.PromoteZoneRequest) (*agentv1.PromoteZoneResponse, error) {
	s.mu.Lock()
	s.promoteReq = &agentv1.PromoteZoneRequest{
		Zone:          req.Zone,
		NotifyRemotes: append([]string(nil), req.NotifyRemotes...),
		Acl:           req.Acl,
	}
	s.mu.Unlock()
	return &agentv1.PromoteZoneResponse{Success: true, Message: "promoted", Serial: 2026051001}, nil
}

func (s *recordingDNS) snapshotPromoteReq() *agentv1.PromoteZoneRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.promoteReq == nil {
		return nil
	}
	return &agentv1.PromoteZoneRequest{
		Zone:          s.promoteReq.Zone,
		NotifyRemotes: append([]string(nil), s.promoteReq.NotifyRemotes...),
		Acl:           s.promoteReq.Acl,
	}
}

func (s *recordingDNS) DNSSECStatus(_ context.Context, req *agentv1.DNSSECStatusRequest) (*agentv1.DNSSECStatusResponse, error) {
	s.mu.Lock()
	s.statusReq = &agentv1.DNSSECStatusRequest{Zone: req.Zone}
	s.mu.Unlock()
	return &agentv1.DNSSECStatusResponse{
		Success: true,
		Message: "ok",
		Status: &agentv1.DNSSECZoneStatus{
			Zone:       req.Zone,
			Enabled:    true,
			Policy:     "ph-default",
			DsRecords:  []string{"example.com. 3600 IN DS 12345 13 2 abcdef"},
			KeySummary: []string{"abcd ksk=yes zsk=yes"},
		},
	}, nil
}

func (s *recordingDNS) SetDNSSEC(_ context.Context, req *agentv1.SetDNSSECRequest) (*agentv1.DNSSECStatusResponse, error) {
	s.mu.Lock()
	s.setDNSSECReq = &agentv1.SetDNSSECRequest{Zone: req.Zone, Enabled: req.Enabled, Policy: req.Policy}
	s.mu.Unlock()
	return &agentv1.DNSSECStatusResponse{
		Success: true,
		Message: "ok",
		Status:  &agentv1.DNSSECZoneStatus{Zone: req.Zone, Enabled: req.Enabled, Policy: req.Policy},
	}, nil
}

func (s *recordingDNS) RotateDNSSECKey(_ context.Context, req *agentv1.RotateDNSSECKeyRequest) (*agentv1.DNSSECActionResponse, error) {
	s.mu.Lock()
	s.rolloverReq = &agentv1.RotateDNSSECKeyRequest{Zone: req.Zone, KeyType: req.KeyType}
	s.mu.Unlock()
	return &agentv1.DNSSECActionResponse{Success: true, Message: "ok"}, nil
}

func (s *recordingDNS) ConfirmDNSSECKSKSubmitted(_ context.Context, req *agentv1.ConfirmDNSSECKSKSubmittedRequest) (*agentv1.DNSSECActionResponse, error) {
	s.mu.Lock()
	s.kskSubmittedReq = &agentv1.ConfirmDNSSECKSKSubmittedRequest{Zone: req.Zone, ParentDsTtlSeconds: req.ParentDsTtlSeconds}
	s.mu.Unlock()
	return &agentv1.DNSSECActionResponse{Success: true, Message: "ok"}, nil
}

func (s *recordingDNS) snapshotDNSSEC() (*agentv1.DNSSECStatusRequest, *agentv1.SetDNSSECRequest, *agentv1.RotateDNSSECKeyRequest, *agentv1.ConfirmDNSSECKSKSubmittedRequest) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.statusReq, s.setDNSSECReq, s.rolloverReq, s.kskSubmittedReq
}

// startStubAgent boots a bufconn-backed ProvisioningService stub and
// returns a dialer that the pusher can use instead of its real
// network dialer.
func startStubAgent(t *testing.T) (*countingProvisioning, func(uuid.UUID, string) (*agentclient.Client, error)) {
	t.Helper()

	stub := &countingProvisioning{}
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
	return stub, dialer
}

func startDNSStubAgent(t *testing.T) (*recordingDNS, func(uuid.UUID, string) (*agentclient.Client, error)) {
	t.Helper()

	stub := &recordingDNS{}
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterDNSServiceServer(srv, stub)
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
	return stub, dialer
}

func seedNode(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name:        "push-test-" + uuid.NewString(),
		Hostname:    "push-test",
		IPAddress:   "10.0.0.99",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 100,
		AgentURL:    "bufnet://agent", // placeholder; dialer ignores it
		AgentToken:  "test",
	}
	if err := repo.NewNodeRepo(db).Create(t.Context(), n); err != nil {
		t.Fatalf("create node: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID)
	})
	return n.ID
}

func TestPush_GeneratesOperationIDWhenEmpty(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	stub, dialer := startStubAgent(t)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	_, err := pusher.Push(t.Context(), nodeID, &agentv1.ChangeRequest{
		TenantId: uuid.NewString(),
		Type:     agentv1.ChangeType_CREATE,
		Change:   &agentv1.ChangeRequest_Domain{Domain: &agentv1.Domain{Name: "a.example"}},
	})
	if err != nil {
		t.Fatalf("push: %v", err)
	}

	ids := stub.snapshotOpIDs()
	if len(ids) != 1 {
		t.Fatalf("want 1 call, got %d", len(ids))
	}
	if ids[0] == "" {
		t.Error("Push must generate an operation_id when none is set")
	}
	if _, err := uuid.Parse(ids[0]); err != nil {
		t.Errorf("generated op_id is not a UUID: %q", ids[0])
	}
}

func TestPush_PreservesCallerOperationID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	stub, dialer := startStubAgent(t)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	callerID := uuid.NewString()
	_, err := pusher.Push(t.Context(), nodeID, &agentv1.ChangeRequest{
		TenantId:    uuid.NewString(),
		Type:        agentv1.ChangeType_CREATE,
		OperationId: callerID,
		Change:      &agentv1.ChangeRequest_Domain{Domain: &agentv1.Domain{Name: "b.example"}},
	})
	if err != nil {
		t.Fatalf("push: %v", err)
	}

	ids := stub.snapshotOpIDs()
	if len(ids) != 1 || ids[0] != callerID {
		t.Errorf("caller-supplied op_id must be used as-is; got %v", ids)
	}
}

func TestPush_FailsCleanlyOnUnknownNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	_, dialer := startStubAgent(t)
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	_, err := pusher.Push(t.Context(), uuid.New(), &agentv1.ChangeRequest{
		TenantId: uuid.NewString(),
		Type:     agentv1.ChangeType_CREATE,
	})
	if err == nil {
		t.Fatal("push to unknown node must fail")
	}
}

func TestPushWithRetry_SameOpIDAcrossAttempts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	stub, dialer := startStubAgent(t)
	// Fail the first two calls; third succeeds.
	stub.setFailFirstN(2, errors.New("transient"))

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)
	pusher.WithOperationIDGenerator(func() string { return "retry-fixed-id" })

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := pusher.PushWithRetry(ctx, nodeID, &agentv1.ChangeRequest{
		TenantId: uuid.NewString(),
		Type:     agentv1.ChangeType_CREATE,
		Change:   &agentv1.ChangeRequest_Domain{Domain: &agentv1.Domain{Name: "c.example"}},
	}, service.RetryPolicy{
		Attempts:       3,
		InitialBackoff: 10 * time.Millisecond,
		MaxBackoff:     50 * time.Millisecond,
		PerCallTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatalf("retry: %v", err)
	}

	ids := stub.snapshotOpIDs()
	if len(ids) != 3 {
		t.Fatalf("expected 3 attempts, got %d: %v", len(ids), ids)
	}
	for i, got := range ids {
		if got != "retry-fixed-id" {
			t.Errorf("attempt %d op_id: want retry-fixed-id, got %q", i, got)
		}
	}
}

func TestPushWithRetry_GivesUpAfterPolicy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	stub, dialer := startStubAgent(t)
	stub.setFailFirstN(10, errors.New("persistent"))

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	// The stub fails at once, so a generous per-call budget costs nothing;
	// a tight one lets a loaded runner time out a dial before the attempt
	// reaches the stub, and the count comes up short.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := pusher.PushWithRetry(ctx, nodeID, &agentv1.ChangeRequest{
		TenantId: uuid.NewString(),
		Type:     agentv1.ChangeType_CREATE,
	}, service.RetryPolicy{
		Attempts:       3,
		InitialBackoff: 1 * time.Millisecond,
		MaxBackoff:     2 * time.Millisecond,
		PerCallTimeout: 5 * time.Second,
	})
	if err == nil {
		t.Fatal("expected retry to give up with an error")
	}
	if n := stub.calls.Load(); n != 3 {
		t.Errorf("expected 3 attempts, got %d", n)
	}
}

func TestPushWithRetry_RejectsNonPositiveAttempts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	_, err := pusher.PushWithRetry(t.Context(), uuid.New(), &agentv1.ChangeRequest{},
		service.RetryPolicy{Attempts: 0})
	if err == nil {
		t.Fatal("Attempts=0 must be rejected")
	}
}

func TestDNSPromoteZoneCallsAgentDNSService(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	stub, dialer := startDNSStubAgent(t)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	resp, err := pusher.DNSPromoteZone(t.Context(), nodeID, &agentv1.PromoteZoneRequest{
		Zone:          "example.com",
		NotifyRemotes: []string{"secondary-ns2"},
		Acl:           "transfer-acl",
	})
	if err != nil {
		t.Fatalf("promote zone: %v", err)
	}
	if !resp.Success || resp.Serial != 2026051001 {
		t.Fatalf("unexpected promote response: %+v", resp)
	}

	got := stub.snapshotPromoteReq()
	if got == nil {
		t.Fatal("agent DNS service did not receive PromoteZone")
	}
	if got.Zone != "example.com" || got.Acl != "transfer-acl" {
		t.Fatalf("unexpected promote request: %+v", got)
	}
	if len(got.NotifyRemotes) != 1 || got.NotifyRemotes[0] != "secondary-ns2" {
		t.Fatalf("unexpected notify remotes: %v", got.NotifyRemotes)
	}
}

func TestDNSSECMethodsCallAgentDNSService(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	stub, dialer := startDNSStubAgent(t)

	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer)

	status, err := pusher.DNSSECStatus(t.Context(), nodeID, &agentv1.DNSSECStatusRequest{Zone: "example.com"})
	if err != nil {
		t.Fatalf("dnssec status: %v", err)
	}
	if !status.Success || status.Status == nil || !status.Status.Enabled {
		t.Fatalf("unexpected status response: %+v", status)
	}

	setResp, err := pusher.SetDNSSEC(t.Context(), nodeID, &agentv1.SetDNSSECRequest{
		Zone:    "example.com",
		Enabled: true,
		Policy:  "ph-default",
	})
	if err != nil {
		t.Fatalf("set dnssec: %v", err)
	}
	if !setResp.Success || setResp.Status.Policy != "ph-default" {
		t.Fatalf("unexpected set response: %+v", setResp)
	}

	rollResp, err := pusher.RotateDNSSECKey(t.Context(), nodeID, &agentv1.RotateDNSSECKeyRequest{
		Zone:    "example.com",
		KeyType: "ksk",
	})
	if err != nil {
		t.Fatalf("rollover dnssec: %v", err)
	}
	if !rollResp.Success {
		t.Fatalf("unexpected rollover response: %+v", rollResp)
	}

	submitResp, err := pusher.ConfirmDNSSECKSKSubmitted(t.Context(), nodeID, &agentv1.ConfirmDNSSECKSKSubmittedRequest{
		Zone:               "example.com",
		ParentDsTtlSeconds: 86400,
	})
	if err != nil {
		t.Fatalf("confirm ksk submitted: %v", err)
	}
	if !submitResp.Success {
		t.Fatalf("unexpected ksk submitted response: %+v", submitResp)
	}

	statusReq, setReq, rolloverReq, kskReq := stub.snapshotDNSSEC()
	if statusReq == nil || statusReq.Zone != "example.com" {
		t.Fatalf("unexpected status request: %+v", statusReq)
	}
	if setReq == nil || !setReq.Enabled || setReq.Policy != "ph-default" {
		t.Fatalf("unexpected set request: %+v", setReq)
	}
	if rolloverReq == nil || rolloverReq.KeyType != "ksk" {
		t.Fatalf("unexpected rollover request: %+v", rolloverReq)
	}
	if kskReq == nil || kskReq.ParentDsTtlSeconds != 86400 {
		t.Fatalf("unexpected ksk submitted request: %+v", kskReq)
	}
}
