package push

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type stubVerifier struct {
	claims StreamClaims
	err    error
}

func (s stubVerifier) Verify(string) (StreamClaims, error) {
	if s.err != nil {
		return StreamClaims{}, s.err
	}
	return s.claims, nil
}

func validClaims() StreamClaims {
	return StreamClaims{
		SessionID:      uuid.New(),
		EmailAccountID: uuid.New(),
		MailboxID:      "mbox-inbox",
		JTI:            "jti-1",
		Exp:            time.Now().Add(EventStreamTokenTTL),
	}
}

func TestEventStreamHandler_HelloEmittedFirst(t *testing.T) {
	v := stubVerifier{claims: validClaims()}
	h := EventStreamHandler(v, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	rec := runStreamFor(t, h, req, 20*time.Millisecond)
	body := rec.Body.String()
	if !strings.Contains(body, "event: hello") {
		t.Fatalf("missing hello event:\n%s", body)
	}
	if !strings.Contains(body, "id: 1") {
		t.Fatalf("missing id line:\n%s", body)
	}
	if !strings.Contains(body, "mbox-inbox") {
		t.Fatalf("hello payload missing mailbox id:\n%s", body)
	}
}

func TestEventStreamHandler_MissingTokenReturns400(t *testing.T) {
	h := EventStreamHandler(stubVerifier{claims: validClaims()}, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/events", nil)
	h(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestEventStreamHandler_InvalidTokenReturns401(t *testing.T) {
	h := EventStreamHandler(stubVerifier{err: ErrTokenInvalid}, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=bad", nil)
	h(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestEventStreamHandler_CrossSiteFetchRejected(t *testing.T) {
	h := EventStreamHandler(stubVerifier{claims: validClaims()}, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	h(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", rec.Code)
	}
}

func TestEventStreamHandler_SessionMismatchReturns401(t *testing.T) {
	matcher := MatcherFunc(func(r *http.Request, c StreamClaims) bool { return false })
	h := EventStreamHandler(stubVerifier{claims: validClaims()}, matcher)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	h(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}
}

func TestEventStreamHandler_ResponseHeaders(t *testing.T) {
	h := EventStreamHandler(stubVerifier{claims: validClaims()}, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	rec := runStreamFor(t, h, req, 20*time.Millisecond)
	want := map[string]string{
		"Content-Type":      "text/event-stream",
		"Cache-Control":     "no-store",
		"X-Accel-Buffering": "no",
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Fatalf("header %s: want %q, got %q", k, v, got)
		}
	}
}

func TestEventStreamHandler_ReconnectReplaysExistingStreamRing(t *testing.T) {
	claims := validClaims()
	server := NewEventStreamServer(stubVerifier{claims: claims}, nil, WithKeepaliveInterval(time.Hour))
	firstReq := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	first := runStreamFor(t, server.Handle, firstReq, 20*time.Millisecond)
	if !strings.Contains(first.Body.String(), "event: hello") {
		t.Fatalf("first connection missing hello:\n%s", first.Body.String())
	}

	state := server.stateForClaims(claims)
	if _, _, err := state.ring.push("mailbox_changed", map[string]any{"mailbox_id": claims.MailboxID, "new": 1}); err != nil {
		t.Fatal(err)
	}

	reconnectReq := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	reconnectReq.Header.Set("Last-Event-ID", "1")
	reconnect := runStreamFor(t, server.Handle, reconnectReq, 20*time.Millisecond)
	body := reconnect.Body.String()
	if strings.Contains(body, "event: resync") {
		t.Fatalf("reconnect should replay without resync:\n%s", body)
	}
	if strings.Contains(body, "event: hello") {
		t.Fatalf("reconnect replay should not emit a fresh hello before replay:\n%s", body)
	}
	if !strings.Contains(body, "id: 2") || !strings.Contains(body, "event: mailbox_changed") {
		t.Fatalf("missing replayed mailbox_changed event:\n%s", body)
	}
}

func TestEventStreamHandler_ReconnectOutsideWindowSendsResyncFirst(t *testing.T) {
	claims := validClaims()
	server := NewEventStreamServer(stubVerifier{claims: claims}, nil, WithKeepaliveInterval(time.Hour))
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	req.Header.Set("Last-Event-ID", "99")
	rec := runStreamFor(t, server.Handle, req, 20*time.Millisecond)
	body := rec.Body.String()
	if strings.Contains(body, "event: hello") {
		t.Fatalf("missed replay must not send hello before resync:\n%s", body)
	}
	if !strings.HasPrefix(body, "id: 1\nevent: resync\n") {
		t.Fatalf("resync was not first event:\n%s", body)
	}
	if !strings.Contains(body, `"mailbox_id":"mbox-inbox"`) || !strings.Contains(body, `"reason":"replay_window_missed"`) {
		t.Fatalf("resync payload missing mailbox or reason:\n%s", body)
	}
}

func TestEventStreamHandler_StopsWhenInitialWriteFails(t *testing.T) {
	h := NewEventStreamServer(stubVerifier{claims: validClaims()}, nil, WithKeepaliveInterval(time.Hour)).Handle
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(ctx)
	writer := newFailingFlushWriter()
	done := make(chan struct{})
	go func() { h(writer, req); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("handler kept running after response write failed")
	}
	if writer.writes != 1 {
		t.Fatalf("writes=%d want 1", writer.writes)
	}
}

func TestStreamRing_PushAndReplay(t *testing.T) {
	ring := newStreamRing()
	for i := 0; i < 5; i++ {
		if _, _, err := ring.push("test", map[string]int{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	blocks, within := ring.replayAfter(2)
	if !within {
		t.Fatal("expected within window")
	}
	if len(blocks) != 3 {
		t.Fatalf("expected 3 blocks for ids > 2, got %d", len(blocks))
	}
}

func TestStreamRing_ReplayAfterLastSeenWithNoNewEventsIsWithinWindow(t *testing.T) {
	ring := newStreamRing()
	if _, _, err := ring.push("hello", map[string]string{"ok": "yes"}); err != nil {
		t.Fatal(err)
	}
	blocks, within := ring.replayAfter(1)
	if !within {
		t.Fatal("last seen id is in-window and should be caught up")
	}
	if len(blocks) != 0 {
		t.Fatalf("expected no replay blocks, got %d", len(blocks))
	}
}

func TestStreamRing_ReplayAfterZeroIsNotTrusted(t *testing.T) {
	ring := newStreamRing()
	if _, _, err := ring.push("hello", map[string]string{"ok": "yes"}); err != nil {
		t.Fatal(err)
	}
	blocks, within := ring.replayAfter(0)
	if within {
		t.Fatal("zero is not an in-ring event id and must not be trusted as gap-free")
	}
	if len(blocks) != 0 {
		t.Fatalf("expected no replay blocks for untrusted zero id, got %d", len(blocks))
	}
}

func TestStreamRing_ReplayBeforeWindowMisses(t *testing.T) {
	ring := newStreamRing()
	for i := 0; i < 3; i++ {
		if _, _, err := ring.push("test", map[string]int{"n": i}); err != nil {
			t.Fatal(err)
		}
	}
	// Force entries past the window.
	ring.mu.Lock()
	for i := range ring.events {
		ring.events[i].when = time.Now().Add(-2 * EventReplayWindow)
	}
	ring.mu.Unlock()
	_, within := ring.replayAfter(0)
	if within {
		t.Fatal("expected stale ring to miss the window")
	}
}

func TestStreamRing_BoundedSize(t *testing.T) {
	ring := newStreamRing()
	for i := 0; i < MaxReplayEvents+50; i++ {
		if _, _, err := ring.push("test", i); err != nil {
			t.Fatal(err)
		}
	}
	ring.mu.Lock()
	defer ring.mu.Unlock()
	if got := len(ring.events); got > MaxReplayEvents {
		t.Fatalf("ring grew past cap: got %d, want <= %d", got, MaxReplayEvents)
	}
	// Newest entry must hold the most recent id.
	if ring.events[len(ring.events)-1].id != uint64(MaxReplayEvents+50) {
		t.Fatalf("last id %d wrong", ring.events[len(ring.events)-1].id)
	}
}

func TestEventStreamHandler_KeepaliveEmitted(t *testing.T) {
	v := stubVerifier{claims: validClaims()}
	h := NewEventStreamServer(v, nil, WithKeepaliveInterval(5*time.Millisecond)).Handle
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithTimeout(req.Context(), 100*time.Millisecond)
	defer cancel()
	req = req.WithContext(ctx)
	done := make(chan struct{})
	go func() { h(rec, req); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("event stream did not stop after context timeout")
	}
	if !strings.Contains(rec.Body.String(), ": keepalive") {
		t.Fatalf("missing keepalive comment:\n%s", rec.Body.String())
	}
}

func TestParseLastEventID(t *testing.T) {
	cases := map[string]uint64{
		"":    0,
		"abc": 0,
		"42":  42,
	}
	for in, want := range cases {
		if got := parseLastEventID(in); got != want {
			t.Fatalf("parseLastEventID(%q) = %d, want %d", in, got, want)
		}
	}
}

func runStreamFor(t *testing.T, h http.HandlerFunc, req *http.Request, d time.Duration) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	done := make(chan struct{})
	go func() { h(rec, req); close(done) }()
	time.Sleep(d)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("event stream did not stop after cancel")
	}
	return rec
}

type failingFlushWriter struct {
	header http.Header
	writes int
}

func newFailingFlushWriter() *failingFlushWriter {
	return &failingFlushWriter{header: make(http.Header)}
}

func (w *failingFlushWriter) Header() http.Header {
	return w.header
}

func (w *failingFlushWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, errors.New("write failed")
}

func (w *failingFlushWriter) WriteHeader(int) {}

func (w *failingFlushWriter) Flush() {}

// TestEventStreamServer_CloseEndsActiveStream is the shutdown regression
// guard. An SSE response is a long-lived HTTP request, so http.Server's
// graceful Shutdown waits for it: with a stream open, shutdown burned its
// whole 10s budget and then handed the already-expired context to the index
// pipeline's own shutdown, which failed instantly. Verified on the live
// deployment -- restarts logged
// `graceful shutdown error="context deadline exceeded"` only while a browser
// held a stream open, and were clean without one.
//
// Close must therefore end active streams so Shutdown can finish promptly,
// while leaving ordinary RPC requests to drain normally.
func TestEventStreamServer_CloseEndsActiveStream(t *testing.T) {
	s := NewEventStreamServer(stubVerifier{claims: validClaims()}, nil)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	rec := newWaitableStreamRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handle(rec, req)
	}()

	waitForStreamWrite(t, rec, "event: hello")
	s.Close()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not end the active stream; graceful shutdown would block")
	}
	if body := rec.BodyString(); !strings.Contains(body, "event: hello") {
		t.Fatalf("stream did not emit before close:\n%s", body)
	}
}

// TestEventStreamServer_CloseIsIdempotent keeps a double shutdown (signal
// plus deferred cleanup) from panicking on a closed channel.
func TestEventStreamServer_CloseIsIdempotent(t *testing.T) {
	s := NewEventStreamServer(stubVerifier{claims: validClaims()}, nil)
	s.Close()
	s.Close()
}

func TestEventStreamServer_BareLiteralCloseSignalsExistingWaiter(t *testing.T) {
	s := &EventStreamServer{}
	closing := s.closing()
	if closing == nil {
		t.Fatal("bare EventStreamServer returned a nil shutdown channel")
	}

	s.Close()
	select {
	case <-closing:
	case <-time.After(time.Second):
		t.Fatal("Close did not signal the shutdown channel obtained before Close")
	}
	s.Close()
}

// TestEventStreamServer_HandleAfterCloseReturns keeps a request that arrives
// during shutdown from hanging until its own timeout.
func TestEventStreamServer_HandleAfterCloseReturns(t *testing.T) {
	s := NewEventStreamServer(stubVerifier{claims: validClaims()}, nil)
	s.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handle(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Handle blocked after Close")
	}
}

func TestEventStreamServer_CloseRunsStreamCleanup(t *testing.T) {
	claims := validClaims()
	unsubscribed := make(chan struct{})
	src := IdleSourceFunc(func(context.Context, uuid.UUID, string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
		return make(chan IdleSourceEvent), func() { close(unsubscribed) }, IdleSubscribeReady
	})
	s := NewEventStreamServer(
		stubVerifier{claims: claims},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handle(rec, httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil))
	}()

	waitForStreamWrite(t, rec, "event: hello")
	if !s.IsActive(claims.EmailAccountID, claims.MailboxID) {
		t.Fatal("stream did not register as active before Close")
	}
	s.Close()
	waitForSignal(t, done, "event stream exit")
	waitForSignal(t, unsubscribed, "idle unsubscribe")
	if s.IsActive(claims.EmailAccountID, claims.MailboxID) {
		t.Fatal("Close left the stream registered as active")
	}
}

func TestEventStreamServer_CloseDuringRegistrationDoesNotReactivate(t *testing.T) {
	claims := validClaims()
	subscribeStarted := make(chan struct{})
	subscribeCancelled := make(chan struct{})
	forceSubscribeReturn := make(chan struct{})
	unsubscribed := make(chan struct{})
	src := IdleSourceFunc(func(ctx context.Context, _ uuid.UUID, _ string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
		close(subscribeStarted)
		select {
		case <-ctx.Done():
			close(subscribeCancelled)
		case <-forceSubscribeReturn:
		}
		return make(chan IdleSourceEvent), func() { close(unsubscribed) }, IdleSubscribeReady
	})
	s := NewEventStreamServer(
		stubVerifier{claims: claims},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)
	rec := newBlockingFirstWriteRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Handle(rec, httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil))
	}()
	defer func() {
		rec.Release()
		s.Close()
		select {
		case <-forceSubscribeReturn:
		default:
			close(forceSubscribeReturn)
		}
		waitForSignal(t, done, "event stream exit")
	}()

	waitForSignal(t, subscribeStarted, "idle subscription start")
	s.Close()
	select {
	case <-done:
	case <-rec.blocked:
		t.Fatal("stream started its initial write after Close completed")
	case <-time.After(time.Second):
		rec.Release()
		close(forceSubscribeReturn)
		t.Fatal("Close did not cancel idle subscription registration")
	}
	waitForSignal(t, subscribeCancelled, "idle subscription cancellation")
	if s.IsActive(claims.EmailAccountID, claims.MailboxID) {
		t.Fatal("stream registered as active after Close completed")
	}
	waitForSignal(t, unsubscribed, "idle unsubscribe")
}

func TestEventStreamServer_ClosePreservesReplayRing(t *testing.T) {
	claims := validClaims()
	s := NewEventStreamServer(stubVerifier{claims: claims}, nil, WithKeepaliveInterval(time.Hour))
	state := s.stateForClaims(claims)
	if _, _, err := state.ring.push("hello", HelloPayload{MailboxID: claims.MailboxID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := state.ring.push("mailbox_changed", MailboxChangedPayload{MailboxID: claims.MailboxID, Exists: 7}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	req.Header.Set("Last-Event-ID", "1")
	rec := httptest.NewRecorder()
	s.Handle(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "id: 2\nevent: mailbox_changed\n") {
		t.Fatalf("Close discarded the reconnect replay event:\n%s", body)
	}
	if strings.Contains(body, "event: resync") {
		t.Fatalf("reconnect should replay the retained ring without resync:\n%s", body)
	}
}
