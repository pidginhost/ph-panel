package main

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

type captureStore struct {
	mu   sync.Mutex
	subs []pushsub.Record
}

func (c *captureStore) ListLive(_ context.Context, _ uuid.UUID) ([]pushsub.Record, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subs, nil
}

type captureSender struct {
	hits     atomic.Int32
	signal   chan struct{}
	subjects sync.Map
}

func (c *captureSender) Send(_ context.Context, sub pushsub.Record, _ []byte) (push.SendResult, error) {
	c.hits.Add(1)
	c.subjects.Store(sub.Endpoint, true)
	if c.signal != nil {
		select {
		case c.signal <- struct{}{}:
		default:
		}
	}
	return push.SendResult{Outcome: push.OutcomeDelivered, StatusCode: 201}, nil
}

type captureRecorder struct{}

func (captureRecorder) TouchSeen(context.Context, pushsub.Record, time.Time) error  { return nil }
func (captureRecorder) MarkFailed(context.Context, pushsub.Record, time.Time) error { return nil }

func TestPushBridge_ForwardsIdleEventsToHub(t *testing.T) {
	sub := pushsub.Record{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		Endpoint:       "https://push.example/bridge/x",
		P256DH:         make([]byte, 65),
		Auth:           make([]byte, 16),
		KeyID:          "k",
	}
	sub.P256DH[0] = 0x04
	store := &captureStore{subs: []pushsub.Record{sub}}
	signal := make(chan struct{}, 8)
	sender := &captureSender{signal: signal}
	hub, err := push.NewDeliveryHub(push.DeliveryHubConfig{
		Store:    store,
		Recorder: captureRecorder{},
		Sender:   sender,
		Logger:   slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	bridge := newPushBridge(hub)

	mc := &mailclient.MailClient{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bridge.Watch(ctx, mc, sub.EmailAccountID)

	mc.Idle().Publish(mailclient.IdleEvent{Folder: "INBOX", Counts: mailclient.IdleCounts{Exists: 7}})
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal("bridge did not forward IDLE event to hub")
	}
	if got := sender.hits.Load(); got != 1 {
		t.Fatalf("expected 1 sender hit, got %d", got)
	}
}

func TestPushBridge_WatchIsIdempotentPerMailclient(t *testing.T) {
	accountID := uuid.New()
	deliveries := make(chan struct{}, 2)
	bridge := &pushBridge{
		deliverMailboxChanged: func(context.Context, uuid.UUID, string) {
			deliveries <- struct{}{}
		},
	}
	mc := &mailclient.MailClient{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bridge.Watch(ctx, mc, accountID)
		}()
	}
	wg.Wait()

	mc.Idle().Publish(mailclient.IdleEvent{Folder: "INBOX"})
	select {
	case <-deliveries:
	case <-time.After(2 * time.Second):
		t.Fatal("bridge did not forward IDLE event")
	}
	select {
	case <-deliveries:
		t.Fatal("duplicate Watch calls delivered the same IDLE event more than once")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestPushBridge_NoHubIsNoOp(t *testing.T) {
	bridge := newPushBridge(nil)
	mc := &mailclient.MailClient{}
	bridge.Watch(context.Background(), mc, uuid.New())
	// No panic, no goroutine leak (broker subscriber never created).
	// MailClient.Close exits cleanly.
	if err := mc.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestPushBridge_ExitsOnMailclientClose(t *testing.T) {
	store := &captureStore{}
	sender := &captureSender{}
	hub, err := push.NewDeliveryHub(push.DeliveryHubConfig{
		Store:    store,
		Recorder: captureRecorder{},
		Sender:   sender,
		Logger:   slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	bridge := newPushBridge(hub)
	mc := &mailclient.MailClient{}
	bridge.Watch(context.Background(), mc, uuid.New())
	// Close the mailclient — the broker closes, the bridge goroutine
	// must exit cleanly. We cannot observe goroutine exit directly, but
	// the test exits without leaking iff -race -count=1 is happy.
	if err := mc.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
}

func TestPushBridge_RunDoesNotDeliverAfterParentCancel(t *testing.T) {
	var deliveries atomic.Int32
	bridge := &pushBridge{
		deliverMailboxChanged: func(context.Context, uuid.UUID, string) {
			deliveries.Add(1)
		},
	}
	events := make(chan mailclient.IdleEvent, 1)
	events <- mailclient.IdleEvent{Folder: "INBOX"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	unsubscribed := false
	bridge.run(ctx, events, func() { unsubscribed = true }, uuid.New())

	if !unsubscribed {
		t.Fatal("unsubscribe was not called")
	}
	if got := deliveries.Load(); got != 0 {
		t.Fatalf("expected no delivery after parent cancel, got %d", got)
	}
}
