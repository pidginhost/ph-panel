package push

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
)

type stubStore struct {
	subs   []pushsub.Record
	err    error
	onList func(uuid.UUID)
}

func (s *stubStore) ListLive(_ context.Context, accountID uuid.UUID) ([]pushsub.Record, error) {
	if s.onList != nil {
		s.onList(accountID)
	}
	return s.subs, s.err
}

type stubRecorder struct {
	mu     sync.Mutex
	seen   []pushsub.Record
	failed []pushsub.Record
}

func (r *stubRecorder) TouchSeen(_ context.Context, sub pushsub.Record, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, sub)
	return nil
}

func (r *stubRecorder) MarkFailed(_ context.Context, sub pushsub.Record, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failed = append(r.failed, sub)
	return nil
}

type stubSender struct {
	mu       sync.Mutex
	calls    []pushsub.Record
	payloads [][]byte
	plan     func(sub pushsub.Record) (SendResult, error)
}

func (s *stubSender) Send(_ context.Context, sub pushsub.Record, payload []byte) (SendResult, error) {
	s.mu.Lock()
	s.calls = append(s.calls, sub)
	s.payloads = append(s.payloads, append([]byte(nil), payload...))
	s.mu.Unlock()
	if s.plan != nil {
		return s.plan(sub)
	}
	return SendResult{Outcome: OutcomeDelivered, StatusCode: 201}, nil
}

type stubActiveTracker struct {
	active map[string]bool
}

func (t *stubActiveTracker) IsActive(accountID uuid.UUID, mailboxID string) bool {
	if t == nil {
		return false
	}
	return t.active[accountID.String()+":"+mailboxID]
}

func makeSubs(n int) []pushsub.Record {
	out := make([]pushsub.Record, n)
	for i := range out {
		out[i] = pushsub.Record{
			ID:             uuid.New(),
			EmailAccountID: uuid.New(),
			Endpoint:       "https://push.example/" + uuid.NewString(),
			P256DH:         make([]byte, 65),
			Auth:           make([]byte, 16),
			KeyID:          "key-1",
		}
		out[i].P256DH[0] = 0x04
	}
	return out
}

func newHub(t *testing.T, store *stubStore, rec *stubRecorder, sender *stubSender, active ActiveTracker) *DeliveryHub {
	t.Helper()
	h, err := NewDeliveryHub(DeliveryHubConfig{
		Store:    store,
		Recorder: rec,
		Sender:   sender,
		Active:   active,
		Logger:   slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("new hub: %v", err)
	}
	return h
}

func TestDeliveryHub_HappyPath(t *testing.T) {
	subs := makeSubs(2)
	store := &stubStore{subs: subs}
	rec := &stubRecorder{}
	sender := &stubSender{}
	hub := newHub(t, store, rec, sender, nil)

	hub.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")

	sender.mu.Lock()
	defer sender.mu.Unlock()
	if len(sender.calls) != 2 {
		t.Fatalf("send calls: %d", len(sender.calls))
	}
	for _, p := range sender.payloads {
		if string(p) == "" {
			t.Fatal("empty payload")
		}
	}
	if len(rec.seen) != 2 {
		t.Fatalf("touch seen calls: %d", len(rec.seen))
	}
	if len(rec.failed) != 0 {
		t.Fatalf("mark failed calls: %d", len(rec.failed))
	}
}

func TestDeliveryHub_SuppressesWhenSSEActive(t *testing.T) {
	accountID := uuid.New()
	mailboxID := "mbox-inbox"
	store := &stubStore{subs: makeSubs(3)}
	sender := &stubSender{}
	hub := newHub(t, store, &stubRecorder{}, sender, &stubActiveTracker{
		active: map[string]bool{accountID.String() + ":" + mailboxID: true},
	})
	hub.DeliverMailboxChanged(context.Background(), accountID, mailboxID)
	if len(sender.calls) != 0 {
		t.Fatalf("expected no sends when SSE active, got %d", len(sender.calls))
	}
}

func TestDeliveryHub_MarksFailedOnExpired(t *testing.T) {
	subs := makeSubs(1)
	store := &stubStore{subs: subs}
	rec := &stubRecorder{}
	sender := &stubSender{
		plan: func(_ pushsub.Record) (SendResult, error) {
			return SendResult{Outcome: OutcomeExpired, StatusCode: 410}, nil
		},
	}
	hub := newHub(t, store, rec, sender, nil)
	hub.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
	if len(rec.failed) != 1 {
		t.Fatalf("expected MarkFailed call, got %d", len(rec.failed))
	}
	if len(rec.seen) != 0 {
		t.Fatalf("TouchSeen should not fire on expired: %d", len(rec.seen))
	}
}

func TestDeliveryHub_TransientDoesNothingPersistent(t *testing.T) {
	subs := makeSubs(1)
	store := &stubStore{subs: subs}
	rec := &stubRecorder{}
	sender := &stubSender{
		plan: func(_ pushsub.Record) (SendResult, error) {
			return SendResult{Outcome: OutcomeTransient, StatusCode: 503, RetryAfter: 30 * time.Second}, nil
		},
	}
	hub := newHub(t, store, rec, sender, nil)
	hub.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
	if len(rec.failed) != 0 {
		t.Fatalf("transient should not mark failed: %d", len(rec.failed))
	}
	if len(rec.seen) != 0 {
		t.Fatalf("transient should not touch seen: %d", len(rec.seen))
	}
}

func TestDeliveryHub_SendTransportErrorIsLoggedNotFlagged(t *testing.T) {
	subs := makeSubs(1)
	store := &stubStore{subs: subs}
	rec := &stubRecorder{}
	sender := &stubSender{
		plan: func(_ pushsub.Record) (SendResult, error) {
			return SendResult{}, errors.New("dial timeout")
		},
	}
	hub := newHub(t, store, rec, sender, nil)
	hub.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
	if len(rec.failed) != 0 {
		t.Fatalf("transport error should not mark failed: %d", len(rec.failed))
	}
	if len(rec.seen) != 0 {
		t.Fatalf("transport error should not touch seen: %d", len(rec.seen))
	}
}

func TestDeliveryHub_NoSubscribersDoesNothing(t *testing.T) {
	store := &stubStore{subs: nil}
	sender := &stubSender{}
	hub := newHub(t, store, &stubRecorder{}, sender, nil)
	hub.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
	if len(sender.calls) != 0 {
		t.Fatalf("expected zero sends, got %d", len(sender.calls))
	}
}

func TestDeliveryHub_StoreErrorAborts(t *testing.T) {
	store := &stubStore{err: errors.New("db down")}
	sender := &stubSender{}
	hub := newHub(t, store, &stubRecorder{}, sender, nil)
	hub.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
	if len(sender.calls) != 0 {
		t.Fatalf("expected zero sends on store error, got %d", len(sender.calls))
	}
}

func TestDeliveryHub_RespectsConcurrencyCap(t *testing.T) {
	const subsN = 50
	const capN = 4
	subs := makeSubs(subsN)
	store := &stubStore{subs: subs}
	rec := &stubRecorder{}
	var inflight, peak int32
	sender := &stubSender{
		plan: func(_ pushsub.Record) (SendResult, error) {
			cur := atomic.AddInt32(&inflight, 1)
			for {
				p := atomic.LoadInt32(&peak)
				if cur <= p || atomic.CompareAndSwapInt32(&peak, p, cur) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			atomic.AddInt32(&inflight, -1)
			return SendResult{Outcome: OutcomeDelivered, StatusCode: 201}, nil
		},
	}
	h, err := NewDeliveryHub(DeliveryHubConfig{
		Store:       store,
		Recorder:    rec,
		Sender:      sender,
		Concurrency: capN,
		Logger:      slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
	if got := atomic.LoadInt32(&peak); got > int32(capN) {
		t.Fatalf("peak concurrency %d exceeded cap %d", got, capN)
	}
	if len(sender.calls) != subsN {
		t.Fatalf("expected %d sends, got %d", subsN, len(sender.calls))
	}
}

func TestDeliveryHub_ConcurrencyCapIsSharedAcrossDeliveries(t *testing.T) {
	storeListed := make(chan struct{}, 2)
	store := &stubStore{
		subs: makeSubs(1),
		onList: func(uuid.UUID) {
			storeListed <- struct{}{}
		},
	}
	rec := &stubRecorder{}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var inflight, peak int32
	sender := &stubSender{
		plan: func(_ pushsub.Record) (SendResult, error) {
			cur := atomic.AddInt32(&inflight, 1)
			for {
				p := atomic.LoadInt32(&peak)
				if cur <= p || atomic.CompareAndSwapInt32(&peak, p, cur) {
					break
				}
			}
			entered <- struct{}{}
			<-release
			atomic.AddInt32(&inflight, -1)
			return SendResult{Outcome: OutcomeDelivered, StatusCode: 201}, nil
		},
	}
	h, err := NewDeliveryHub(DeliveryHubConfig{
		Store:       store,
		Recorder:    rec,
		Sender:      sender,
		Concurrency: 1,
		Timeout:     time.Second,
		Logger:      slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		h.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
	}()
	go func() {
		defer wg.Done()
		h.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-storeListed:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("timed out waiting for delivery to list subscriptions")
		}
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("first send did not start")
	}
	select {
	case <-entered:
		close(release)
		t.Fatal("second delivery started a send while the shared slot was occupied")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("deliveries did not finish")
	}
	if got := atomic.LoadInt32(&peak); got > 1 {
		t.Fatalf("peak concurrency %d exceeded shared cap 1", got)
	}
	if len(sender.calls) != 2 {
		t.Fatalf("expected 2 sends, got %d", len(sender.calls))
	}
}

type accountStore map[uuid.UUID][]pushsub.Record

func (s accountStore) ListLive(_ context.Context, accountID uuid.UUID) ([]pushsub.Record, error) {
	return s[accountID], nil
}

func subsFor(accountID uuid.UUID, n int) []pushsub.Record {
	subs := makeSubs(n)
	for i := range subs {
		subs[i].EmailAccountID = accountID
	}
	return subs
}

// TestDeliveryHub_OneAccountCannotHoldEverySlot is the noisy-tenant
// case: an account whose endpoints all hang must leave hub slots for
// other accounts instead of stalling every push until its deadline.
func TestDeliveryHub_OneAccountCannotHoldEverySlot(t *testing.T) {
	slow, fast := uuid.New(), uuid.New()
	store := accountStore{slow: subsFor(slow, 5), fast: subsFor(fast, 1)}
	slowEntered := make(chan struct{}, 5)
	fastEntered := make(chan struct{}, 1)
	release := make(chan struct{})
	var slowInflight, slowPeak int32
	sender := &stubSender{
		plan: func(sub pushsub.Record) (SendResult, error) {
			if sub.EmailAccountID == fast {
				fastEntered <- struct{}{}
				return SendResult{Outcome: OutcomeDelivered, StatusCode: 201}, nil
			}
			cur := atomic.AddInt32(&slowInflight, 1)
			for {
				p := atomic.LoadInt32(&slowPeak)
				if cur <= p || atomic.CompareAndSwapInt32(&slowPeak, p, cur) {
					break
				}
			}
			slowEntered <- struct{}{}
			<-release
			atomic.AddInt32(&slowInflight, -1)
			return SendResult{Outcome: OutcomeDelivered, StatusCode: 201}, nil
		},
	}
	h, err := NewDeliveryHub(DeliveryHubConfig{
		Store:              store,
		Recorder:           &stubRecorder{},
		Sender:             sender,
		Concurrency:        2,
		AccountConcurrency: 1,
		Timeout:            30 * time.Second,
		Logger:             slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		h.DeliverMailboxChanged(context.Background(), slow, "mbox-inbox")
	}()
	select {
	case <-slowEntered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("slow account send did not start")
	}
	go func() {
		defer wg.Done()
		h.DeliverMailboxChanged(context.Background(), fast, "mbox-inbox")
	}()
	select {
	case <-fastEntered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("a second account got no slot while one account's sends hang")
	}
	if got := atomic.LoadInt32(&slowPeak); got > 1 {
		close(release)
		t.Fatalf("slow account held %d slots, per-account cap 1", got)
	}
	close(release)
	wg.Wait()
	sender.mu.Lock()
	calls := len(sender.calls)
	sender.mu.Unlock()
	if calls != 6 {
		t.Fatalf("expected every subscription to be sent, got %d", calls)
	}
	h.accountsMu.Lock()
	defer h.accountsMu.Unlock()
	if len(h.accounts) != 0 {
		t.Fatalf("idle accounts kept slot state: %d", len(h.accounts))
	}
}

func TestDeliveryHub_ReturnsWhenDeadlineFiresEvenIfSenderIsStillBlocked(t *testing.T) {
	store := &stubStore{subs: makeSubs(1)}
	rec := &stubRecorder{}
	entered := make(chan struct{})
	release := make(chan struct{})
	exited := make(chan struct{})
	sender := &stubSender{
		plan: func(_ pushsub.Record) (SendResult, error) {
			close(entered)
			<-release
			close(exited)
			return SendResult{Outcome: OutcomeDelivered, StatusCode: 201}, nil
		},
	}
	h, err := NewDeliveryHub(DeliveryHubConfig{
		Store:       store,
		Recorder:    rec,
		Sender:      sender,
		Concurrency: 1,
		Timeout:     20 * time.Millisecond,
		Logger:      slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		h.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("send did not start")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("delivery did not return when deadline fired")
	}
	close(release)
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("sender did not exit after release")
	}
}

func TestEventStreamServer_ActiveCounterTracksSubscribers(t *testing.T) {
	server := NewEventStreamServer(stubVerifier{claims: validClaims()}, nil)
	acc := uuid.New()
	mailbox := "mbox-inbox"

	if server.IsActive(acc, mailbox) {
		t.Fatal("active counter should start at zero")
	}
	server.addActive(acc, mailbox)
	if !server.IsActive(acc, mailbox) {
		t.Fatal("active counter not incremented")
	}
	server.addActive(acc, mailbox)
	server.removeActive(acc, mailbox)
	if !server.IsActive(acc, mailbox) {
		t.Fatal("active counter dropped to false after one decrement of two-count entry")
	}
	server.removeActive(acc, mailbox)
	if server.IsActive(acc, mailbox) {
		t.Fatal("active counter should be zero after balanced add/remove")
	}
}

func TestDeliveryHub_NilHubIsNoOp(t *testing.T) {
	var hub *DeliveryHub
	hub.DeliverMailboxChanged(context.Background(), uuid.New(), "mbox-inbox")
}

func TestDeliveryHub_RequiresCollaborators(t *testing.T) {
	cases := map[string]DeliveryHubConfig{
		"no store":    {Recorder: &stubRecorder{}, Sender: &stubSender{}},
		"no recorder": {Store: &stubStore{}, Sender: &stubSender{}},
		"no sender":   {Store: &stubStore{}, Recorder: &stubRecorder{}},
	}
	for name, cfg := range cases {
		if _, err := NewDeliveryHub(cfg); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
}
