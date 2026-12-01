package control_test

import (
	"testing"

	"github.com/google/uuid"

	"google.golang.org/protobuf/types/known/timestamppb"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// A single node with a single tenant wrote ~120 node_events rows an
// hour, of which the overwhelming majority were periodic samples and
// per-step installer chatter. They drowned the operator-relevant rows in
// the admin Events feed and grow without bound at fleet scale, so the
// ingest boundary decides where each event belongs.
func TestReportEvents_RoutesTelemetryOutOfNodeEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	client := startTestServerWithMetrics(t, db, repo.NewNodeMetricRepo(db))

	events := []*panelv1.Event{
		{
			EventId: "1000000000000001", EventType: "cert_renewal_failed",
			Severity: "error", Message: "order failed", OccurredAt: timestamppb.Now(),
		},
		{
			EventId: "1000000000000002", EventType: "mail_queue_metrics",
			Severity: "info", ResourceType: "mail", ResourceId: "postfix",
			Metadata:   map[string]string{"queue_total": "7"},
			OccurredAt: timestamppb.Now(),
		},
		{
			EventId: "1000000000000003", EventType: "rspamd_metrics",
			Severity: "info", Metadata: map[string]string{"scanned": "12"},
			OccurredAt: timestamppb.Now(),
		},
		{
			EventId: "1000000000000004", EventType: "mail_queue_message",
			Severity: "info", ResourceType: "mail", ResourceId: "QUEUE1",
			Metadata:   map[string]string{"queue_id": "QUEUE1", "queue_name": "deferred"},
			OccurredAt: timestamppb.Now(),
		},
		{
			EventId: "1000000000000005", EventType: "runtime_progress",
			Severity:   "info",
			Metadata:   map[string]string{"operation": "provision", "step": "package_install", "status": "started"},
			OccurredAt: timestamppb.Now(),
		},
		{
			EventId: "1000000000000006", EventType: "runtime_progress",
			Severity:   "info",
			Metadata:   map[string]string{"operation": "provision", "step": "provision", "status": "completed"},
			OccurredAt: timestamppb.Now(),
		},
		{
			EventId: "1000000000000007", EventType: "runtime_progress",
			Severity:   "error",
			Metadata:   map[string]string{"operation": "provision", "step": "launch", "status": "failed"},
			OccurredAt: timestamppb.Now(),
		},
	}

	resp, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(), Events: events,
	})
	if err != nil {
		t.Fatalf("report events: %v", err)
	}
	// Everything is acknowledged: an event the panel deliberately does
	// not keep is still handled, and the agent must drop it from its
	// outbox rather than retry it forever.
	if len(resp.AcceptedEventIds) != len(events) {
		t.Fatalf("want %d accepted, got %d: %v", len(events), len(resp.AcceptedEventIds), resp.AcceptedEventIds)
	}

	stored, err := repo.NewNodeEventRepo(db).ListByNode(t.Context(), nodeID, 100)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	kept := map[string]bool{}
	for _, e := range stored {
		kept[e.EventID] = true
	}
	for _, id := range []string{"1000000000000001", "1000000000000006", "1000000000000007"} {
		if !kept[id] {
			t.Errorf("event %s must stay in node_events", id)
		}
	}
	for _, id := range []string{"1000000000000002", "1000000000000003", "1000000000000004", "1000000000000005"} {
		if kept[id] {
			t.Errorf("event %s is telemetry and must not land in node_events", id)
		}
	}

	metrics := repo.NewNodeMetricRepo(db)
	for _, tc := range []struct {
		metricType string
		wantKey    string
	}{
		{models.MetricTypeMailQueue, ""},
		{models.MetricTypeRspamd, ""},
		{models.MetricTypeMailQueueMsg, "QUEUE1"},
	} {
		rows, err := metrics.ListLatest(t.Context(), tc.metricType, 10)
		if err != nil {
			t.Fatalf("list %s: %v", tc.metricType, err)
		}
		if len(rows) != 1 {
			t.Fatalf("want 1 %s sample, got %d", tc.metricType, len(rows))
		}
		if rows[0].MetricKey != tc.wantKey {
			t.Errorf("%s metric_key = %q, want %q", tc.metricType, rows[0].MetricKey, tc.wantKey)
		}
	}
}

// tenant_usage and mailbox_usage already have an authoritative home in
// accounts / account_runtime_usage / mailboxes, so the event row is pure
// duplication. The side effect still has to run.
func TestReportEvents_TenantUsageIsNotStoredAsAnEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	usage := &fakeUsageWriter{}
	client := startTestServerWithUsage(t, db, usage)

	tenantID := "11111111-1111-1111-1111-111111111111"
	resp, err := client.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: nodeID.String(),
		Events: []*panelv1.Event{{
			EventId: "2000000000000001", EventType: "tenant_usage", Severity: "info",
			Metadata:   map[string]string{"tenant_id": tenantID, "disk_used_mb": "42"},
			OccurredAt: timestamppb.Now(),
		}},
	})
	if err != nil {
		t.Fatalf("report events: %v", err)
	}
	if len(resp.AcceptedEventIds) != 1 {
		t.Fatalf("want 1 accepted, got %d", len(resp.AcceptedEventIds))
	}
	if got := usage.disk[uuid.MustParse(tenantID)]; got != 42 {
		t.Errorf("disk_used_mb = %d, want 42; the side effect must survive the routing change", got)
	}

	stored, err := repo.NewNodeEventRepo(db).ListByNode(t.Context(), nodeID, 100)
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	if len(stored) != 0 {
		t.Errorf("tenant_usage must not be stored as an event, got %d rows", len(stored))
	}
}
