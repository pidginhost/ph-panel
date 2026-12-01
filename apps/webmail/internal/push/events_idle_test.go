package push

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeIdleSource emits canned events on request.
type fakeIdleSource struct {
	ch  chan IdleSourceEvent
	hit bool
}

func (f *fakeIdleSource) Subscribe(context.Context, uuid.UUID, string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
	f.hit = true
	return f.ch, func() { /* drain */ }, IdleSubscribeReady
}

type waitableStreamRecorder struct {
	header http.Header
	body   bytes.Buffer
	mu     sync.Mutex
	writes chan string
}

func newWaitableStreamRecorder() *waitableStreamRecorder {
	return &waitableStreamRecorder{
		header: make(http.Header),
		writes: make(chan string, 16),
	}
}

func (r *waitableStreamRecorder) Header() http.Header {
	return r.header
}

func (r *waitableStreamRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n, err := r.body.Write(p)
	if n > 0 {
		select {
		case r.writes <- string(p[:n]):
		default:
		}
	}
	return n, err
}

func (r *waitableStreamRecorder) WriteHeader(int) {}

func (r *waitableStreamRecorder) Flush() {}

func (r *waitableStreamRecorder) BodyString() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

type blockingFirstWriteRecorder struct {
	*waitableStreamRecorder
	release chan struct{}
	blocked chan struct{}
	once    sync.Once
}

func newBlockingFirstWriteRecorder() *blockingFirstWriteRecorder {
	return &blockingFirstWriteRecorder{
		waitableStreamRecorder: newWaitableStreamRecorder(),
		release:                make(chan struct{}),
		blocked:                make(chan struct{}),
	}
}

func (r *blockingFirstWriteRecorder) Write(p []byte) (int, error) {
	block := false
	r.once.Do(func() { block = true })
	if block {
		close(r.blocked)
		<-r.release
	}
	return r.waitableStreamRecorder.Write(p)
}

func (r *blockingFirstWriteRecorder) Release() {
	r.once.Do(func() {})
	select {
	case <-r.release:
	default:
		close(r.release)
	}
}

func waitForStreamWrite(t *testing.T, rec *waitableStreamRecorder, needle string) {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		select {
		case chunk := <-rec.writes:
			if strings.Contains(chunk, needle) {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q; body:\n%s", needle, rec.BodyString())
		}
	}
}

func waitForSignal(t *testing.T, ch <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func TestEventStreamServer_PublishesMailboxChanged(t *testing.T) {
	src := &fakeIdleSource{ch: make(chan IdleSourceEvent, 4)}
	server := NewEventStreamServer(
		stubVerifier{claims: validClaims()},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()

	// Wait for hello before emitting the IDLE event.
	waitForStreamWrite(t, rec, "event: hello")
	src.ch <- IdleSourceEvent{MailboxID: "mbox-inbox", Exists: 5}
	// Wait for the SSE writer to flush the event.
	waitForStreamWrite(t, rec, "event: mailbox_changed")
	cancel()
	<-done

	body := rec.BodyString()
	if !strings.Contains(body, "event: mailbox_changed") {
		t.Fatalf("missing mailbox_changed event:\n%s", body)
	}
	if !strings.Contains(body, `"mailbox_id":"mbox-inbox"`) {
		t.Fatalf("mailbox_changed payload missing mailbox id:\n%s", body)
	}
	if !strings.Contains(body, `"exists":5`) {
		t.Fatalf("mailbox_changed payload missing exists:\n%s", body)
	}
	if !src.hit {
		t.Fatal("IdleSource.Subscribe not called")
	}
}

func TestEventStreamServer_SubscribesBeforeInitialWrite(t *testing.T) {
	idleCh := make(chan IdleSourceEvent, 1)
	subscribed := make(chan struct{})
	src := IdleSourceFunc(func(context.Context, uuid.UUID, string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
		close(subscribed)
		return idleCh, func() {}, IdleSubscribeReady
	})
	server := NewEventStreamServer(
		stubVerifier{claims: validClaims()},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(ctx)
	rec := newBlockingFirstWriteRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()
	defer func() {
		rec.Release()
		cancel()
		<-done
	}()

	waitForSignal(t, subscribed, "idle subscription")
	idleCh <- IdleSourceEvent{MailboxID: "mbox-inbox", Exists: 6}
	rec.Release()
	waitForStreamWrite(t, rec.waitableStreamRecorder, "event: mailbox_changed")
}

func TestEventStreamServer_ActiveTracksSubscribedStream(t *testing.T) {
	claims := validClaims()
	src := &fakeIdleSource{ch: make(chan IdleSourceEvent)}
	server := NewEventStreamServer(
		stubVerifier{claims: claims},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("event stream did not exit during cleanup")
		}
	})

	waitForStreamWrite(t, rec, "event: hello")
	if !server.IsActive(claims.EmailAccountID, claims.MailboxID) {
		t.Fatal("subscribed stream should mark mailbox active")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("event stream did not exit after cancel")
	}
	if server.IsActive(claims.EmailAccountID, claims.MailboxID) {
		t.Fatal("active marker should be removed after stream exit")
	}
}

func TestEventStreamServer_KeepaliveOnlyStreamIsNotActive(t *testing.T) {
	claims := validClaims()
	src := IdleSourceFunc(func(context.Context, uuid.UUID, string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
		return nil, nil, IdleSubscribeUnavailable
	})
	server := NewEventStreamServer(
		stubVerifier{claims: claims},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()
	defer func() {
		cancel()
		<-done
	}()

	waitForStreamWrite(t, rec, "event: hello")
	if server.IsActive(claims.EmailAccountID, claims.MailboxID) {
		t.Fatal("keepalive-only stream must not suppress push delivery")
	}
}

func TestEventStreamServer_FiltersOtherMailboxes(t *testing.T) {
	src := &fakeIdleSource{ch: make(chan IdleSourceEvent, 4)}
	server := NewEventStreamServer(
		stubVerifier{claims: validClaims()},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()

	waitForStreamWrite(t, rec, "event: hello")
	// Send an event for a different folder, which must be filtered, then
	// one for the stream's own folder. The handler reads the source in
	// order, so once the second is written the first has been handled.
	src.ch <- IdleSourceEvent{MailboxID: "mbox-sent", Exists: 9}
	src.ch <- IdleSourceEvent{MailboxID: "mbox-inbox", Exists: 5}
	waitForStreamWrite(t, rec, "event: mailbox_changed")
	cancel()
	<-done

	body := rec.BodyString()
	if got := strings.Count(body, "event: mailbox_changed"); got != 1 {
		t.Fatalf("expected only the matching folder's event, got %d:\n%s", got, body)
	}
	if strings.Contains(body, `"mailbox_id":"mbox-sent"`) || strings.Contains(body, `"exists":9`) {
		t.Fatalf("expected filter on non-matching folder:\n%s", body)
	}
	if !strings.Contains(body, `"exists":5`) {
		t.Fatalf("matching folder event missing:\n%s", body)
	}
}

func TestEventStreamServer_SurvivesIdleSourceClose(t *testing.T) {
	claims := validClaims()
	src := &fakeIdleSource{ch: make(chan IdleSourceEvent)}
	server := NewEventStreamServer(
		stubVerifier{claims: claims},
		nil,
		WithKeepaliveInterval(10*time.Millisecond),
		WithIdleSource(src),
	)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()
	// Close the IDLE channel; handler must keep ticking keepalives.
	close(src.ch)
	waitForStreamWrite(t, rec, ": keepalive")
	cancel()
	<-done
	if !strings.Contains(rec.BodyString(), ": keepalive") {
		t.Fatalf("expected keepalive after idle source close:\n%s", rec.BodyString())
	}
	if server.IsActive(claims.EmailAccountID, claims.MailboxID) {
		t.Fatal("closed idle source should remove active marker")
	}
}

func TestEventStreamServer_UnsubscribesOnExit(t *testing.T) {
	unsubscribed := make(chan struct{})
	src := IdleSourceFunc(func(context.Context, uuid.UUID, string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
		ch := make(chan IdleSourceEvent)
		return ch, func() { close(unsubscribed) }, IdleSubscribeReady
	})
	server := NewEventStreamServer(
		stubVerifier{claims: validClaims()},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)
	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()

	waitForStreamWrite(t, rec, "event: hello")
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("event stream did not exit after cancel")
	}
	select {
	case <-unsubscribed:
	case <-time.After(time.Second):
		t.Fatal("idle source was not unsubscribed")
	}
}

type IdleSourceFunc func(context.Context, uuid.UUID, string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult)

func (f IdleSourceFunc) Subscribe(ctx context.Context, sessionID uuid.UUID, mailboxID string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
	if f == nil {
		return nil, nil, IdleSubscribeUnavailable
	}
	return f(ctx, sessionID, mailboxID)
}

// TestEventStreamServer_SubscribeCarriesMailboxAndContext pins the seam the
// watcher manager needs. A stream is scoped to one mailbox, and starting an
// IMAP IDLE watcher takes a folder name plus a context to bound the work, so
// the session id alone is not enough to resolve either.
func TestEventStreamServer_SubscribeCarriesMailboxAndContext(t *testing.T) {
	claims := validClaims()
	type subscribeCall struct {
		ctx       context.Context
		ctxErr    error
		sessionID uuid.UUID
		mailboxID string
	}
	calls := make(chan subscribeCall, 1)
	src := IdleSourceFunc(func(ctx context.Context, sessionID uuid.UUID, mailboxID string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
		calls <- subscribeCall{ctx: ctx, ctxErr: ctx.Err(), sessionID: sessionID, mailboxID: mailboxID}
		return make(chan IdleSourceEvent), func() {}, IdleSubscribeReady
	})
	server := NewEventStreamServer(
		stubVerifier{claims: claims},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()
	waitForStreamWrite(t, rec, "event: hello")

	var got subscribeCall
	select {
	case got = <-calls:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("IdleSource.Subscribe was not called")
	}
	if got.sessionID != claims.SessionID {
		t.Errorf("session id = %s, want %s", got.sessionID, claims.SessionID)
	}
	if got.mailboxID != claims.MailboxID {
		t.Errorf("mailbox id = %q, want %q", got.mailboxID, claims.MailboxID)
	}
	if got.ctx == nil {
		t.Fatal("Subscribe got a nil context")
	}
	if got.ctxErr != nil {
		t.Fatalf("Subscribe got an already-cancelled context: %v", got.ctxErr)
	}
	select {
	case <-got.ctx.Done():
	case <-time.After(time.Second):
		cancel()
		t.Fatal("Subscribe context outlived subscription setup")
	}
	if ctx.Err() != nil {
		t.Fatal("request context was cancelled with subscription context")
	}

	cancel()
	<-done
}

// TestEventStreamServer_EndsStreamWhenSourceAsksForRetry covers the window
// after a webmail restart: the mailclient pool is empty, so the source cannot
// watch anything yet but expects to be able to shortly. Holding the stream open
// on keepalives would leave live refresh dead until the SPA rotates its stream
// token, up to two minutes later. Ending it with a retry hint lets the
// browser's own EventSource reconnect into a working stream instead.
func TestEventStreamServer_EndsStreamWhenSourceAsksForRetry(t *testing.T) {
	src := IdleSourceFunc(func(context.Context, uuid.UUID, string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
		return nil, nil, IdleSubscribeRetry
	})
	server := NewEventStreamServer(
		stubVerifier{claims: validClaims()},
		nil,
		WithKeepaliveInterval(time.Hour),
		WithIdleSource(src),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not end the stream when the source asked for a retry")
	}

	body := rec.BodyString()
	const retryFrame = "retry: 2000\n\n"
	if !strings.HasSuffix(body, retryFrame) {
		t.Fatalf("stream did not end with the expected reconnection hint:\n%s", body)
	}
	helloAt := strings.Index(body, "event: hello")
	if helloAt < 0 {
		t.Fatalf("client needs the hello frame before the stream ends:\n%s", body)
	}
	if retryAt := strings.LastIndex(body, retryFrame); retryAt < helloAt {
		t.Fatalf("reconnection hint preceded the hello frame:\n%s", body)
	}
}

// TestEventStreamServer_KeepsStreamWhenSourceIsUnavailable pins the other
// branch: a session that has no mail client and no prospect of one must not
// turn into a reconnect loop, so the stream stays open on keepalives.
func TestEventStreamServer_KeepsStreamWhenSourceIsUnavailable(t *testing.T) {
	src := IdleSourceFunc(func(context.Context, uuid.UUID, string) (<-chan IdleSourceEvent, func(), IdleSubscribeResult) {
		return nil, nil, IdleSubscribeUnavailable
	})
	server := NewEventStreamServer(
		stubVerifier{claims: validClaims()},
		nil,
		WithKeepaliveInterval(10*time.Millisecond),
		WithIdleSource(src),
	)

	req := httptest.NewRequest(http.MethodGet, "/api/events?stream_token=tok", nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	rec := newWaitableStreamRecorder()
	done := make(chan struct{})
	go func() { server.Handle(rec, req); close(done) }()

	waitForStreamWrite(t, rec, ": keepalive")
	if strings.Contains(rec.BodyString(), "retry:") {
		t.Fatal("an unavailable source must not ask the client to reconnect")
	}
	cancel()
	<-done
}
