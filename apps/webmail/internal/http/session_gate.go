package http

import (
	"context"
	"sync"

	"github.com/google/uuid"
)

// sessionGate serialises RPC batches per session.
//
// A webmail session owns exactly one IMAP connection, and IMAP is a
// stateful protocol: the connection remembers which folder is SELECTed.
// The mail adapters read that connection-global state back after an
// operation (mc.CurrentFolder()) to learn the UIDVALIDITY they just
// worked against. MailClient locks each individual call, but not the
// select-then-read-back pair, so two RPC batches running at once
// interleave their SELECTs and every batch but the last one reads back
// a folder it did not ask for. That surfaced as
// "could not read mailbox state" on most calls of a cold page load.
//
// Rather than making all eleven read-back sites individually atomic,
// the gate gives each session a turnstile: batches for one session run
// one at a time, batches for different sessions run in parallel. The
// throughput cost is close to zero because every MailClient method
// already takes the same per-connection mutex -- a session's calls were
// serialised anyway. The gate only stops them from interleaving
// mid-sequence.
//
// Long-lived streams (SSE /api/events, IMAP IDLE) are mounted on their
// own routes and never pass through here, so they cannot hold a
// session's turnstile open.
type sessionGate struct {
	mu      sync.Mutex
	entries map[uuid.UUID]*gateEntry
}

// gateEntry is one session's turnstile plus the number of goroutines
// currently holding or waiting for it. The reference count is what lets
// the gate drop the entry once the last waiter leaves, so the map
// tracks in-flight batches instead of growing by one per login and
// never shrinking.
type gateEntry struct {
	turn chan struct{}
	refs int
}

// acquire waits until the caller owns sessionID's turnstile and returns
// the matching release. A canceled request stops waiting and reports false.
// The nil id (no authenticated session -- Session/login, for one) is
// ungated: there is no IMAP connection to protect yet. The returned release
// is idempotent so a caller that defers it and also calls it explicitly
// cannot release twice.
func (g *sessionGate) acquire(ctx context.Context, sessionID uuid.UUID) (func(), bool) {
	if sessionID == uuid.Nil {
		return func() {}, true
	}

	g.mu.Lock()
	if g.entries == nil {
		g.entries = make(map[uuid.UUID]*gateEntry)
	}
	entry := g.entries[sessionID]
	if entry == nil {
		entry = &gateEntry{turn: make(chan struct{}, 1)}
		entry.turn <- struct{}{}
		g.entries[sessionID] = entry
	}
	// Count the waiter before releasing the map lock. A waiter that is
	// blocked on entry.turn is already accounted for, so the holder's
	// release can never delete an entry someone is queued behind.
	entry.refs++
	g.mu.Unlock()

	select {
	case <-ctx.Done():
		g.dropRef(sessionID, entry)
		return nil, false
	case <-entry.turn:
		// When cancellation and the turn become ready together, prefer
		// cancellation so work abandoned while queued is not dispatched.
		if ctx.Err() != nil {
			entry.turn <- struct{}{}
			g.dropRef(sessionID, entry)
			return nil, false
		}
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			entry.turn <- struct{}{}
			g.dropRef(sessionID, entry)
		})
	}, true
}

func (g *sessionGate) dropRef(sessionID uuid.UUID, entry *gateEntry) {
	g.mu.Lock()
	entry.refs--
	if entry.refs == 0 {
		delete(g.entries, sessionID)
	}
	g.mu.Unlock()
}

// size reports how many sessions currently hold a turnstile. Used by
// the leak regression test; the map is empty whenever the server is
// idle.
func (g *sessionGate) size() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.entries)
}
