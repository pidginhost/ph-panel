package http

import (
	"context"
	"encoding/json"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

// concurrencyProbe records the highest number of handler invocations
// that were ever in flight at the same time.
type concurrencyProbe struct {
	inFlight atomic.Int32
	peak     atomic.Int32
}

func (p *concurrencyProbe) enter() {
	cur := p.inFlight.Add(1)
	for {
		peak := p.peak.Load()
		if cur <= peak || p.peak.CompareAndSwap(peak, cur) {
			return
		}
	}
}

func (p *concurrencyProbe) leave() { p.inFlight.Add(-1) }

// probeDispatcher registers a handler that holds for a beat so
// overlapping requests are observable.
func probeDispatcher(p *concurrencyProbe) *Dispatcher {
	d := quietDispatcher()
	d.Register("Test/hold", func(_ context.Context, _ json.RawMessage) (any, error) {
		p.enter()
		time.Sleep(25 * time.Millisecond)
		p.leave()
		return map[string]any{"ok": true}, nil
	})
	return d
}

func holdRequest(s session.Session) *nethttp.Request {
	body := `{"using":["urn:phpanel:webmail:core"],"method_calls":[["Test/hold",{},"0"]]}`
	req := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", strings.NewReader(body))
	return withSession(req, s)
}

// TestRPCHandlerSerializesPerSession is the regression guard for the
// blank-pane bug: a session owns exactly one IMAP connection, and that
// connection carries selected-folder state. Two RPC batches running at
// once against it interleave their SELECTs, so whichever batch selected
// last wins and every other batch reads back a folder it did not ask
// for ("could not read mailbox state"). The SPA fires ~11 calls on a
// cold load, so on a real page load most of them failed. Batches for
// one session must therefore run one at a time.
func TestRPCHandlerSerializesPerSession(t *testing.T) {
	var probe concurrencyProbe
	h := rpcHandler(probeDispatcher(&probe))
	sess := newTestSession()

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, holdRequest(sess))
			if rr.Code != nethttp.StatusOK {
				t.Errorf("status = %d, want 200", rr.Code)
			}
		}()
	}
	wg.Wait()

	if peak := probe.peak.Load(); peak != 1 {
		t.Fatalf("peak concurrent handlers for one session = %d, want 1", peak)
	}
}

// TestRPCHandlerDoesNotSerializeAcrossSessions keeps the gate scoped to
// a single session. Serialising every session behind one lock would
// turn one slow IMAP round trip into a server-wide stall.
func TestRPCHandlerDoesNotSerializeAcrossSessions(t *testing.T) {
	var probe concurrencyProbe
	h := rpcHandler(probeDispatcher(&probe))

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, holdRequest(newTestSession()))
		}()
	}
	wg.Wait()

	if peak := probe.peak.Load(); peak < 2 {
		t.Fatalf("peak concurrent handlers across sessions = %d, want >= 2", peak)
	}
}

// TestRPCHandlerServesUnauthenticatedRequests covers the pre-login
// path: Session/login arrives with no session in context, so there is
// no id to gate on and the request must still be served.
func TestRPCHandlerServesUnauthenticatedRequests(t *testing.T) {
	var probe concurrencyProbe
	h := rpcHandler(probeDispatcher(&probe))
	body := `{"using":["urn:phpanel:webmail:core"],"method_calls":[["Test/hold",{},"0"]]}`

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(nethttp.MethodPost, "/api/rpc", strings.NewReader(body)))

	if rr.Code != nethttp.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
}

// TestSessionGateReleasesEntries proves the gate does not leak a mutex
// per session id. Every acquire must be matched by a release that drops
// the map entry, or a long-lived server accumulates one entry per login
// forever.
func TestSessionGateReleasesEntries(t *testing.T) {
	var g sessionGate
	for range 50 {
		release, ok := g.acquire(context.Background(), newTestSession().ID)
		if !ok {
			t.Fatal("acquire unexpectedly canceled")
		}
		release()
	}
	if n := g.size(); n != 0 {
		t.Fatalf("gate retained %d entries after release, want 0", n)
	}
}

// TestSessionGateKeepsEntryForQueuedWaiter covers the reference-count
// handoff: releasing the holder must not delete the map entry while a waiter
// is queued on the same turnstile.
func TestSessionGateKeepsEntryForQueuedWaiter(t *testing.T) {
	var g sessionGate
	sessionID := newTestSession().ID
	releaseFirst, ok := g.acquire(context.Background(), sessionID)
	if !ok {
		t.Fatal("first acquire unexpectedly canceled")
	}

	secondAcquired := make(chan func(), 1)
	go func() {
		release, acquired := g.acquire(context.Background(), sessionID)
		if acquired {
			secondAcquired <- release
		}
	}()
	entry := waitForGateRefs(t, &g, sessionID, 2)
	select {
	case <-secondAcquired:
		t.Fatal("second acquire completed before first release")
	default:
	}

	releaseFirst()
	releaseSecond := <-secondAcquired
	waitForGateRefs(t, &g, sessionID, 1)
	g.mu.Lock()
	mapped := g.entries[sessionID]
	g.mu.Unlock()
	if mapped != entry {
		t.Fatal("holder release replaced the entry while its waiter was queued")
	}

	releaseSecond()
	if n := g.size(); n != 0 {
		t.Fatalf("gate retained %d entries after waiter release, want 0", n)
	}
}

func waitForGateRefs(t *testing.T, g *sessionGate, sessionID uuid.UUID, want int) *gateEntry {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		g.mu.Lock()
		entry := g.entries[sessionID]
		refs := 0
		if entry != nil {
			refs = entry.refs
		}
		g.mu.Unlock()
		if refs == want {
			return entry
		}
		if time.Now().After(deadline) {
			t.Fatalf("gate refs = %d, want %d", refs, want)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestRPCHandlerStopsWaitingWhenRequestIsCanceled prevents disconnected
// clients from accumulating forever behind a slow IMAP call. Cancellation
// must remove the waiter without dispatching its batch.
func TestRPCHandlerStopsWaitingWhenRequestIsCanceled(t *testing.T) {
	d := quietDispatcher()
	firstEntered := make(chan struct{})
	unblockFirst := make(chan struct{})
	var calls atomic.Int32
	d.Register("Test/hold", func(_ context.Context, _ json.RawMessage) (any, error) {
		if calls.Add(1) == 1 {
			close(firstEntered)
			<-unblockFirst
		}
		return map[string]any{"ok": true}, nil
	})
	h := rpcHandler(d)
	sess := newTestSession()

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		h.ServeHTTP(httptest.NewRecorder(), holdRequest(sess))
	}()
	<-firstEntered

	second := holdRequest(sess)
	ctx, cancel := context.WithCancel(second.Context())
	second = second.WithContext(ctx)
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		h.ServeHTTP(httptest.NewRecorder(), second)
	}()
	cancel()

	select {
	case <-secondDone:
		if got := calls.Load(); got != 1 {
			t.Errorf("dispatcher calls after cancel = %d, want 1", got)
		}
	case <-time.After(time.Second):
		t.Error("canceled request remained blocked on the session gate")
	}
	close(unblockFirst)
	<-firstDone
	<-secondDone
}

type blockingResponseWriter struct {
	header       nethttp.Header
	writeStarted chan struct{}
	unblockWrite chan struct{}
}

func (w *blockingResponseWriter) Header() nethttp.Header { return w.header }

func (w *blockingResponseWriter) WriteHeader(int) {}

func (w *blockingResponseWriter) Write(p []byte) (int, error) {
	close(w.writeStarted)
	<-w.unblockWrite
	return len(p), nil
}

// TestRPCHandlerReleasesGateBeforeWritingResponse keeps slow clients from
// holding the IMAP turnstile after Dispatch has finished. Response encoding
// and socket writes do not touch connection state and must happen outside the
// critical section.
func TestRPCHandlerReleasesGateBeforeWritingResponse(t *testing.T) {
	d := quietDispatcher()
	secondDispatched := make(chan struct{})
	var calls atomic.Int32
	d.Register("Test/hold", func(_ context.Context, _ json.RawMessage) (any, error) {
		if calls.Add(1) == 2 {
			close(secondDispatched)
		}
		return map[string]any{"ok": true}, nil
	})
	h := rpcHandler(d)
	sess := newTestSession()

	w := &blockingResponseWriter{
		header:       make(nethttp.Header),
		writeStarted: make(chan struct{}),
		unblockWrite: make(chan struct{}),
	}
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		h.ServeHTTP(w, holdRequest(sess))
	}()
	<-w.writeStarted

	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		h.ServeHTTP(httptest.NewRecorder(), holdRequest(sess))
	}()

	select {
	case <-secondDispatched:
	case <-time.After(time.Second):
		t.Error("response write kept the session gate locked after dispatch")
	}
	close(w.unblockWrite)
	<-firstDone
	<-secondDone
}
