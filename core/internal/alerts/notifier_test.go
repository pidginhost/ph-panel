package alerts_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// fakeAlertReader returns a fixed list of pending alerts and records
// MarkNotified calls.
type fakeAlertReader struct {
	pending  []models.Alert
	markedID []uuid.UUID
	markedAt []time.Time
	markErr  error
	listErr  error
}

func (r *fakeAlertReader) ListPendingNotify(_ context.Context, _ time.Duration, _ time.Time) ([]models.Alert, error) {
	return r.pending, r.listErr
}
func (r *fakeAlertReader) MarkNotified(_ context.Context, id uuid.UUID, now time.Time) error {
	if r.markErr != nil {
		return r.markErr
	}
	r.markedID = append(r.markedID, id)
	r.markedAt = append(r.markedAt, now)
	return nil
}

type fakeDeliveryRecorder struct {
	count atomic.Int64
	rows  []models.AlertDelivery
}

func (r *fakeDeliveryRecorder) Insert(_ context.Context, d *models.AlertDelivery) error {
	r.count.Add(1)
	r.rows = append(r.rows, *d)
	d.ID = r.count.Load()
	d.DeliveredAt = time.Now()
	return nil
}

// fakeChannel records every Deliver call. Configurable per-call result.
type fakeChannel struct {
	id          uuid.UUID
	minSeverity string
	results     []alerts.DeliveryResult // pop one per call
	calls       []alerts.Payload
}

func (c *fakeChannel) ID() uuid.UUID       { return c.id }
func (c *fakeChannel) MinSeverity() string { return c.minSeverity }
func (c *fakeChannel) Deliver(_ context.Context, p alerts.Payload) alerts.DeliveryResult {
	c.calls = append(c.calls, p)
	if len(c.results) == 0 {
		return alerts.DeliveryResult{Status: "sent"}
	}
	r := c.results[0]
	c.results = c.results[1:]
	return r
}

func newFiringAlert(severity string) models.Alert {
	now := time.Now().UTC()
	return models.Alert{
		ID: uuid.New(), Rule: "test", ScopeKey: "k",
		Severity: severity, Message: "x",
		Metadata:     []byte(`{}`),
		FirstFiredAt: now, LastFiredAt: now,
	}
}

func TestNotifier_FirstFireDeliversAndMarks(t *testing.T) {
	a := newFiringAlert(models.AlertSeverityWarn)
	reader := &fakeAlertReader{pending: []models.Alert{a}}
	rec := &fakeDeliveryRecorder{}
	ch := &fakeChannel{id: uuid.New(), minSeverity: models.AlertSeverityWarn}

	n, err := alerts.NewNotifier(alerts.NotifierDeps{
		Alerts: reader, Deliveries: rec,
		Channels: func(_ context.Context) ([]alerts.Channel, error) {
			return []alerts.Channel{ch}, nil
		},
		ReNotifyAfter: 24 * time.Hour,
	})
	require.NoError(t, err)
	require.NoError(t, n.Drain(context.Background(), time.Now()))

	require.Len(t, ch.calls, 1, "channel should be delivered to once")
	assert.Equal(t, "firing", ch.calls[0].State)
	require.Len(t, rec.rows, 1)
	require.Len(t, reader.markedID, 1, "successful all-channels delivery should bump last_notified_at")
	assert.Equal(t, a.ID, reader.markedID[0])
}

func TestNotifier_PartialFailureDoesNotBumpLastNotified(t *testing.T) {
	a := newFiringAlert(models.AlertSeverityError)
	reader := &fakeAlertReader{pending: []models.Alert{a}}
	rec := &fakeDeliveryRecorder{}
	good := &fakeChannel{id: uuid.New(), minSeverity: models.AlertSeverityWarn}
	bad := &fakeChannel{
		id: uuid.New(), minSeverity: models.AlertSeverityWarn,
		results: []alerts.DeliveryResult{{Status: "failed", Error: "boom"}},
	}

	n, err := alerts.NewNotifier(alerts.NotifierDeps{
		Alerts: reader, Deliveries: rec,
		Channels: func(_ context.Context) ([]alerts.Channel, error) {
			return []alerts.Channel{good, bad}, nil
		},
		ReNotifyAfter: 24 * time.Hour,
	})
	require.NoError(t, err)
	require.NoError(t, n.Drain(context.Background(), time.Now()))

	assert.Len(t, ch_safeCalls(good), 1)
	assert.Len(t, ch_safeCalls(bad), 1)
	require.Len(t, rec.rows, 2, "every attempt is recorded")
	assert.Empty(t, reader.markedID, "partial failure must NOT bump last_notified_at")
}

func ch_safeCalls(c *fakeChannel) []alerts.Payload {
	if c == nil {
		return nil
	}
	return c.calls
}

func TestNotifier_SeverityFilterSkipsLowAlerts(t *testing.T) {
	a := newFiringAlert(models.AlertSeverityWarn)
	reader := &fakeAlertReader{pending: []models.Alert{a}}
	rec := &fakeDeliveryRecorder{}
	errOnly := &fakeChannel{id: uuid.New(), minSeverity: models.AlertSeverityError}

	n, err := alerts.NewNotifier(alerts.NotifierDeps{
		Alerts: reader, Deliveries: rec,
		Channels: func(_ context.Context) ([]alerts.Channel, error) {
			return []alerts.Channel{errOnly}, nil
		},
		ReNotifyAfter: 24 * time.Hour,
	})
	require.NoError(t, err)
	require.NoError(t, n.Drain(context.Background(), time.Now()))

	assert.Empty(t, errOnly.calls, "warn alert must NOT reach error-only channel")
	require.Len(t, reader.markedID, 1, "no applicable channel → mark notified to avoid replay")
	assert.Empty(t, rec.rows, "no delivery recorded when no channel matched")
}

func TestNotifier_NoChannelsConfiguredIsNotAnError(t *testing.T) {
	a := newFiringAlert(models.AlertSeverityWarn)
	reader := &fakeAlertReader{pending: []models.Alert{a}}
	rec := &fakeDeliveryRecorder{}

	n, err := alerts.NewNotifier(alerts.NotifierDeps{
		Alerts: reader, Deliveries: rec,
		Channels: func(_ context.Context) ([]alerts.Channel, error) {
			return nil, nil
		},
		ReNotifyAfter: 24 * time.Hour,
	})
	require.NoError(t, err)
	require.NoError(t, n.Drain(context.Background(), time.Now()))
	assert.Empty(t, reader.markedID, "with no channels we MUST NOT bump last_notified_at — operator may add a channel later")
}

func TestNotifier_ResolvedStateIsDelivered(t *testing.T) {
	resolved := time.Now().UTC().Add(-time.Minute)
	a := newFiringAlert(models.AlertSeverityWarn)
	a.ResolvedAt = &resolved
	reader := &fakeAlertReader{pending: []models.Alert{a}}
	rec := &fakeDeliveryRecorder{}
	ch := &fakeChannel{id: uuid.New(), minSeverity: models.AlertSeverityWarn}

	n, err := alerts.NewNotifier(alerts.NotifierDeps{
		Alerts: reader, Deliveries: rec,
		Channels: func(_ context.Context) ([]alerts.Channel, error) {
			return []alerts.Channel{ch}, nil
		},
		ReNotifyAfter: 24 * time.Hour,
	})
	require.NoError(t, err)
	require.NoError(t, n.Drain(context.Background(), time.Now()))

	require.Len(t, ch.calls, 1)
	assert.Equal(t, "resolved", ch.calls[0].State)
}
