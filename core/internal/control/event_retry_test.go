package control

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type eventFailure struct{ err error }

func (w eventFailure) Insert(context.Context, *models.NodeEvent) (bool, error) {
	return false, w.err
}

type metricFailure struct{ err error }

func (w metricFailure) Insert(context.Context, *models.NodeMetric) (bool, error) {
	return false, w.err
}

type usageFailure struct{ failingUsageWriter }

func (usageFailure) UpdateDiskUsed(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return &pq.Error{Code: "23514"}
}

func TestReportEventsRetriesDatabaseFailures(t *testing.T) {
	for _, failure := range []pq.Error{
		{Code: "23505"}, {Code: "23514"}, {Code: "54000"}, {Code: "22012"},
		{Code: "22001"}, {Code: "22021"}, {Code: "22008"},
	} {
		t.Run(string(failure.Code), func(t *testing.T) {
			s := quietService().WithUsageWriter(usageFailure{})
			s.events = eventFailure{fmt.Errorf("insert: %w", &failure)}
			resp, err := s.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{NodeId: uuid.NewString(), Events: []*panelv1.Event{
				{EventId: "one", EventType: "service_down"},
				{EventId: "two", EventType: "tenant_usage", Metadata: map[string]string{"tenant_id": uuid.NewString(), "disk_used_mb": "7"}},
			}})
			require.NoError(t, err)
			require.Empty(t, resp.AcceptedEventIds)
		})
		t.Run("metric-"+string(failure.Code), func(t *testing.T) {
			s := quietService().WithMetricWriter(metricFailure{fmt.Errorf("insert: %w", &failure)})
			resp, err := s.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{NodeId: uuid.NewString(), Events: []*panelv1.Event{
				{EventId: "one", EventType: "mail_queue_metrics", Severity: "unused by metrics"},
			}})
			require.Equal(t, codes.Internal, status.Code(err))
			require.Nil(t, resp)
		})
	}
}

func TestReportEventsKeepsSamplesWithInvalidTimestamps(t *testing.T) {
	events := &recordingEventRepo{}
	metrics := &recordingMetricWriter{}
	s := quietService().WithMetricWriter(metrics)
	s.events = events
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	invalid := timestamppb.New(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC))
	resp, err := s.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{NodeId: uuid.NewString(), Events: []*panelv1.Event{
		{EventId: "event", EventType: "service_down", OccurredAt: invalid},
		{EventId: "metric", EventType: "mail_queue_metrics", OccurredAt: invalid},
	}})
	require.NoError(t, err)
	require.Equal(t, []string{"event", "metric"}, resp.AcceptedEventIds)
	require.Len(t, events.inserted, 1)
	require.Equal(t, now, events.inserted[0].OccurredAt)
	require.Len(t, metrics.inserted, 1)
	require.Equal(t, now, metrics.inserted[0].SampledAt)
}

func TestReportEventsDoesNotRepairMalformedUsage(t *testing.T) {
	node, account := uuid.New(), uuid.New()
	w := &placedUsageWriter{homes: placement{account.String(): node}}
	s := quietService().WithUsageWriter(w)
	resp, err := s.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{NodeId: node.String(), Events: []*panelv1.Event{
		{EventId: "sample", EventType: "tenant_usage", Metadata: map[string]string{"tenant_id": account.String(), "disk_used_mb": "1\x002", "cpu_pct_5min": "0\x00"}},
	}})
	require.NoError(t, err)
	require.Equal(t, []string{"sample"}, resp.AcceptedEventIds)
	require.Empty(t, w.writes)
}
