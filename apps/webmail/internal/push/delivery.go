// DeliveryHub is the fan-out coordinator that converts a single IDLE
// event (mailbox grew, message landed) into one WebPush POST per live
// subscription registered for the account, with foreground-SSE
// dedup.
//
// Flow per Deliver call:
//   1. Skip if the SSE server reports an active stream for (account,
//      mailbox) -- the foreground UI is already getting the update.
//   2. ListLive subscriptions for the account.
//   3. For each subscription, run Sender.Send in a worker goroutine
//      bounded by a per-account and a per-hub semaphore, so an account
//      whose push services hang cannot hold every hub slot.
//   4. Apply outcome: Delivered -> TouchSeen, Expired -> MarkFailed,
//      Transient / Rejected / PayloadTooLarge -> log + drop. v1 has
//      no retry queue; the next IDLE event from the same mailbox
//      gives the user another shot.

package push

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
)

// DefaultDeliveryConcurrency is the per-hub cap on parallel Send
// goroutines. 8 keeps a single account's fan-out from monopolising
// outbound HTTPS sockets while still riding the wire-level parallelism
// the underlying *http.Transport offers.
const DefaultDeliveryConcurrency = 8

// DefaultAccountDeliveryConcurrency is the share of the hub's slots one
// account's sends may hold at once, across all of its concurrent
// deliveries, so slow endpoints of one tenant leave slots for the rest.
const DefaultAccountDeliveryConcurrency = 2

// DefaultDeliveryTimeout caps the whole fan-out for a single event so
// a slow push service cannot pin a delivery goroutine forever. Each
// individual Send carries the same deadline; the worker stops handing
// out new sends once the deadline fires.
const DefaultDeliveryTimeout = 15 * time.Second

// LiveSubscriber lists the live subscriptions for an account. Production
// wires *pushsub.Repo.
type LiveSubscriber interface {
	ListLive(ctx context.Context, accountID uuid.UUID) ([]pushsub.Record, error)
}

// FailureRecorder is the narrow seam the hub needs to mutate a
// subscription row after a Send. TouchSeen bumps last_seen on
// success; MarkFailed stamps failed_at when the push service reports
// the subscription is gone.
type FailureRecorder interface {
	TouchSeen(ctx context.Context, rec pushsub.Record, at time.Time) error
	MarkFailed(ctx context.Context, rec pushsub.Record, at time.Time) error
}

// PushSender is the narrow seam the hub consumes; production wires
// *push.Sender. Implementations must treat payload as read-only.
type PushSender interface {
	Send(ctx context.Context, sub pushsub.Record, payload []byte) (SendResult, error)
}

// ActiveTracker is the SSE-server slice the hub needs to dedupe. The
// production wiring passes *EventStreamServer.
type ActiveTracker interface {
	IsActive(accountID uuid.UUID, mailboxID string) bool
}

// DeliveryHub coordinates per-event fan-out. Construct one per
// webmail process and share it across the per-session IDLE
// subscribers.
type DeliveryHub struct {
	store       LiveSubscriber
	recorder    FailureRecorder
	sender      PushSender
	active      ActiveTracker
	sem         chan struct{}
	accountConc int
	accountsMu  sync.Mutex
	accounts    map[uuid.UUID]*accountSlots
	timeout     time.Duration
	logger      *slog.Logger
	bufPool     sync.Pool
}

// accountSlots is one account's share of the hub slots. refs counts the
// sends holding or waiting for a slot, so the entry goes away once the
// account is idle.
type accountSlots struct {
	sem  chan struct{}
	refs int
}

// DeliveryHubConfig collects the knobs NewDeliveryHub needs. Active
// and Logger may be nil -- the hub will treat that as "never suppress"
// and "discard slog records" respectively.
type DeliveryHubConfig struct {
	Store       LiveSubscriber
	Recorder    FailureRecorder
	Sender      PushSender
	Active      ActiveTracker
	Concurrency int
	// AccountConcurrency caps one account's share of Concurrency.
	AccountConcurrency int
	Timeout            time.Duration
	Logger             *slog.Logger
}

// NewDeliveryHub builds the hub. Returns an error if any required
// collaborator is missing.
func NewDeliveryHub(cfg DeliveryHubConfig) (*DeliveryHub, error) {
	if cfg.Store == nil {
		return nil, errors.New("push: delivery hub requires a Store")
	}
	if cfg.Recorder == nil {
		return nil, errors.New("push: delivery hub requires a Recorder")
	}
	if cfg.Sender == nil {
		return nil, errors.New("push: delivery hub requires a Sender")
	}
	conc := cfg.Concurrency
	if conc <= 0 {
		conc = DefaultDeliveryConcurrency
	}
	accountConc := cfg.AccountConcurrency
	if accountConc <= 0 {
		accountConc = DefaultAccountDeliveryConcurrency
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultDeliveryTimeout
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &DeliveryHub{
		store:       cfg.Store,
		recorder:    cfg.Recorder,
		sender:      cfg.Sender,
		active:      cfg.Active,
		sem:         make(chan struct{}, conc),
		accountConc: accountConc,
		accounts:    make(map[uuid.UUID]*accountSlots),
		timeout:     timeout,
		logger:      logger,
		bufPool: sync.Pool{
			New: func() any { return new(bytes.Buffer) },
		},
	}, nil
}

// DeliverMailboxChanged is the entry point per IDLE event. accountID
// is the email_accounts.id the mailclient belongs to; mailboxID is
// the canonical id the SPA uses (already mapped from the IMAP folder
// name by the caller).
//
// Deliver schedules sends concurrently and waits until every send
// returns or the per-event deadline fires. Callers that must not
// block their event source should call from a goroutine.
func (h *DeliveryHub) DeliverMailboxChanged(parent context.Context, accountID uuid.UUID, mailboxID string) {
	if h == nil {
		return
	}
	if accountID == uuid.Nil || mailboxID == "" {
		return
	}
	if h.active != nil && h.active.IsActive(accountID, mailboxID) {
		// Foreground SSE already covers this user; the desktop OS
		// notification banner from a duplicate WebPush would race
		// with the in-app banner and double-buzz the user.
		return
	}

	ctx, cancel := context.WithTimeout(parent, h.timeout)
	defer cancel()

	subs, err := h.store.ListLive(ctx, accountID)
	if err != nil {
		h.logger.Warn("push: list live subscriptions",
			"account_id", accountID,
			"mailbox_id", mailboxID,
			"error", err,
		)
		return
	}
	if len(subs) == 0 {
		return
	}

	buf := h.bufPool.Get().(*bytes.Buffer)
	defer h.bufPool.Put(buf)
	EncodePayload(buf, mailboxID, accountID.String(), "mailbox_changed")
	payload := append([]byte(nil), buf.Bytes()...)

	var wg sync.WaitGroup
	for _, sub := range subs {
		slots, ok := h.acquireSlot(ctx, accountID)
		if !ok {
			break
		}
		wg.Add(1)
		go func(sub pushsub.Record) {
			defer wg.Done()
			defer h.releaseSlot(accountID, slots)
			h.sendOne(ctx, sub, payload)
		}(sub)
	}
	if waitForSenders(ctx, &wg) {
		return
	}
	h.logger.Warn("push: delivery deadline exceeded",
		"account_id", accountID,
		"mailbox_id", mailboxID,
		"error", ctx.Err(),
	)
}

// acquireSlot takes one of accountID's slots and then one hub slot.
func (h *DeliveryHub) acquireSlot(ctx context.Context, accountID uuid.UUID) (*accountSlots, bool) {
	h.accountsMu.Lock()
	slots := h.accounts[accountID]
	if slots == nil {
		slots = &accountSlots{sem: make(chan struct{}, h.accountConc)}
		h.accounts[accountID] = slots
	}
	slots.refs++
	h.accountsMu.Unlock()
	select {
	case <-ctx.Done():
		h.dropAccountRef(accountID, slots)
		return nil, false
	case slots.sem <- struct{}{}:
	}
	select {
	case <-ctx.Done():
		<-slots.sem
		h.dropAccountRef(accountID, slots)
		return nil, false
	case h.sem <- struct{}{}:
		return slots, true
	}
}

func (h *DeliveryHub) releaseSlot(accountID uuid.UUID, slots *accountSlots) {
	<-h.sem
	<-slots.sem
	h.dropAccountRef(accountID, slots)
}

func (h *DeliveryHub) dropAccountRef(accountID uuid.UUID, slots *accountSlots) {
	h.accountsMu.Lock()
	defer h.accountsMu.Unlock()
	slots.refs--
	if slots.refs == 0 {
		delete(h.accounts, accountID)
	}
}

func waitForSenders(ctx context.Context, wg *sync.WaitGroup) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

func (h *DeliveryHub) sendOne(ctx context.Context, sub pushsub.Record, payload []byte) {
	res, err := h.sender.Send(ctx, sub, payload)
	now := time.Now().UTC()
	if err != nil {
		// Transport-level failure (timeout, DNS, TLS). The
		// subscription is still potentially live; do not flag it as
		// expired, just log and move on.
		h.logger.Warn("push: send failed",
			"account_id", sub.EmailAccountID,
			"endpoint", sub.Endpoint,
			"error", err,
		)
		return
	}
	switch res.Outcome {
	case OutcomeDelivered:
		if err := h.recorder.TouchSeen(ctx, sub, now); err != nil {
			h.logger.Warn("push: touch seen failed",
				"account_id", sub.EmailAccountID,
				"endpoint", sub.Endpoint,
				"error", err,
			)
		}
	case OutcomeExpired:
		if err := h.recorder.MarkFailed(ctx, sub, now); err != nil {
			h.logger.Warn("push: mark failed failed",
				"account_id", sub.EmailAccountID,
				"endpoint", sub.Endpoint,
				"error", err,
			)
		}
	default:
		h.logger.Info("push: non-terminal outcome",
			"account_id", sub.EmailAccountID,
			"endpoint", sub.Endpoint,
			"outcome", res.Outcome,
			"status", res.StatusCode,
			"retry_after", res.RetryAfter,
		)
	}
}
