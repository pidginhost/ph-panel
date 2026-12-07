package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard/netguardtest"
)

func TestTenantCreationRejectsMissingUser(t *testing.T) {
	svc := NewNodePushService(nil, nil, NewEventDispatcher())
	account := &models.Account{ID: uuid.New(), UserID: uuid.New()}
	for _, user := range []*models.User{nil, {}} {
		tenant, err := svc.tenantSyncPayload(t.Context(), account, user, nil)
		require.Error(t, err)
		require.Nil(t, tenant)
	}
	req, err := svc.builders.TenantCreateRequest(t.Context(), account.ID, account, "", nil)
	require.Error(t, err)
	require.Nil(t, req)
}

// Replays still reach internal subscribers. A new event emitted by one of
// those subscribers must reach webhooks even in the replay's context.
func TestNodePushReplaySkipsOnlyReplayWebhooks(t *testing.T) {
	accountID, nodeID, domainID := uuid.New(), uuid.New(), uuid.New()
	r := accountResync{
		account: models.Account{ID: accountID},
		domains: []domainResync{{
			domain:     models.Domain{ID: domainID, AccountID: accountID},
			subdomains: []models.Subdomain{{ID: uuid.New()}},
			forwarders: []models.EmailForwarder{{ID: uuid.New()}},
		}},
		emails:   []models.EmailAccount{{ID: uuid.New()}},
		cronJobs: []models.CronJob{{ID: uuid.New()}},
	}
	wantTypes := []EventType{
		EventAccountCreated, EventDomainCreated, EventSubdomainCreated,
		EventEmailForwarderCreated, EventEmailCreated, EventCronJobCreated,
	}
	events := NewEventDispatcher()
	var received []Event
	for _, typ := range wantTypes {
		events.On(typ, func(_ context.Context, e Event) { received = append(received, e) })
	}
	events.On(EventDomainCreated, func(ctx context.Context, e Event) {
		events.Emit(ctx, Event{Type: EventDomainDnsChanged, AccountID: e.AccountID, Domain: e.Domain})
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	guard := netguardtest.Routed(map[string]string{"hooks.example.test": srv.Listener.Addr().String()})
	deliveries := &fakeWebhookDeliveries{}
	dispatcher := NewWebhookDispatcher(endpointsFor(accountID, "http://hooks.example.test/in"), deliveries, nil, nil).
		WithClient(newWebhookHTTPClient(guard)).
		WithSpawn(InlineSpawn(nil))
	RegisterWebhookDispatcher(events, dispatcher)

	svc := NewNodePushService(nil, nil, events)
	require.NoError(t, svc.replayAccount(t.Context(), nodeID, &r))
	require.Len(t, received, len(wantTypes), "all internal subscribers must still run")
	for i, event := range received {
		require.Equal(t, wantTypes[i], event.Type)
		require.True(t, event.Replay, "event %s must be marked as a replay", event.Type)
		require.Equal(t, accountID, event.AccountID)
		require.Equal(t, &nodeID, event.NodeID)
	}
	row := deliveries.only(t)
	require.Equal(t, string(EventDomainDnsChanged), row.EventType)
	require.Equal(t, "sent", row.Status, "the new event must be delivered during replay")

	events.Emit(t.Context(), Event{Type: EventAccountCreated, AccountID: accountID, Account: &r.account})
	rows := deliveries.snapshot()
	require.Len(t, rows, 2)
	require.Equal(t, string(EventAccountCreated), rows[1].EventType)
	require.Equal(t, "sent", rows[1].Status, "live events must still be delivered after replay")
}
