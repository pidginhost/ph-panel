package control

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type eventFailure struct{ err error }

func (w eventFailure) Insert(context.Context, *models.NodeEvent) (bool, error) {
	return false, w.err
}

type usageFailure struct{ failingUsageWriter }

func (usageFailure) UpdateDiskUsed(context.Context, uuid.UUID, uuid.UUID, int64) error {
	return &pq.Error{Code: "23514"}
}

func TestReportEventsRetriesDatabaseFailures(t *testing.T) {
	for _, failure := range []pq.Error{{Code: "23505"}, {Code: "23514"}, {Code: "54000"}, {Code: "22012"}} {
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
	}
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
