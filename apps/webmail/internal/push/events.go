// Server-Sent Events transport for Phase 3 live state.
//
// `GET /api/events?stream_token=...` validates the AEAD-sealed token,
// opens a text/event-stream response, and writes per-session events to
// the SPA. WithIdleSource wires the writer to a per-session mailbox
// event source; without a source or without a publisher behind that
// source, the route stays in keepalive-only mode.
//
// Wire shape (RFC 6202 / WHATWG SSE):
//
//   id: 1
//   event: hello
//   data: {"stream_id":"...","mailbox_id":"mbox-inbox","replay_window_seconds":60}
//
//   id: 2
//   event: mailbox_changed
//   data: {"mailbox_id":"mbox-inbox","exists":5}
//
//   : keepalive
//
// Resync semantics: when the SPA reconnects with Last-Event-ID
// pointing outside the in-memory replay window, the server emits a
// `resync` event first so the SPA invalidates its caches instead of
// silently assuming gap-free delivery.

package push

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// EventReplayWindow caps how far back a reconnecting client can
// replay. Past this window the writer emits resync instead of
// replaying.
const EventReplayWindow = 60 * time.Second

// MaxReplayEvents caps the ring buffer's size per stream so a noisy
// IDLE producer cannot grow it without bound. 256 entries at the
// observed event sizes (< 256 bytes) bounds memory to under 64 KB
// per stream.
const MaxReplayEvents = 256

// KeepaliveInterval is the cadence of `: keepalive` comment lines.
// Proxies (nginx, Caddy, CDN) close idle text/event-stream
// connections after 30-60s; 15s gives two grace cycles.
const KeepaliveInterval = 15 * time.Second

// Event is one record on the SSE wire. The ID counter increments per
// stream so reconnecting clients can ask for everything after their
// last-seen id.
type Event struct {
	ID   uint64 `json:"-"`
	Type string `json:"-"`
	Data any    `json:"-"`
}

// streamRing is the per-stream replay buffer. It stores the most
// recent MaxReplayEvents events along with their wall-clock arrival
// time so the window-by-age check works.
type streamRing struct {
	mu     sync.Mutex
	events []ringEntry
	next   uint64
}

type ringEntry struct {
	id   uint64
	when time.Time
	wire []byte // pre-encoded SSE block ready to write
}

func newStreamRing() *streamRing {
	return &streamRing{events: make([]ringEntry, 0, MaxReplayEvents)}
}

// push assigns an id, encodes the SSE block, and stores the entry.
// Returns the assigned id so callers can correlate events with logs.
func (r *streamRing) push(eventType string, data any) (uint64, []byte, error) {
	payload, err := marshalSSEData(data)
	if err != nil {
		return 0, nil, err
	}
	if err := validateSSEEventType(eventType); err != nil {
		return 0, nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.next == ^uint64(0) {
		return 0, nil, errors.New("sse: event id exhausted")
	}
	r.next++
	id := r.next
	block := encodeSSEBlock(id, eventType, payload)
	entry := ringEntry{id: id, when: time.Now(), wire: block}
	if len(r.events) >= MaxReplayEvents {
		// Drop the oldest entry; len stays at the cap.
		r.events = append(r.events[:0], r.events[1:]...)
	}
	r.events = append(r.events, entry)
	return id, block, nil
}

// replayAfter returns the wire blocks for every event with id >
// lastSeen, filtered to those still inside the replay window. The
// second return says whether lastSeen can be trusted as a gap-free
// point in this ring. It is true even when there are no newer blocks:
// that means the client is already caught up.
func (r *streamRing) replayAfter(lastSeen uint64) ([][]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if lastSeen == 0 {
		return nil, false
	}
	cutoff := time.Now().Add(-EventReplayWindow)
	out := make([][]byte, 0, len(r.events))
	foundLastSeen := false
	for _, e := range r.events {
		if e.when.Before(cutoff) {
			continue
		}
		if e.id == lastSeen {
			foundLastSeen = true
			continue
		}
		if e.id > lastSeen {
			out = append(out, e.wire)
		}
	}
	return out, foundLastSeen
}

func marshalSSEData(data any) ([]byte, error) {
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("sse: encode data: %w", err)
	}
	return payload, nil
}

func validateSSEEventType(eventType string) error {
	if eventType == "" {
		return errors.New("sse: event type required")
	}
	if strings.ContainsAny(eventType, "\r\n") {
		return errors.New("sse: event type must not contain newlines")
	}
	return nil
}

func encodeSSEBlock(id uint64, eventType string, payload []byte) []byte {
	buf := make([]byte, 0, 32+len(payload))
	if id != 0 {
		buf = append(buf, "id: "...)
		buf = append(buf, strconv.FormatUint(id, 10)...)
		buf = append(buf, '\n')
	}
	buf = append(buf, "event: "...)
	buf = append(buf, eventType...)
	buf = append(buf, '\n')
	buf = append(buf, "data: "...)
	buf = append(buf, payload...)
	buf = append(buf, '\n', '\n')
	return buf
}

// HelloPayload is the `event: hello` data shape sent immediately
// after token validation.
type HelloPayload struct {
	StreamID            string `json:"stream_id"`
	MailboxID           string `json:"mailbox_id"`
	ReplayWindowSeconds int    `json:"replay_window_seconds"`
}

// ResyncPayload tells the SPA to invalidate caches because the
// client's Last-Event-ID fell outside the replay window.
type ResyncPayload struct {
	MailboxID string `json:"mailbox_id"`
	Reason    string `json:"reason"`
}

// StreamVerifier is the narrow surface the SSE handler needs from
// the A1 stream-token sealer. Production wires *StreamTokenSealer.
type StreamVerifier interface {
	Verify(token string) (StreamClaims, error)
}

// SessionMatcher checks that the cookie-backed session matches the
// claims encoded in the stream token. Production passes a helper
// that reads the wmhttp session middleware context.
type SessionMatcher interface {
	Matches(r *http.Request, claims StreamClaims) bool
}

// EventStreamOption customizes the SSE handler. Production uses the
// defaults; tests can shorten timers without sleeping for the real
// proxy keepalive interval.
type EventStreamOption func(*EventStreamServer)

// WithKeepaliveInterval overrides the keepalive cadence. Non-positive
// values are ignored so production cannot accidentally disable proxy
// keepalives through a bad option.
func WithKeepaliveInterval(interval time.Duration) EventStreamOption {
	return func(s *EventStreamServer) {
		if interval > 0 {
			s.keepaliveInterval = interval
		}
	}
}

// IdleSource resolves a (session, mailbox) pair to a per-session IDLE
// event broker. The SSE handler uses it to subscribe to mailbox deltas
// for the active stream. IdleSubscribeUnavailable makes the handler run in
// keepalive-only mode, while IdleSubscribeRetry ends the response after a
// retry hint so EventSource reconnects after background recovery.
//
// A stream watches exactly one mailbox, and the production source has to
// start an IMAP IDLE watcher for it, so Subscribe carries the mailbox id it
// resolves to a folder plus the request context bounding that work. The
// returned channel and unsubscribe func outlive ctx; ctx only bounds
// Subscribe itself.
type IdleSource interface {
	Subscribe(ctx context.Context, sessionID uuid.UUID, mailboxID string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult)
}

// IdleSubscribeResult is what a source reports when it cannot hand back a
// live subscription.
type IdleSubscribeResult int

const (
	// IdleSubscribeUnavailable means this stream cannot be fed and waiting
	// will not change that. The stream stays open on keepalives.
	IdleSubscribeUnavailable IdleSubscribeResult = iota
	// IdleSubscribeReady means the returned channel is live.
	IdleSubscribeReady
	// IdleSubscribeRetry means the source expects to be able to serve this
	// stream shortly -- after a webmail restart the in-memory mailclient pool
	// is empty until something re-dials it. The handler ends the stream with a
	// reconnection hint so the browser's EventSource comes back into a working
	// one, rather than holding a stream that can never emit until the SPA
	// rotates its token up to two minutes later.
	IdleSubscribeRetry
)

// IdleRetryAfter is the reconnection delay handed to EventSource when a source
// asks for a retry. Long enough for a background re-dial plus folder list to
// land, short enough that the gap is not user-visible.
const IdleRetryAfter = 2 * time.Second

// IdleSourceEvent is the production adapter's wire shape: the
// canonical mailbox id plus its counts. The SSE handler filters by
// mailbox id before publishing into the per-stream ring so unrelated
// mailbox deltas do not waste SSE bandwidth.
type IdleSourceEvent struct {
	MailboxID string
	Exists    uint32
}

// MailboxChangedPayload is the SSE-wire data shape consumers see
// for `event: mailbox_changed`. Phase 3 reports the mailbox id and
// the latest EXISTS count where known; the SPA invalidates
// TanStack Query caches keyed on the mailbox id regardless.
type MailboxChangedPayload struct {
	MailboxID string `json:"mailbox_id"`
	Exists    uint32 `json:"exists,omitempty"`
}

// EventStreamServer owns the replay rings for active stream tokens.
// Native EventSource reconnects open a new HTTP request with the same
// stream token, so the ring must outlive a single handler invocation.
type EventStreamServer struct {
	verifier          StreamVerifier
	matcher           SessionMatcher
	idleSource        IdleSource
	keepaliveInterval time.Duration

	// closed is shut on Close so active streams end promptly at
	// shutdown. An SSE response is a long-lived HTTP request, so
	// http.Server.Shutdown waits for it: without this, a single open
	// stream burned the whole graceful-shutdown budget on every deploy.
	closed    chan struct{}
	closeOnce sync.Once

	mu      sync.Mutex
	streams map[string]*eventStreamState
	// active tracks how many EventSource goroutines are currently
	// streaming for each (account, mailbox) pair. The delivery
	// dispatcher reads this to decide whether a foreground SSE
	// already covers a given event (skip push) or not (fan out).
	active map[activeKey]int
}

type activeKey struct {
	accountID uuid.UUID
	mailboxID string
}

// WithIdleSource wires a per-session IDLE subscriber into the SSE
// server. Production passes an adapter that resolves to
// mailclient.MailClient.Idle. Tests pass a fake to drive
// deterministic delta sequences.
func WithIdleSource(src IdleSource) EventStreamOption {
	return func(s *EventStreamServer) { s.idleSource = src }
}

type eventStreamState struct {
	ring      *streamRing
	streamID  string
	expiresAt time.Time
}

// NewEventStreamServer builds the stateful SSE handler surface.
func NewEventStreamServer(verifier StreamVerifier, matcher SessionMatcher, opts ...EventStreamOption) *EventStreamServer {
	s := &EventStreamServer{
		verifier:          verifier,
		matcher:           matcher,
		keepaliveInterval: KeepaliveInterval,
		streams:           make(map[string]*eventStreamState),
		active:            make(map[activeKey]int),
		closed:            make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Close ends every active stream and makes later requests return at once.
// Call it before http.Server.Shutdown so graceful shutdown is not held open
// by long-lived SSE responses; ordinary RPC requests still drain normally.
// Safe to call more than once.
func (s *EventStreamServer) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		close(s.closingLocked())
		clear(s.active)
	})
}

// closing reports the shutdown channel, tolerating a server built as a bare
// struct literal (tests) rather than through NewEventStreamServer.
func (s *EventStreamServer) closing() chan struct{} {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closingLocked()
}

func (s *EventStreamServer) closingLocked() chan struct{} {
	if s.closed == nil {
		s.closed = make(chan struct{})
	}
	return s.closed
}

// EventStreamHandler returns the http.HandlerFunc for /api/events.
// It validates the stream token, opens a text/event-stream response,
// emits hello or replay/resync, and starts a keepalive ticker. Call
// NewEventStreamServer with WithIdleSource to subscribe the stream to
// foreground mailbox-change events.
func EventStreamHandler(verifier StreamVerifier, matcher SessionMatcher) http.HandlerFunc {
	return NewEventStreamServer(verifier, matcher).Handle
}

// Handle serves GET /api/events.
func (s *EventStreamServer) Handle(w http.ResponseWriter, r *http.Request) {
	// Browsers fetch SSE same-origin. Reject explicit cross-site
	// fetches even though the browser's CORS gate also rejects;
	// belt + suspenders.
	if site := r.Header.Get("Sec-Fetch-Site"); strings.EqualFold(site, "cross-site") {
		http.Error(w, "cross-site SSE not allowed", http.StatusForbidden)
		return
	}
	token := r.URL.Query().Get("stream_token")
	if token == "" {
		http.Error(w, "stream_token required", http.StatusBadRequest)
		return
	}
	if s == nil || s.verifier == nil {
		http.Error(w, "event stream unavailable", http.StatusInternalServerError)
		return
	}
	claims, err := s.verifier.Verify(token)
	if err != nil {
		// Single generic error so a side-channel cannot
		// distinguish expired vs malformed vs forged tokens.
		http.Error(w, "stream token invalid", http.StatusUnauthorized)
		return
	}
	if s.matcher != nil && !s.matcher.Matches(r, claims) {
		http.Error(w, "stream token mismatch", http.StatusUnauthorized)
		return
	}
	closing := s.closing()
	closedAtStart := false
	select {
	case <-closing:
		closedAtStart = true
	default:
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	// X-Accel-Buffering: no disables nginx response buffering so
	// events flush immediately instead of waiting for a 4KB
	// buffer fill.
	w.Header().Set("X-Accel-Buffering", "no")

	state := s.stateForClaims(claims)
	// Subscribe before initial replay/hello writes so a mailbox
	// delta that arrives while the response is opening waits in the
	// source buffer instead of falling between replay and live mode.
	var idleEvents <-chan IdleSourceEvent
	var unsubscribe func()
	var deactivate func()
	retryRequested := false
	if s.idleSource != nil && !closedAtStart {
		// Subscribe may do bounded setup before returning. Merge the server's
		// shutdown signal into the request context so Close can interrupt that
		// setup instead of waiting for the handler to reach its stream loop.
		subscribeCtx, cancelSubscribe := context.WithCancel(r.Context())
		defer cancelSubscribe()
		subscribeDone := make(chan struct{})
		go func() {
			select {
			case <-closing:
				cancelSubscribe()
			case <-subscribeDone:
			}
		}()
		ch, unsub, result := s.idleSource.Subscribe(subscribeCtx, claims.SessionID, claims.MailboxID)
		close(subscribeDone)
		cancelSubscribe()
		retryRequested = result == IdleSubscribeRetry
		if result == IdleSubscribeReady {
			idleEvents = ch
			unsubscribe = unsub
			// Mark this (account, mailbox) pair active only while
			// this handler has an IDLE subscription that can feed
			// mailbox_changed events to the foreground EventSource.
			// Keepalive-only streams must not suppress WebPush.
			deactivate = s.activate(claims.EmailAccountID, claims.MailboxID)
		}
	}
	if unsubscribe != nil {
		defer unsubscribe()
	}
	defer func() {
		if deactivate != nil {
			deactivate()
		}
	}()
	// Close may have landed while we were registering. Bail out before
	// writing anything so the stream does not register as active behind
	// the shutdown.
	if !closedAtStart {
		select {
		case <-closing:
			return
		default:
		}
	}

	last := parseLastEventID(r.Header.Get("Last-Event-ID"))
	if last > 0 {
		blocks, within := state.ring.replayAfter(last)
		if !within {
			_, resyncBlock, err := state.ring.push("resync", ResyncPayload{
				MailboxID: claims.MailboxID,
				Reason:    "replay_window_missed",
			})
			if err != nil {
				return
			}
			if !writeAndFlush(w, flusher, resyncBlock) {
				return
			}
		} else {
			for _, b := range blocks {
				if !writeAndFlush(w, flusher, b) {
					return
				}
			}
		}
	} else {
		_, helloWire, err := state.ring.push("hello", HelloPayload{
			StreamID:            state.streamID,
			MailboxID:           claims.MailboxID,
			ReplayWindowSeconds: int(EventReplayWindow / time.Second),
		})
		if err != nil {
			http.Error(w, "encode hello", http.StatusInternalServerError)
			return
		}
		if !writeAndFlush(w, flusher, helloWire) {
			return
		}
	}

	if retryRequested {
		// The source expects to be able to serve this stream shortly. Hand the
		// client a reconnection delay and end the stream, so EventSource comes
		// back into a live one instead of holding this one open on keepalives
		// until the SPA rotates its stream token.
		retryLine := "retry: " + strconv.FormatInt(IdleRetryAfter.Milliseconds(), 10) + "\n\n"
		if !writeAndFlush(w, flusher, []byte(retryLine)) {
			return
		}
		return
	}

	ticker := time.NewTicker(s.keepaliveInterval)
	defer ticker.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-closing:
			// Server shutting down. End the stream so Shutdown can
			// finish; the SPA's EventSource reconnects on its own.
			return
		case <-ticker.C:
			if _, err := w.Write([]byte(": keepalive\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case ev, ok := <-idleEvents:
			if !ok {
				// Source closed (logout, eviction). Stop
				// listening but keep the stream alive on
				// keepalive — the SPA will see staleness
				// via the polling fallback.
				idleEvents = nil
				if deactivate != nil {
					deactivate()
					deactivate = nil
				}
				continue
			}
			if ev.MailboxID != claims.MailboxID {
				// Different mailbox of the same session;
				// SPA's WebPush channel (Stage D) handles
				// background mailbox notifications.
				continue
			}
			_, block, err := state.ring.push("mailbox_changed", MailboxChangedPayload(ev))
			if err != nil {
				return
			}
			if !writeAndFlush(w, flusher, block) {
				return
			}
		}
	}
}

func (s *EventStreamServer) stateForClaims(claims StreamClaims) *eventStreamState {
	key := streamKey(claims)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpiredLocked(time.Now())
	if state, ok := s.streams[key]; ok {
		if expiresAt := claims.Exp.Add(EventReplayWindow); expiresAt.After(state.expiresAt) {
			state.expiresAt = expiresAt
		}
		return state
	}
	state := &eventStreamState{
		ring:      newStreamRing(),
		streamID:  uuid.NewString(),
		expiresAt: claims.Exp.Add(EventReplayWindow),
	}
	s.streams[key] = state
	return state
}

func (s *EventStreamServer) pruneExpiredLocked(now time.Time) {
	for key, state := range s.streams {
		if now.After(state.expiresAt) {
			delete(s.streams, key)
		}
	}
}

// IsActive reports whether at least one EventSource is currently
// streaming for the given (account, mailbox) pair. The push delivery
// hub calls this to decide whether to suppress a WebPush fan-out
// because the foreground SSE already covers the user.
func (s *EventStreamServer) IsActive(accountID uuid.UUID, mailboxID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active[activeKey{accountID: accountID, mailboxID: mailboxID}] > 0
}

func (s *EventStreamServer) activate(accountID uuid.UUID, mailboxID string) func() {
	if s == nil {
		return func() {}
	}
	if !s.addActive(accountID, mailboxID) {
		return func() {}
	}
	active := true
	return func() {
		if !active {
			return
		}
		s.removeActive(accountID, mailboxID)
		active = false
	}
}

func (s *EventStreamServer) addActive(accountID uuid.UUID, mailboxID string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.closingLocked():
		return false
	default:
	}
	if s.active == nil {
		s.active = make(map[activeKey]int)
	}
	s.active[activeKey{accountID: accountID, mailboxID: mailboxID}]++
	return true
}

func (s *EventStreamServer) removeActive(accountID uuid.UUID, mailboxID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := activeKey{accountID: accountID, mailboxID: mailboxID}
	n := s.active[k]
	if n <= 1 {
		delete(s.active, k)
		return
	}
	s.active[k] = n - 1
}

func streamKey(claims StreamClaims) string {
	return claims.SessionID.String() + ":" + claims.EmailAccountID.String() + ":" + claims.MailboxID + ":" + claims.JTI
}

func writeAndFlush(w http.ResponseWriter, flusher http.Flusher, b []byte) bool {
	if _, err := w.Write(b); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

// parseLastEventID parses the SSE-spec Last-Event-ID header. Browser
// implementations send the raw value the server emitted on `id:`.
func parseLastEventID(raw string) uint64 {
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0
	}
	return v
}

// matcherFunc lets callers pass a closure in place of a struct.
type matcherFunc func(r *http.Request, claims StreamClaims) bool

func (m matcherFunc) Matches(r *http.Request, c StreamClaims) bool { return m(r, c) }

// MatcherFunc adapts a closure to SessionMatcher; useful for wiring
// the existing wmhttp.SessionFromContext check without a new struct.
func MatcherFunc(fn func(r *http.Request, c StreamClaims) bool) SessionMatcher {
	return matcherFunc(fn)
}
