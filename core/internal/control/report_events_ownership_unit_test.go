package control

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
)

// placement maps a resource key to the node it is homed on. A key that
// is absent is unknown to the panel.
type placement map[string]uuid.UUID

func (p placement) home(nodeID uuid.UUID, key string) models.ResourceHome {
	owner, ok := p[key]
	switch {
	case !ok:
		return models.ResourceUnknown
	case owner == nodeID:
		return models.ResourceOnNode
	default:
		return models.ResourceOnOtherNode
	}
}

type nodeWrite struct {
	node uuid.UUID
	key  string
}

type placedUsageWriter struct {
	homes   placement
	homeErr error
	writes  []nodeWrite
}

func (w *placedUsageWriter) AccountHome(_ context.Context, nodeID, accountID uuid.UUID) (models.ResourceHome, error) {
	if w.homeErr != nil {
		return models.ResourceUnknown, w.homeErr
	}
	return w.homes.home(nodeID, accountID.String()), nil
}

func (w *placedUsageWriter) record(nodeID, accountID uuid.UUID) error {
	w.writes = append(w.writes, nodeWrite{node: nodeID, key: accountID.String()})
	return nil
}

func (w *placedUsageWriter) UpdateDiskUsed(_ context.Context, nodeID, accountID uuid.UUID, _ int64) error {
	return w.record(nodeID, accountID)
}
func (w *placedUsageWriter) UpdateBandwidthUsed(_ context.Context, nodeID, accountID uuid.UUID, _ int64) error {
	return w.record(nodeID, accountID)
}
func (w *placedUsageWriter) UpdateRedisUsed(_ context.Context, nodeID, accountID uuid.UUID, _ int64) error {
	return w.record(nodeID, accountID)
}
func (w *placedUsageWriter) UpdateRuntimeUsage(_ context.Context, nodeID, accountID uuid.UUID, _ float64, _, _ int) error {
	return w.record(nodeID, accountID)
}
func (w *placedUsageWriter) UpdateMemoryUsage(_ context.Context, nodeID, accountID uuid.UUID, _, _ int64) error {
	return w.record(nodeID, accountID)
}

type placedSSLWriter struct {
	homes   placement
	homeErr error
	writes  []nodeWrite
}

func (w *placedSSLWriter) DomainHome(_ context.Context, nodeID uuid.UUID, name string) (models.ResourceHome, error) {
	if w.homeErr != nil {
		return models.ResourceUnknown, w.homeErr
	}
	return w.homes.home(nodeID, name), nil
}

func (w *placedSSLWriter) UpdateSSLStatus(_ context.Context, nodeID uuid.UUID, name string, _ time.Time, _, _ string) error {
	w.writes = append(w.writes, nodeWrite{node: nodeID, key: name})
	return nil
}

type placedMailboxWriter struct {
	homes   placement
	homeErr error
	writes  []nodeWrite
}

func (w *placedMailboxWriter) MailboxHome(_ context.Context, nodeID uuid.UUID, address string) (models.ResourceHome, error) {
	if w.homeErr != nil {
		return models.ResourceUnknown, w.homeErr
	}
	return w.homes.home(nodeID, address), nil
}

func (w *placedMailboxWriter) UpdateUsageOnNode(_ context.Context, nodeID uuid.UUID, address string, _ int) error {
	w.writes = append(w.writes, nodeWrite{node: nodeID, key: address})
	return nil
}

func quietService() *Service {
	return NewService(nil, &recordingEventRepo{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// Every side effect is bound to the reporting node: writes carry its id
// so the repository can scope the statement, and identifiers the panel
// places elsewhere (or does not know) never reach a writer. Those events
// are still acknowledged; retrying them cannot change the answer.
func TestReportEventsAppliesSideEffectsOnlyToResourcesOnTheReportingNode(t *testing.T) {
	reporter, other := uuid.New(), uuid.New()
	ownTenant, foreignTenant, unknownTenant := uuid.New(), uuid.New(), uuid.New()

	usage := &placedUsageWriter{homes: placement{
		ownTenant.String():     reporter,
		foreignTenant.String(): other,
	}}
	ssl := &placedSSLWriter{homes: placement{
		"own.test":     reporter,
		"foreign.test": other,
	}}
	mailbox := &placedMailboxWriter{homes: placement{
		"me@own.test":     reporter,
		"me@foreign.test": other,
	}}
	svc := quietService().WithUsageWriter(usage).WithSSLStatusWriter(ssl).WithMailboxUsageWriter(mailbox)

	tenantUsage := func(id string, tenant uuid.UUID) *panelv1.Event {
		return &panelv1.Event{EventId: id, EventType: "tenant_usage", Metadata: map[string]string{
			"tenant_id":         tenant.String(),
			"disk_used_mb":      "1",
			"bandwidth_used_mb": "999999",
			"redis_used_mb":     "1",
			"cpu_pct_5min":      "1.5",
			"memory_used_mb":    "1",
		}}
	}
	mailboxUsage := func(id, address string) *panelv1.Event {
		return &panelv1.Event{EventId: id, EventType: "mailbox_usage",
			Metadata: map[string]string{"address": address, "used_mb": "5"}}
	}

	resp, err := svc.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: reporter.String(),
		Events: []*panelv1.Event{
			tenantUsage("own-usage", ownTenant),
			tenantUsage("foreign-usage", foreignTenant),
			tenantUsage("unknown-usage", unknownTenant),
			{EventId: "certs", EventType: "cert_renewed", Metadata: map[string]string{
				"domains":    "[own.test foreign.test www.own.test]",
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				"issuer":     "CA",
			}},
			mailboxUsage("own-mailbox", "me@own.test"),
			mailboxUsage("foreign-mailbox", "me@foreign.test"),
			mailboxUsage("unknown-mailbox", "me@unknown.test"),
		},
	})

	require.NoError(t, err)
	assert.Equal(t, []string{
		"own-usage", "foreign-usage", "unknown-usage", "certs",
		"own-mailbox", "foreign-mailbox", "unknown-mailbox",
	}, resp.AcceptedEventIds)

	require.Len(t, usage.writes, 5, "one write per usage figure, own tenant only")
	for _, w := range usage.writes {
		assert.Equal(t, nodeWrite{node: reporter, key: ownTenant.String()}, w)
	}
	assert.Equal(t, []nodeWrite{{node: reporter, key: "own.test"}}, ssl.writes)
	assert.Equal(t, []nodeWrite{{node: reporter, key: "me@own.test"}}, mailbox.writes)
}

// A failed placement lookup says nothing about the resource. Usage
// samples have no durable row, so they stay in the agent outbox and
// are resolved again on the next delivery.
func TestReportEventsRetriesUsageWhenPlacementLookupFails(t *testing.T) {
	reporter := uuid.New()
	lookupErr := errors.New("placement store unavailable")
	usage := &placedUsageWriter{homeErr: lookupErr}
	mailbox := &placedMailboxWriter{homeErr: lookupErr}
	ssl := &placedSSLWriter{homeErr: lookupErr}
	svc := quietService().WithUsageWriter(usage).WithSSLStatusWriter(ssl).WithMailboxUsageWriter(mailbox)

	resp, err := svc.ReportEvents(t.Context(), &panelv1.ReportEventsRequest{
		NodeId: reporter.String(),
		Events: []*panelv1.Event{
			{EventId: "usage", EventType: "tenant_usage",
				Metadata: map[string]string{"tenant_id": uuid.NewString(), "disk_used_mb": "1"}},
			{EventId: "mailbox", EventType: "mailbox_usage",
				Metadata: map[string]string{"address": "me@own.test", "used_mb": "1"}},
			{EventId: "certs", EventType: "cert_renewed", Metadata: map[string]string{
				"domains":    "[own.test]",
				"expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			}},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, []string{"certs"}, resp.AcceptedEventIds,
		"cert_renewed keeps its durable event row; the usage samples must be retried")
	assert.Empty(t, usage.writes)
	assert.Empty(t, mailbox.writes)
	assert.Empty(t, ssl.writes)
}
