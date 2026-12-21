package control_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"

	"github.com/pidginhost/ph-panel/core/internal/control"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

func openTestDB(t *testing.T) *sql.DB {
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

func createTestNode(t *testing.T, db *sql.DB) (uuid.UUID, func()) {
	t.Helper()
	n := &models.Node{
		Name:        "ctrl-test-" + uuid.NewString(),
		Hostname:    "ctrl-test",
		IPAddress:   "10.0.0.99",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 100,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	if err := repo.NewNodeRepo(db).Create(t.Context(), n); err != nil {
		t.Fatalf("create test node: %v", err)
	}
	return n.ID, func() {
		_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID)
	}
}

// fakeUsageWriter records calls made by the tenant_usage event
// handler. It places every account on the reporting node: the tests
// that use it cover field parsing, and placement has its own tests.
// Lives next to the test that uses it; no production code depends on
// it.
type fakeUsageWriter struct {
	disk       map[uuid.UUID]int64
	bandwidth  map[uuid.UUID]int64
	redis      map[uuid.UUID]int64
	cpuPct     map[uuid.UUID]float64
	procs      map[uuid.UUID]int
	errorCount map[uuid.UUID]int
	memUsed    map[uuid.UUID]int64
	memLimit   map[uuid.UUID]int64
}

func (f *fakeUsageWriter) AccountHome(context.Context, uuid.UUID, uuid.UUID) (models.ResourceHome, error) {
	return models.ResourceOnNode, nil
}

func (f *fakeUsageWriter) UpdateDiskUsed(_ context.Context, _, id uuid.UUID, mb int64) error {
	if f.disk == nil {
		f.disk = make(map[uuid.UUID]int64)
	}
	f.disk[id] = mb
	return nil
}

func (f *fakeUsageWriter) UpdateBandwidthUsed(_ context.Context, _, id uuid.UUID, mb int64) error {
	if f.bandwidth == nil {
		f.bandwidth = make(map[uuid.UUID]int64)
	}
	f.bandwidth[id] = mb
	return nil
}

func (f *fakeUsageWriter) UpdateRedisUsed(_ context.Context, _, id uuid.UUID, mb int64) error {
	if f.redis == nil {
		f.redis = make(map[uuid.UUID]int64)
	}
	f.redis[id] = mb
	return nil
}

func (f *fakeUsageWriter) UpdateMemoryUsage(_ context.Context, _, id uuid.UUID, usedMB, limitMB int64) error {
	if f.memUsed == nil {
		f.memUsed = make(map[uuid.UUID]int64)
		f.memLimit = make(map[uuid.UUID]int64)
	}
	if usedMB >= 0 {
		f.memUsed[id] = usedMB
	}
	if limitMB >= 0 {
		f.memLimit[id] = limitMB
	}
	return nil
}

func (f *fakeUsageWriter) UpdateRuntimeUsage(_ context.Context, _, id uuid.UUID, cpuPct float64, procs int, errs int) error {
	if f.cpuPct == nil {
		f.cpuPct = make(map[uuid.UUID]float64)
		f.procs = make(map[uuid.UUID]int)
		f.errorCount = make(map[uuid.UUID]int)
	}
	if cpuPct >= 0 {
		f.cpuPct[id] = cpuPct
	}
	if procs >= 0 {
		f.procs[id] = procs
	}
	if errs >= 0 {
		f.errorCount[id] = errs
	}
	return nil
}

// startTestServer stands up an in-process gRPC server hosting the
// ControlService against a real DB, returns a client connected to it,
// and cleans up on test end.
func startTestServer(t *testing.T, db *sql.DB) panelv1.ControlServiceClient {
	return startTestServerWithUsage(t, db, nil)
}

// startTestServerWithMetrics wires the node_metrics destination so the
// routing of periodic samples can be observed.
func startTestServerWithMetrics(t *testing.T, db *sql.DB, metrics control.NodeMetricWriter) panelv1.ControlServiceClient {
	t.Helper()
	return startTestServerWith(t, db, nil, metrics)
}

// startTestServerWithUsage variant lets the caller observe what
// tenant_usage events drove on the AccountUsageWriter. Pass nil to
// disable the side-effect path (matches the production deployment
// shape when no AccountRepo is wired).
func startTestServerWithUsage(t *testing.T, db *sql.DB, usage control.AccountUsageWriter) panelv1.ControlServiceClient {
	t.Helper()
	return startTestServerWith(t, db, usage, nil)
}

func startTestServerWith(t *testing.T, db *sql.DB, usage control.AccountUsageWriter, metrics control.NodeMetricWriter) panelv1.ControlServiceClient {
	t.Helper()

	svc := control.NewService(
		repo.NewNodeHealthRepo(db),
		repo.NewNodeEventRepo(db),
		nil, // nodes — RenewCert not exercised in the heartbeat/events tests
		nil, // ca — likewise
		quietLogger(),
	)
	if usage != nil {
		svc = svc.WithUsageWriter(usage)
	}
	if metrics != nil {
		svc = svc.WithMetricWriter(metrics)
	}

	srv := grpc.NewServer()
	panelv1.RegisterControlServiceServer(srv, svc)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-serverDone
	})

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return panelv1.NewControlServiceClient(conn)
}

func TestHeartbeat_StoresSnapshotAndReturnsServerTime(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServer(t, db)
	before := time.Now().UTC()

	resp, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId:        nodeID.String(),
		AgentVersion:  "v1.2.3",
		BuildHash:     "abc1234",
		UptimeSeconds: 3600,
		TenantCount:   5,
		SentAt:        timestamppb.New(time.Now().UTC()),
	})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if resp.ServerTime == nil {
		t.Fatal("ServerTime must be populated so agents can detect clock drift")
	}
	got := resp.ServerTime.AsTime()
	if got.Before(before) || got.After(time.Now().UTC().Add(time.Second)) {
		t.Errorf("server_time out of range: got %v, expected between %v and now", got, before)
	}

	// Verify DB row.
	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	if err != nil {
		t.Fatalf("get node_health: %v", err)
	}
	if h == nil {
		t.Fatal("heartbeat did not write node_health row")
	}
	if h.AgentVersion != "v1.2.3" || h.TenantCount != 5 || h.UptimeSeconds != 3600 {
		t.Errorf("row fields mismatch: %+v", h)
	}
}

func TestHeartbeat_PersistsHostLoad(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServer(t, db)

	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId:        nodeID.String(),
		AgentVersion:  "v1.2.3",
		UptimeSeconds: 60,
		Load: &panelv1.HostLoad{
			CpuPct:         12.5,
			MemPct:         47.25,
			DiskPct:        8.0,
			CpuCount:       8,
			MemTotalBytes:  16 * 1024 * 1024 * 1024,
			DiskTotalBytes: 500 * 1024 * 1024 * 1024,
		},
	})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	if err != nil {
		t.Fatalf("get node_health: %v", err)
	}
	if h == nil {
		t.Fatal("heartbeat did not write node_health row")
	}
	if !h.CPUPct.Valid || h.CPUPct.Float64 != 12.5 {
		t.Errorf("cpu_pct: got %+v, want 12.5", h.CPUPct)
	}
	if !h.MemPct.Valid || h.MemPct.Float64 != 47.25 {
		t.Errorf("mem_pct: got %+v, want 47.25", h.MemPct)
	}
	if !h.DiskPct.Valid || h.DiskPct.Float64 != 8.0 {
		t.Errorf("disk_pct: got %+v, want 8.0", h.DiskPct)
	}
	if !h.CPUCount.Valid || h.CPUCount.Int32 != 8 {
		t.Errorf("cpu_count: got %+v, want 8", h.CPUCount)
	}
	if !h.MemTotalBytes.Valid || h.MemTotalBytes.Int64 != 16*1024*1024*1024 {
		t.Errorf("mem_total_bytes: got %+v, want 16 GiB", h.MemTotalBytes)
	}
	if !h.DiskTotalBytes.Valid || h.DiskTotalBytes.Int64 != 500*1024*1024*1024 {
		t.Errorf("disk_total_bytes: got %+v, want 500 GiB", h.DiskTotalBytes)
	}
}

func TestHeartbeat_MissingLoadSubMessageStoresNull(t *testing.T) {
	// Agents on unsupported OSes leave Load unset. The panel must store
	// NULL rather than a misleading zero so dashboards can distinguish
	// "unknown" from a genuinely idle host.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServer(t, db)

	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId:       nodeID.String(),
		AgentVersion: "v1",
		// Load intentionally unset
	})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	if err != nil {
		t.Fatalf("get node_health: %v", err)
	}
	if h.CPUPct.Valid || h.MemPct.Valid || h.DiskPct.Valid ||
		h.CPUCount.Valid || h.MemTotalBytes.Valid || h.DiskTotalBytes.Valid {
		t.Errorf("load columns must be NULL when agent omits the Load submessage: %+v", h)
	}
}

func TestHeartbeat_IsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServer(t, db)

	for i := 0; i < 3; i++ {
		_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
			NodeId: nodeID.String(), AgentVersion: "v1",
		})
		if err != nil {
			t.Fatalf("heartbeat %d: %v", i, err)
		}
	}

	// Exactly one row survives (PK on node_id guarantees this; test
	// confirms the upsert path rather than an accidental insert storm).
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM node_health WHERE node_id = $1", nodeID).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Errorf("expected 1 row, got %d", n)
	}
}

func TestHeartbeat_RejectsMissingNodeID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	client := startTestServer(t, db)
	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{})
	if err == nil {
		t.Fatal("empty node_id must be rejected")
	}
	if st, ok := status.FromError(err); !ok || st.Code() != codes.InvalidArgument {
		t.Errorf("want InvalidArgument, got %v", err)
	}
}

func TestHeartbeat_RejectsMalformedNodeID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	client := startTestServer(t, db)
	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{NodeId: "not-a-uuid"})
	if err == nil {
		t.Fatal("non-UUID node_id must be rejected")
	}
	if st, ok := status.FromError(err); !ok || st.Code() != codes.InvalidArgument {
		t.Errorf("want InvalidArgument, got %v", err)
	}
}

func TestHeartbeat_RejectsUnknownNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	client := startTestServer(t, db)
	// Valid UUID shape but not in the nodes table — FK violation
	// surfaces as NotFound at the gRPC edge.
	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId: uuid.NewString(),
	})
	if err == nil {
		t.Fatal("heartbeat for unknown node must fail")
	}
	if st, ok := status.FromError(err); !ok || st.Code() != codes.NotFound {
		t.Errorf("want NotFound, got %v", err)
	}
}

func TestReportEvents_StoresAndAcknowledges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServer(t, db)

	events := []*panelv1.Event{
		{
			EventId: "0000000000000001", EventType: "cert_renewed",
			Severity: "info", Message: "renewed example.com",
			OccurredAt: timestamppb.Now(),
		},
		{
			EventId: "0000000000000002", EventType: "drift_fixed",
			Severity: "info", Message: "corrected 1 change",
			OccurredAt: timestamppb.Now(),
		},
	}
	resp, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(), Events: events,
	})
	if err != nil {
		t.Fatalf("report events: %v", err)
	}
	if len(resp.AcceptedEventIds) != 2 {
		t.Errorf("want 2 accepted, got %d: %v", len(resp.AcceptedEventIds), resp.AcceptedEventIds)
	}

	// Verify both rows exist.
	stored, err := repo.NewNodeEventRepo(db).ListByNode(t.Context(), nodeID, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(stored) != 2 {
		t.Errorf("want 2 rows, got %d", len(stored))
	}
}

func TestReportEvents_TenantUsageWritesDiskAndBandwidth(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	usage := &fakeUsageWriter{}
	client := startTestServerWithUsage(t, db, usage)

	tenantID := uuid.New()

	events := []*panelv1.Event{
		{
			EventId: "0000000000000010", EventType: "tenant_usage",
			Severity: "info", Message: "tenant alice usage",
			Metadata: map[string]string{
				"tenant_id":         tenantID.String(),
				"username":          "alice",
				"disk_used_mb":      "2048",
				"bandwidth_used_mb": "512",
			},
			OccurredAt: timestamppb.Now(),
		},
		// Disk-only event: bandwidth field unchanged on this update.
		{
			EventId: "0000000000000011", EventType: "tenant_usage",
			Severity: "info", Message: "tenant alice disk only",
			Metadata: map[string]string{
				"tenant_id":    tenantID.String(),
				"disk_used_mb": "2200",
			},
			OccurredAt: timestamppb.Now(),
		},
		// Malformed disk → skipped without dropping bandwidth.
		{
			EventId: "0000000000000012", EventType: "tenant_usage",
			Severity: "info",
			Metadata: map[string]string{
				"tenant_id":         tenantID.String(),
				"disk_used_mb":      "not-a-number",
				"bandwidth_used_mb": "768",
			},
			OccurredAt: timestamppb.Now(),
		},
	}
	resp, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(), Events: events,
	})
	if err != nil {
		t.Fatalf("report events: %v", err)
	}
	if len(resp.AcceptedEventIds) != 3 {
		t.Errorf("want 3 accepted, got %d", len(resp.AcceptedEventIds))
	}

	if got := usage.disk[tenantID]; got != 2200 {
		t.Errorf("disk_used_mb: want last value 2200, got %d", got)
	}
	if got := usage.bandwidth[tenantID]; got != 768 {
		t.Errorf("bandwidth_used_mb: want last value 768, got %d", got)
	}
}

func TestReportEvents_TenantUsageWritesRuntimeMetrics(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	usage := &fakeUsageWriter{}
	client := startTestServerWithUsage(t, db, usage)

	tenantID := uuid.New()

	events := []*panelv1.Event{
		// CPU + procs from the CPU collector.
		{
			EventId: "0000000000000020", EventType: "tenant_usage",
			Severity: "info",
			Metadata: map[string]string{
				"tenant_id":        tenantID.String(),
				"cpu_pct_5min":     "42.5",
				"concurrent_procs": "8",
			},
			OccurredAt: timestamppb.Now(),
		},
		// Errors from the (planned) error_log collector.
		{
			EventId: "0000000000000021", EventType: "tenant_usage",
			Severity: "info",
			Metadata: map[string]string{
				"tenant_id":        tenantID.String(),
				"error_count_5min": "13",
			},
			OccurredAt: timestamppb.Now(),
		},
		// Disk-only event must NOT zero the cpu/procs/error
		// fields the previous events wrote.
		{
			EventId: "0000000000000022", EventType: "tenant_usage",
			Severity: "info",
			Metadata: map[string]string{
				"tenant_id":    tenantID.String(),
				"disk_used_mb": "1024",
			},
			OccurredAt: timestamppb.Now(),
		},
	}

	resp, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(), Events: events,
	})
	if err != nil {
		t.Fatalf("report events: %v", err)
	}
	if len(resp.AcceptedEventIds) != 3 {
		t.Errorf("want 3 accepted, got %d", len(resp.AcceptedEventIds))
	}

	if got := usage.cpuPct[tenantID]; got != 42.5 {
		t.Errorf("cpu_pct_5min: want 42.5, got %v", got)
	}
	if got := usage.procs[tenantID]; got != 8 {
		t.Errorf("concurrent_procs: want 8, got %d", got)
	}
	if got := usage.errorCount[tenantID]; got != 13 {
		t.Errorf("error_count_5min: want 13, got %d", got)
	}
	if got := usage.disk[tenantID]; got != 1024 {
		t.Errorf("disk_used_mb: want 1024, got %d", got)
	}
}

func TestReportEvents_DedupesRetries(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServer(t, db)

	req := &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(),
		Events: []*panelv1.Event{{
			EventId: "dedup-1", EventType: "cert_renewed",
			Severity: "info", OccurredAt: timestamppb.Now(),
		}},
	}

	// Send the same batch three times — second and third are simulated
	// agent retries. Panel must accept each (so agent stops retrying)
	// but only persist once.
	for i := 0; i < 3; i++ {
		resp, err := client.ReportEvents(t.Context(), req)
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		if len(resp.AcceptedEventIds) != 1 || resp.AcceptedEventIds[0] != "dedup-1" {
			t.Errorf("round %d: want [dedup-1], got %v", i, resp.AcceptedEventIds)
		}
	}

	// Exactly one row in the table.
	stored, err := repo.NewNodeEventRepo(db).ListByNode(t.Context(), nodeID, 10)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(stored) != 1 {
		t.Errorf("dedup broken: want 1 row, got %d", len(stored))
	}
}

func TestReportEvents_EmptyBatchIsNoOp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServer(t, db)

	resp, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(),
	})
	if err != nil {
		t.Fatalf("empty batch: %v", err)
	}
	if len(resp.AcceptedEventIds) != 0 {
		t.Errorf("empty batch should have no accepted ids, got %v", resp.AcceptedEventIds)
	}
}

func TestReportEvents_SkipsMalformedEventsAndContinues(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServer(t, db)

	// One good event, one with missing event_id, one with missing type.
	// The good one must be persisted and acknowledged; the bad ones
	// must be silently skipped — a batch from the agent's outbox
	// should not be rejected in full because one entry is malformed.
	events := []*panelv1.Event{
		{EventId: "good-1", EventType: "cert_renewed", Severity: "info", OccurredAt: timestamppb.Now()},
		{EventType: "cert_renewed", Severity: "info", OccurredAt: timestamppb.Now()},
		{EventId: "bad-type", Severity: "info", OccurredAt: timestamppb.Now()},
	}
	resp, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(), Events: events,
	})
	if err != nil {
		t.Fatalf("report: %v", err)
	}
	if len(resp.AcceptedEventIds) != 1 || resp.AcceptedEventIds[0] != "good-1" {
		t.Errorf("want [good-1], got %v", resp.AcceptedEventIds)
	}
}

func TestReportEvents_RejectsUnknownNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	client := startTestServer(t, db)
	_, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: uuid.NewString(),
		Events: []*panelv1.Event{{
			EventId: "x", EventType: "cert_renewed",
			Severity: "info", OccurredAt: timestamppb.Now(),
		}},
	})
	if err == nil {
		t.Fatal("events for unknown node must fail")
	}
	if st, ok := status.FromError(err); !ok || st.Code() != codes.NotFound {
		t.Errorf("want NotFound, got %v", err)
	}
}

func TestReportEvents_TenantUsageWritesRedis(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	usage := &fakeUsageWriter{}
	client := startTestServerWithUsage(t, db, usage)

	tenantID := uuid.New()

	events := []*panelv1.Event{
		// Normal redis_used_mb event.
		{
			EventId: "0000000000000030", EventType: "tenant_usage",
			Severity: "info", Message: "tenant redis usage",
			Metadata: map[string]string{
				"tenant_id":     tenantID.String(),
				"redis_used_mb": "37",
			},
			OccurredAt: timestamppb.Now(),
		},
		// Second event updates the value.
		{
			EventId: "0000000000000031", EventType: "tenant_usage",
			Severity: "info",
			Metadata: map[string]string{
				"tenant_id":     tenantID.String(),
				"redis_used_mb": "42",
			},
			OccurredAt: timestamppb.Now(),
		},
		// Malformed redis_used_mb → skipped, no panic.
		{
			EventId: "0000000000000032", EventType: "tenant_usage",
			Severity: "info",
			Metadata: map[string]string{
				"tenant_id":     tenantID.String(),
				"redis_used_mb": "notanumber",
			},
			OccurredAt: timestamppb.Now(),
		},
		// Absent redis_used_mb key → no call (disk still works).
		{
			EventId: "0000000000000033", EventType: "tenant_usage",
			Severity: "info",
			Metadata: map[string]string{
				"tenant_id":    tenantID.String(),
				"disk_used_mb": "100",
			},
			OccurredAt: timestamppb.Now(),
		},
	}
	resp, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(), Events: events,
	})
	if err != nil {
		t.Fatalf("report events: %v", err)
	}
	if len(resp.AcceptedEventIds) != 4 {
		t.Errorf("want 4 accepted, got %d", len(resp.AcceptedEventIds))
	}

	// Last valid value should be 42.
	if got := usage.redis[tenantID]; got != 42 {
		t.Errorf("redis_used_mb: want last value 42, got %d", got)
	}
	// Disk from the absent-redis event must still be recorded.
	if got := usage.disk[tenantID]; got != 100 {
		t.Errorf("disk_used_mb: want 100 (from absent-redis event), got %d", got)
	}
}

// The panel gates tenant-facing controls on the reported capability set,
// so it must persist exactly what the agent claimed — normalised, but not
// invented.
func TestHeartbeat_PersistsCapabilities(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	client := startTestServer(t, db)

	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId:       nodeID.String(),
		SentAt:       timestamppb.New(time.Now().UTC()),
		Capabilities: []string{"waf", "waf", "  ", "NOT-A-TOKEN"},
	})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	if err != nil {
		t.Fatalf("get node_health: %v", err)
	}
	if !h.HasCapability("waf") {
		t.Fatalf("waf capability was not persisted: %+v", h.Capabilities)
	}
	if len(h.Capabilities) != 1 {
		t.Fatalf("capabilities = %v, want only the one valid token", h.Capabilities)
	}
}

// A node that reports nothing has no optional features. This is also what
// an agent predating the field sends, and the panel must not read the
// absence as "unknown, assume available".
func TestHeartbeat_NoCapabilitiesReportedStoresNone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	client := startTestServer(t, db)

	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId: nodeID.String(),
		SentAt: timestamppb.New(time.Now().UTC()),
	})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}

	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	if err != nil {
		t.Fatalf("get node_health: %v", err)
	}
	if len(h.Capabilities) != 0 {
		t.Fatalf("capabilities = %v, want none", h.Capabilities)
	}
	if h.HasCapability("waf") {
		t.Fatal("a node that reported nothing must not appear WAF-capable")
	}
}

// Capabilities follow the host: losing the WAF tree must clear the flag on
// the next beat, not leave a stale capability the panel keeps offering.
func TestHeartbeat_CapabilitiesAreReplacedNotAccumulated(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	client := startTestServer(t, db)

	for _, caps := range [][]string{{"waf"}, nil} {
		if _, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
			NodeId:       nodeID.String(),
			SentAt:       timestamppb.New(time.Now().UTC()),
			Capabilities: caps,
		}); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
	}

	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	if err != nil {
		t.Fatalf("get node_health: %v", err)
	}
	if h.HasCapability("waf") {
		t.Fatal("capability survived a beat that no longer reported it")
	}
}

func TestHeartbeatStaticStorage(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id, cleanup := createTestNode(t, db)
	defer cleanup()
	client := startTestServer(t, db)
	r := repo.NewNodeHealthRepo(db)
	send := func(load *panelv1.HostLoad) {
		t.Helper()
		_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{NodeId: id.String(), Load: load})
		if err != nil {
			t.Fatal(err)
		}
	}
	load := &panelv1.HostLoad{Storage: []*panelv1.StorageVolume{
		{Roles: []string{"system", "homes", "uploads"}, UsedBytes: 10, AvailableBytes: 90},
		{Roles: []string{"releases"}, UsedBytes: 90, AvailableBytes: 10, UsedInodes: 15, FreeInodes: 5},
	}}
	send(load)
	send(nil)
	h, err := r.Get(t.Context(), id)
	if err != nil || h == nil || len(h.Storage) != 2 || h.Storage[1].UsedInodes != 15 {
		t.Fatalf("storage lost on liveness-only heartbeat: %+v %v", h, err)
	}
	rows, err := r.LastHeartbeats(t.Context())
	if err != nil || len(rows[id].Storage) != 2 || rows[id].Storage[1].AvailableBytes != 10 {
		t.Fatalf("missing alert data: %+v %v", rows[id], err)
	}
	load.Storage[1].Roles = []string{"/private/path"}
	send(load)
	h, err = r.Get(t.Context(), id)
	if err != nil || len(h.Storage) != 2 || h.Storage[1].Roles[0] != "releases" {
		t.Fatalf("invalid sample replaced snapshot: %+v %v", h, err)
	}
}
