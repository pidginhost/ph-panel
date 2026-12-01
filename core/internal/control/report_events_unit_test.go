package control

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
)

type recordingEventRepo struct {
	inserted []*models.NodeEvent
}

func (r *recordingEventRepo) Insert(_ context.Context, event *models.NodeEvent) (bool, error) {
	r.inserted = append(r.inserted, event)
	return true, nil
}

type failingMetricWriter struct{}

func (failingMetricWriter) Insert(context.Context, *models.NodeMetric) (bool, error) {
	return false, errors.Join(errors.New("insert metric"), &pq.Error{Code: "23503"})
}

type recordingMetricWriter struct {
	inserted []*models.NodeMetric
}

func (r *recordingMetricWriter) Insert(_ context.Context, metric *models.NodeMetric) (bool, error) {
	r.inserted = append(r.inserted, metric)
	return true, nil
}

type orderedFailingMetricWriter struct {
	inserted []*models.NodeMetric
	failType string
}

func (w *orderedFailingMetricWriter) Insert(_ context.Context, metric *models.NodeMetric) (bool, error) {
	if metric.MetricType == w.failType {
		return false, errors.New("metric store unavailable")
	}
	w.inserted = append(w.inserted, metric)
	return true, nil
}

// failingUsageWriter places every account on the reporting node and
// fails every write.
type failingUsageWriter struct{}

func (failingUsageWriter) AccountHome(context.Context, uuid.UUID, uuid.UUID) (models.ResourceHome, error) {
	return models.ResourceOnNode, nil
}
func (failingUsageWriter) UpdateDiskUsed(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return errors.New("usage store unavailable")
}
func (failingUsageWriter) UpdateBandwidthUsed(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return errors.New("usage store unavailable")
}
func (failingUsageWriter) UpdateRedisUsed(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return errors.New("usage store unavailable")
}
func (failingUsageWriter) UpdateRuntimeUsage(context.Context, uuid.UUID, uuid.UUID, float64, int, int) error {
	return errors.New("usage store unavailable")
}
func (failingUsageWriter) UpdateMemoryUsage(context.Context, uuid.UUID, uuid.UUID, int64, int64) error {
	return errors.New("usage store unavailable")
}

// failingMailboxWriter places every mailbox on the reporting node and
// fails every write.
type failingMailboxWriter struct{}

func (failingMailboxWriter) MailboxHome(context.Context, uuid.UUID, string) (models.ResourceHome, error) {
	return models.ResourceOnNode, nil
}
func (failingMailboxWriter) UpdateUsageOnNode(context.Context, uuid.UUID, string, int) error {
	return errors.New("mailbox store unavailable")
}

func TestReportEventsMetricFKViolationAbortsBatch(t *testing.T) {
	events := &recordingEventRepo{}
	service := NewService(nil, events, nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil))).WithMetricWriter(failingMetricWriter{})

	resp, err := service.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: uuid.NewString(),
		Events: []*panelv1.Event{
			{EventId: "metric", EventType: models.MetricTypeMailQueue},
			{EventId: "must-not-run", EventType: "service_down"},
		},
	})

	require.Error(t, err)
	assert.Nil(t, resp)
	assert.Equal(t, codes.NotFound, status.Code(err))
	assert.Empty(t, events.inserted, "the event after the FK violation must not be processed")
}

func TestReportEventsMetricFailurePreservesDeliveryOrder(t *testing.T) {
	tests := []struct {
		name         string
		failType     string
		wantInserted []string
	}{
		{name: "aggregate", failType: models.MetricTypeMailQueue, wantInserted: []string{}},
		{
			name:         "message",
			failType:     models.MetricTypeMailQueueMsg,
			wantInserted: []string{models.MetricTypeMailQueue},
		},
		{
			name:     "rspamd",
			failType: models.MetricTypeRspamd,
			wantInserted: []string{
				models.MetricTypeMailQueue,
				models.MetricTypeMailQueueMsg,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			metrics := &orderedFailingMetricWriter{failType: tt.failType}
			service := NewService(nil, &recordingEventRepo{}, nil, nil,
				slog.New(slog.NewTextHandler(io.Discard, nil))).WithMetricWriter(metrics)

			resp, err := service.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
				NodeId: uuid.NewString(),
				Events: []*panelv1.Event{
					{EventId: "aggregate", EventType: models.MetricTypeMailQueue},
					{EventId: "message", EventType: models.MetricTypeMailQueueMsg,
						Metadata: map[string]string{"queue_id": "ABC123"}},
					{EventId: "later", EventType: models.MetricTypeRspamd},
				},
			})

			require.Error(t, err)
			assert.Nil(t, resp, "the agent must retry the ordered batch from the failed row")
			assert.Equal(t, codes.Internal, status.Code(err))
			insertedTypes := make([]string, 0, len(metrics.inserted))
			for _, metric := range metrics.inserted {
				insertedTypes = append(insertedTypes, metric.MetricType)
			}
			assert.Equal(t, tt.wantInserted, insertedTypes,
				"later samples must not overtake a failed queue snapshot row")
		})
	}
}

func TestKeepAsEventPreservesFailuresAndOperationOutcomes(t *testing.T) {
	tests := []struct {
		name  string
		event *panelv1.Event
		want  bool
	}{
		{
			name: "info failure from an intermediate step",
			event: &panelv1.Event{EventType: "runtime_progress", Severity: models.EventSeverityInfo,
				Metadata: map[string]string{"operation": "provision", "step": "launch", "status": "failed"}},
			want: true,
		},
		{
			name: "completed intermediate step",
			event: &panelv1.Event{EventType: "runtime_progress", Severity: models.EventSeverityInfo,
				Metadata: map[string]string{"operation": "provision", "step": "launch", "status": "completed"}},
			want: false,
		},
		{
			name: "completed operation",
			event: &panelv1.Event{EventType: "runtime_progress", Severity: models.EventSeverityInfo,
				Metadata: map[string]string{"operation": "provision", "step": "provision", "status": "completed"}},
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, keepAsEvent(tt.event))
		})
	}
}

// The alert rules read runtime and DNS zone health from node_events, so
// both halves of each pair need a row, the info recovery included.
func TestKeepAsEventStoresStateEvents(t *testing.T) {
	for _, tt := range []struct{ eventType, severity string }{
		{"runtime_degraded", models.EventSeverityError},
		{"runtime_recovered", models.EventSeverityInfo},
		{"dns_zone_expiring", models.EventSeverityError},
		{"dns_zone_ok", models.EventSeverityInfo},
	} {
		assert.True(t, keepAsEvent(&panelv1.Event{EventType: tt.eventType, Severity: tt.severity}), tt.eventType)
	}
}

func TestReportEventsAcknowledgesEveryDeliberatelyUnstoredEvent(t *testing.T) {
	events := &recordingEventRepo{}
	metrics := &recordingMetricWriter{}
	service := NewService(nil, events, nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil))).WithMetricWriter(metrics)

	resp, err := service.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: uuid.NewString(),
		Events: []*panelv1.Event{
			{EventId: "metric", EventType: models.MetricTypeRspamd},
			{EventId: "usage", EventType: "tenant_usage"},
			{EventId: "progress", EventType: "runtime_progress", Severity: models.EventSeverityInfo,
				Metadata: map[string]string{"operation": "provision", "step": "launch", "status": "started"}},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"metric", "usage", "progress"}, resp.AcceptedEventIds)
	assert.Empty(t, events.inserted)
	require.Len(t, metrics.inserted, 1)
	assert.Equal(t, "metric", metrics.inserted[0].EventID)
}

func TestReportEventsRetriesSideEffectOnlyEventsWhenTheirWriteFails(t *testing.T) {
	service := NewService(nil, &recordingEventRepo{}, nil, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil))).
		WithUsageWriter(failingUsageWriter{}).
		WithMailboxUsageWriter(failingMailboxWriter{})
	tenantID := uuid.NewString()

	resp, err := service.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: uuid.NewString(),
		Events: []*panelv1.Event{
			{EventId: "usage", EventType: "tenant_usage",
				Metadata: map[string]string{"tenant_id": tenantID, "disk_used_mb": "42"}},
			{EventId: "mailbox", EventType: "mailbox_usage",
				Metadata: map[string]string{"address": "me@example.test", "used_mb": "7"}},
			{EventId: "progress", EventType: "runtime_progress", Severity: models.EventSeverityInfo,
				Metadata: map[string]string{"operation": "provision", "step": "launch", "status": "started"}},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"progress"}, resp.AcceptedEventIds,
		"events without a durable row must remain in the outbox until their state write succeeds")
}
