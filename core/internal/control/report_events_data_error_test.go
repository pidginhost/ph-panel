package control_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// The agent delivers events in order and resends whatever is not
// acknowledged, so a value the database can never store must not come back.
func TestReportEventsUnstorableDataDoesNotBlockTheQueue(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	tenant := seedHomedTenant(t, db, nodeID, 0)
	svc := newProductionShapedControlService(db).WithMetricWriter(repo.NewNodeMetricRepo(db))

	var longID strings.Builder
	for range 200 {
		longID.WriteString(uuid.NewString())
	}
	events := []*panelv1.Event{
		{EventId: "nul-text", EventType: "service_down", Message: "log line \x00 tail", ResourceId: "a\x00b",
			Metadata: map[string]string{"li\x00ne": "x\x00y"}},
		{EventId: "nul-metric", EventType: "mail_queue_message",
			Metadata: map[string]string{"queue_id": "4b\x00Qabc", "reason": "bad \x00 reply"}},
		{EventId: "bad\x00id", EventType: "service_down"},
		{EventId: "long-severity", EventType: "service_down", Severity: "longer-than-ten"},
		{EventId: "range", EventType: "tenant_usage", Metadata: map[string]string{
			"tenant_id": tenant.accountID.String(), "concurrent_procs": "4294967296", "cpu_pct_5min": "12.5", "disk_used_mb": "7"}},
		{EventId: "mailbox-range", EventType: "mailbox_usage", Metadata: map[string]string{
			"address": tenant.mailbox, "used_mb": "4294967296"}},
		{EventId: "large-index", EventType: "service_down", ResourceType: "log", ResourceId: longID.String()},
		{EventId: "last", EventType: "service_down", Message: "fine"},
	}
	want := make([]string, 0, len(events))
	for _, ev := range events {
		want = append(want, ev.EventId)
	}

	resp, err := svc.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{NodeId: nodeID.String(), Events: events})
	require.NoError(t, err)
	assert.Equal(t, want, resp.AcceptedEventIds)

	var message, resource, metadata string
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT message, resource_id, metadata::text FROM node_events WHERE node_id = $1 AND event_id = 'nul-text'`,
		nodeID).Scan(&message, &resource, &metadata))
	assert.Equal(t, "log line  tail", message)
	assert.Equal(t, "ab", resource)
	assert.JSONEq(t, `{"line":"xy"}`, metadata)
	var key string
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT metric_key FROM node_metrics WHERE node_id = $1`, nodeID).Scan(&key))
	assert.Equal(t, "4bQabc", key)
	assert.Equal(t, int64(7), snapshotTenant(t, db, tenant).diskUsedMB)
	var cpu float64
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT cpu_pct_5min FROM accounts WHERE id = $1", tenant.accountID).Scan(&cpu))
	assert.Equal(t, 12.5, cpu)
	var kept int
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT count(*) FROM node_events WHERE node_id = $1`, nodeID).Scan(&kept))
	assert.Equal(t, 2, kept)
}

// An outage is not the event's fault: it must be sent again.
func TestReportEventsRetriesWhenTheDatabaseIsAway(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	require.NoError(t, db.Close())
	svc := newProductionShapedControlService(db)

	resp, err := svc.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: uuid.NewString(),
		Events: []*panelv1.Event{
			{EventId: "one", EventType: "service_down"},
			{EventId: "two", EventType: "tenant_usage", Metadata: map[string]string{
				"tenant_id": uuid.NewString(), "disk_used_mb": "7"}},
		},
	})
	require.NoError(t, err)
	assert.Empty(t, resp.AcceptedEventIds)
}
