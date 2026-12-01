// IMAP IDLE pub-sub seam.
//
// Phase 3 wires live mailbox state into the webmail SPA via SSE.
// The SSE writer needs to learn about EXISTS / EXPUNGE deltas
// without polling; IMAP IDLE (RFC 2177) is the standard channel.
//
// The broker is a tiny goroutine-safe pub-sub between the dedicated
// per-mailbox watcher, SSE handlers, and the WebPush bridge.
//
// Subscriber semantics:
//   - one fixed-size buffered channel per subscriber, default 8.
//   - publishers do NOT block on slow consumers: a full buffer
//     drops the event and increments a metric. We pick liveness
//     over completeness; the SPA's existing polling refetch on
//     mailbox switch covers missed deltas.

package mailclient

import (
	"sync"
	"sync/atomic"
)

// IdleEvent is one structured IDLE delta. Counts is the mailbox's
// freshly-reported message counts when the IMAP server included
// them; zeros mean the protocol delta did not carry that figure
// (e.g. an EXPUNGE without a follow-up STATUS).
type IdleEvent struct {
	Folder string
	Counts IdleCounts
}

// IdleCounts mirrors the EXISTS / UIDNEXT / UNSEEN figures the
// IMAP server reports in unilateral data. Fields are non-pointer
// uint32 so the zero value means "unset"; an EXISTS=0 server
// response is legitimate but rare and uses the same encoding.
type IdleCounts struct {
	Exists  uint32
	Unseen  uint32
	UIDNext uint32
}

// IdleBroker fans IDLE events from one publisher to many
// subscribers. The zero value is not safe; construct via
// NewIdleBroker.
type IdleBroker struct {
	mu          sync.RWMutex
	subscribers map[uint64]chan IdleEvent
	next        uint64
	closed      bool
	dropped     atomic.Uint64
}

// NewIdleBroker builds a ready-to-use broker.
func NewIdleBroker() *IdleBroker {
	return &IdleBroker{subscribers: map[uint64]chan IdleEvent{}}
}

// Subscribe returns a buffered channel that receives every event
// published after this call and an Unsubscribe func that closes the
// channel and removes it from the broker. bufferSize must be > 0.
//
// Callers MUST drain the channel; a stalled consumer drops events
// (see DroppedEvents) but does not block other subscribers or the
// publisher.
func (b *IdleBroker) Subscribe(bufferSize int) (<-chan IdleEvent, func()) {
	if bufferSize <= 0 {
		bufferSize = 8
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		// Hand back an already-closed channel so the caller's
		// range loop exits immediately.
		closed := make(chan IdleEvent)
		close(closed)
		return closed, func() {}
	}
	b.next++
	id := b.next
	ch := make(chan IdleEvent, bufferSize)
	b.subscribers[id] = ch
	return ch, func() { b.unsubscribe(id) }
}

func (b *IdleBroker) unsubscribe(id uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ch, ok := b.subscribers[id]; ok {
		delete(b.subscribers, id)
		close(ch)
	}
}

// Publish fans an event to every active subscriber. Non-blocking on
// full buffers — the dropped counter increments and the event is
// discarded for that subscriber.
func (b *IdleBroker) Publish(ev IdleEvent) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.closed {
		return
	}
	for _, ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
			b.dropped.Add(1)
		}
	}
}

// Close marks the broker shut and closes every active subscriber
// channel. After Close, Subscribe returns an already-closed channel
// and Publish is a no-op. Idempotent.
func (b *IdleBroker) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	b.closed = true
	for id, ch := range b.subscribers {
		close(ch)
		delete(b.subscribers, id)
	}
}

// DroppedEvents reports the total number of events that could not be
// delivered to at least one subscriber because the buffer was full.
// Tests + future metrics scrape this for backpressure visibility.
func (b *IdleBroker) DroppedEvents() uint64 {
	return b.dropped.Load()
}

// Idle returns the broker associated with this MailClient, lazily
// allocated on first call. Callers still need to run a watcher that
// publishes mailclient.IdleEvent values into the broker.
func (m *MailClient) Idle() *IdleBroker {
	m.idleMu.Lock()
	defer m.idleMu.Unlock()
	if m.idleBroker == nil {
		m.idleBroker = NewIdleBroker()
		if m.idleClosed {
			m.idleBroker.Close()
		}
	}
	return m.idleBroker
}

func (m *MailClient) closeIdleBroker() {
	m.idleMu.Lock()
	defer m.idleMu.Unlock()
	m.idleClosed = true
	if m.idleBroker != nil {
		m.idleBroker.Close()
	}
}
