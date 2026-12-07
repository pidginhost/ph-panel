package service

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard/netguardtest"
)

// A tenant registers any URL it likes, and any of its own actions (creating a
// cron job, say) fires a delivery from the panel host. A webhook pointed at the
// panel's loopback must never connect: the address is refused at dial time,
// and the row the tenant reads back says only that the address was blocked.
func TestWebhookDeliveryRefusesALoopbackTarget(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	accountID := uuid.New()
	deliveries := &fakeWebhookDeliveries{}
	d := NewWebhookDispatcher(endpointsFor(accountID, srv.URL+"/hook"), deliveries, nil, nil).
		WithSpawn(InlineSpawn(nil))

	d.Handle(t.Context(), Event{Type: EventCronJobCreated, AccountID: accountID})

	require.Zero(t, hits.Load(), "the loopback listener must never see the request")
	row := deliveries.only(t)
	require.Equal(t, "failed", row.Status)
	require.Equal(t, 1, row.Attempts, "a blocked address is a policy answer; retrying it only burns time")
	require.Nil(t, row.HTTPStatus)
	require.Equal(t, "blocked address", row.Error)

	host, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	require.NoError(t, err)
	require.NotContains(t, row.Error, host)
	require.NotContains(t, row.Error, port)
}

// Alert channels may reach a receiver on the operator's private network;
// tenant webhooks may not. The same name resolving to the same private
// address an alert channel is allowed to use is refused for a tenant, before
// any connection is made.
func TestWebhookDeliveryRefusesAPrivateNetworkTarget(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	client := newWebhookHTTPClient(netguardtest.RoutedAt(map[string]netguardtest.Route{
		"receiver.corp.example.com": {Addr: netip.MustParseAddr("10.0.0.5"), Target: srv.Listener.Addr().String()},
	}))

	accountID := uuid.New()
	deliveries := &fakeWebhookDeliveries{}
	d := NewWebhookDispatcher(endpointsFor(accountID, "http://receiver.corp.example.com:9093/api/v2/alerts"), deliveries, nil, nil).
		WithClient(client).
		WithSpawn(InlineSpawn(nil))

	d.Handle(t.Context(), Event{Type: EventCronJobCreated, AccountID: accountID})

	require.Zero(t, hits.Load(), "the private receiver must never see a tenant's request")
	row := deliveries.only(t)
	require.Equal(t, "failed", row.Status)
	require.Equal(t, 1, row.Attempts)
	require.Equal(t, "blocked address", row.Error)
}

// The panel host and its fleet nodes are public, so the address-class rule
// passes them; a tenant webhook aimed at one is refused by the deny list the
// dispatcher is built with, before any connection is made.
func TestWebhookDeliveryRefusesAFleetAddress(t *testing.T) {
	var denyCalls atomic.Int32
	deny := func(context.Context) ([]netip.Addr, error) {
		denyCalls.Add(1)
		return []netip.Addr{netip.MustParseAddr("93.184.216.10")}, nil
	}
	accountID := uuid.New()
	deliveries := &fakeWebhookDeliveries{}
	d := NewWebhookDispatcher(endpointsFor(accountID, "http://93.184.216.10/hook"), deliveries, deny, nil).
		WithSpawn(InlineSpawn(nil))

	d.Handle(t.Context(), Event{Type: EventCronJobCreated, AccountID: accountID})

	require.NotZero(t, denyCalls.Load(), "the dispatcher's client must consult the deny list")
	row := deliveries.only(t)
	require.Equal(t, "failed", row.Status)
	require.Equal(t, 1, row.Attempts)
	require.Equal(t, "blocked address", row.Error)
	require.NotContains(t, row.Error, "93.184.216.10")
}

// Event webhooks connect only to ports 80 and 443. A URL saved on another
// port before that rule existed is refused when it is used, with a reason the
// tenant can act on, and is not retried.
func TestWebhookDeliveryRefusesAPortOtherThan80Or443(t *testing.T) {
	accountID := uuid.New()
	deliveries := &fakeWebhookDeliveries{}
	d := NewWebhookDispatcher(endpointsFor(accountID, "http://93.184.216.34:8080/hook"), deliveries, nil, nil).
		WithSpawn(InlineSpawn(nil))

	d.Handle(t.Context(), Event{Type: EventCronJobCreated, AccountID: accountID})

	row := deliveries.only(t)
	require.Equal(t, "failed", row.Status)
	require.Equal(t, 1, row.Attempts, "a refused port is a policy answer; retrying it only burns time")
	require.Nil(t, row.HTTPStatus)
	require.Equal(t, "port not allowed", row.Error)
}

// A service that does not speak HTTP answers the request with its own
// greeting, and the HTTP client quotes that greeting in its error. Stored
// verbatim, the delivery log becomes a banner grabber for whatever listens
// on the panel host.
func TestWebhookDeliveryDoesNotReadABannerFromTheLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() }) //nolint:errcheck
	var accepted atomic.Int32
	go serveBanner(ln, &accepted)

	accountID := uuid.New()
	deliveries := &fakeWebhookDeliveries{}
	d := NewWebhookDispatcher(endpointsFor(accountID, "http://"+ln.Addr().String()+"/"), deliveries, nil, nil).
		WithSpawn(InlineSpawn(nil))

	d.Handle(t.Context(), Event{Type: EventCronJobCreated, AccountID: accountID})

	require.Zero(t, accepted.Load(), "the listener must never accept a connection")
	row := deliveries.only(t)
	require.NotContains(t, row.Error, "internal-build-7")
	require.Equal(t, "blocked address", row.Error)
}

const testBanner = "SSH-2.0-OpenSSH_9.6p1 internal-build-7\r\n"

func serveBanner(ln net.Listener, accepted *atomic.Int32) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		accepted.Add(1)
		// Answer after the request arrives, as a service replying to it
		// would, so the client parses the reply as a response.
		conn.Read(make([]byte, 4096))  //nolint:errcheck // any request is enough
		conn.Write([]byte(testBanner)) //nolint:errcheck // the peer may already be gone; the test reads the client side
		conn.Close()                   //nolint:errcheck
	}
}

func endpointsFor(accountID uuid.UUID, urls ...string) *fakeWebhookEndpoints {
	f := &fakeWebhookEndpoints{}
	for i, u := range urls {
		f.rows = append(f.rows, models.WebhookEndpoint{
			ID:         uuid.New(),
			AccountID:  &accountID,
			Name:       "hook-" + string(rune('a'+i)),
			URL:        u,
			EventTypes: []string{"*"},
			Enabled:    true,
		})
	}
	return f
}

// fakeWebhookEndpoints returns the rows an account's event fans out to: its
// own and the panel-wide ones, as ListEnabledForEvent does.
type fakeWebhookEndpoints struct {
	mu   sync.Mutex
	rows []models.WebhookEndpoint
}

func (f *fakeWebhookEndpoints) ListEnabledForEvent(_ context.Context, _ string, accountID uuid.UUID) ([]models.WebhookEndpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []models.WebhookEndpoint
	for _, row := range f.rows {
		if row.AccountID == nil || *row.AccountID == accountID {
			out = append(out, row)
		}
	}
	return out, nil
}

type fakeWebhookDeliveries struct {
	mu    sync.Mutex
	rows  map[uuid.UUID]*models.WebhookDelivery
	order []uuid.UUID
}

func (f *fakeWebhookDeliveries) Insert(_ context.Context, d *models.WebhookDelivery) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rows == nil {
		f.rows = map[uuid.UUID]*models.WebhookDelivery{}
	}
	d.ID = uuid.New()
	row := *d
	f.rows[d.ID] = &row
	f.order = append(f.order, d.ID)
	return nil
}

func (f *fakeWebhookDeliveries) MarkResult(_ context.Context, id uuid.UUID, status string, attempts int, httpStatus *int, errText string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	row := f.rows[id]
	row.Status = status
	row.Attempts = attempts
	row.HTTPStatus = httpStatus
	row.Error = errText
	return nil
}

func (f *fakeWebhookDeliveries) snapshot() []models.WebhookDelivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]models.WebhookDelivery, 0, len(f.order))
	for _, id := range f.order {
		out = append(out, *f.rows[id])
	}
	return out
}

func (f *fakeWebhookDeliveries) only(t *testing.T) models.WebhookDelivery {
	t.Helper()
	rows := f.snapshot()
	require.Len(t, rows, 1)
	return rows[0]
}

// A redirect is refused, not followed: the second hop is where a public
// receiver would bounce the panel to an internal address, and even a public
// second hop would receive a signed body its owner never registered for.
func TestWebhookDeliveryDoesNotFollowARedirect(t *testing.T) {
	var secondHits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		secondHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(second.Close)

	for _, location := range []string{
		second.URL + "/internal",
		"http://next.example.test/landing",
	} {
		t.Run(location, func(t *testing.T) {
			var firstHits atomic.Int32
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				firstHits.Add(1)
				http.Redirect(w, r, location, http.StatusFound)
			}))
			t.Cleanup(first.Close)
			guard := netguardtest.Routed(map[string]string{
				"hooks.example.test": first.Listener.Addr().String(),
				"next.example.test":  second.Listener.Addr().String(),
			})

			accountID := uuid.New()
			deliveries := &fakeWebhookDeliveries{}
			d := NewWebhookDispatcher(endpointsFor(accountID, "http://hooks.example.test/in"), deliveries, nil, nil).
				WithClient(guard.HTTPClient(2*time.Second, false)).
				WithSpawn(InlineSpawn(nil))

			d.Handle(t.Context(), Event{Type: EventCronJobCreated, AccountID: accountID})

			require.Zero(t, secondHits.Load(), "the redirect target must never be contacted")
			require.EqualValues(t, 1, firstHits.Load(), "a redirect is a configuration answer, not a transient one")
			row := deliveries.only(t)
			require.Equal(t, "failed", row.Status)
			require.NotNil(t, row.HTTPStatus)
			require.Equal(t, http.StatusFound, *row.HTTPStatus)
			require.Equal(t, "HTTP 302", row.Error)
		})
	}
}

// A public target that fails still must not hand its words back: the error
// the tenant reads is a fixed category, never the client's error text.
func TestWebhookDeliveryRecordsAGenericReasonForAFailedConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { ln.Close() }) //nolint:errcheck
	var accepted atomic.Int32
	go serveBanner(ln, &accepted)
	guard := netguardtest.Routed(map[string]string{"hooks.example.test": ln.Addr().String()})

	accountID := uuid.New()
	deliveries := &fakeWebhookDeliveries{}
	d := NewWebhookDispatcher(endpointsFor(accountID, "http://hooks.example.test/in"), deliveries, nil, nil).
		WithClient(guard.HTTPClient(2*time.Second, false)).
		WithSpawn(InlineSpawn(nil))

	d.Handle(t.Context(), Event{Type: EventCronJobCreated, AccountID: accountID})

	require.EqualValues(t, 3, accepted.Load(), "a broken connection is worth retrying")
	row := deliveries.only(t)
	require.Equal(t, "dead", row.Status)
	require.Equal(t, 3, row.Attempts)
	require.Equal(t, "connection failed", row.Error)
	require.NotContains(t, row.Error, "internal-build-7")
}

// When an account's queue is full, the delivery is refused before any attempt
// and the tenant sees why in the delivery log rather than a silent gap.
func TestWebhookDispatcherRecordsARefusedDelivery(t *testing.T) {
	accountID := uuid.New()
	urls := make([]string, models.WebhookMaxEndpoints)
	for i := range urls {
		urls[i] = "https://hooks.example.com/" + strconv.Itoa(i)
	}
	deliveries := &fakeWebhookDeliveries{}
	var held atomic.Int32
	d := NewWebhookDispatcher(endpointsFor(accountID, urls...), deliveries, nil, nil).
		// Workers are started but never run, so every accepted delivery
		// stays pending and the account's queue fills.
		WithSpawn(func(func()) { held.Add(1) })

	events := webhookMaxPendingPerAccount / models.WebhookMaxEndpoints
	for range events + 1 {
		d.Handle(t.Context(), Event{Type: EventCronJobCreated, AccountID: accountID})
	}

	rows := deliveries.snapshot()
	require.Len(t, rows, models.WebhookMaxEndpoints, "only the event past the cap is written; the rest are still queued")
	for _, row := range rows {
		require.Equal(t, "failed", row.Status)
		require.Zero(t, row.Attempts)
		require.Nil(t, row.HTTPStatus)
		require.Equal(t, "delivery queue full", row.Error)
		require.Equal(t, string(EventCronJobCreated), row.EventType)
		require.NotNil(t, row.ScopeAccountID)
		require.Equal(t, accountID, *row.ScopeAccountID)
	}
	require.LessOrEqual(t, int(held.Load()), webhookMaxRunning)
}

// A resync re-sends current state; no change happened, so customers are not
// notified again.
func TestWebhookDispatcherIgnoresReplays(t *testing.T) {
	accountID := uuid.New()
	deliveries := &fakeWebhookDeliveries{}
	var spawned atomic.Int32
	d := NewWebhookDispatcher(endpointsFor(accountID, "https://hooks.example.com/a"), deliveries, nil, nil).
		WithSpawn(func(func()) { spawned.Add(1) })
	d.Handle(t.Context(), Event{Type: EventAccountCreated, AccountID: accountID, Replay: true})
	require.Zero(t, spawned.Load())
	require.Empty(t, deliveries.snapshot())
	d.Handle(t.Context(), Event{Type: EventAccountCreated, AccountID: accountID})
	require.Equal(t, int32(1), spawned.Load(), "a live change is still delivered")
}
