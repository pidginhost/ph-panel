package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

type fakeIdleWatcher struct {
	done      chan struct{}
	closed    chan struct{}
	closeGate <-chan struct{}
	closeOnce sync.Once
}

func newFakeIdleWatcher() *fakeIdleWatcher {
	return &fakeIdleWatcher{done: make(chan struct{}), closed: make(chan struct{})}
}

func (w *fakeIdleWatcher) Done() <-chan struct{} { return w.done }

func (w *fakeIdleWatcher) Close() error {
	w.closeOnce.Do(func() {
		close(w.closed)
		if w.closeGate != nil {
			<-w.closeGate
		}
	})
	return nil
}

func (w *fakeIdleWatcher) die() { close(w.done) }

type dialCall struct {
	sessionID uuid.UUID
	folder    string
	watcher   *fakeIdleWatcher
}

// recordingDialer hands out watchers and reports every call. errs is consumed
// one entry per call; a nil entry (or a drained slice) dials successfully.
type recordingDialer struct {
	calls chan dialCall
	mu    sync.Mutex
	errs  []error
}

func (d *recordingDialer) dial(_ context.Context, sessionID uuid.UUID, folder string, _ *mailclient.IdleBroker) (idleWatcher, error) {
	d.mu.Lock()
	var err error
	if len(d.errs) > 0 {
		err, d.errs = d.errs[0], d.errs[1:]
	}
	d.mu.Unlock()
	if err != nil {
		d.calls <- dialCall{sessionID: sessionID, folder: folder}
		return nil, err
	}
	w := newFakeIdleWatcher()
	d.calls <- dialCall{sessionID: sessionID, folder: folder, watcher: w}
	return w, nil
}

func newRecordingDialer(errs ...error) *recordingDialer {
	return &recordingDialer{calls: make(chan dialCall, 8), errs: errs}
}

func (d *recordingDialer) next(t *testing.T, what string) dialCall {
	t.Helper()
	select {
	case c := <-d.calls:
		return c
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		return dialCall{}
	}
}

// expectNoDial checks currently runnable work inside a synctest bubble.
// Callers checking timer-driven retries must advance virtual time first.
func (d *recordingDialer) expectNoDial(t *testing.T) {
	t.Helper()
	synctest.Wait()
	select {
	case c := <-d.calls:
		t.Fatalf("unexpected dial for folder %q", c.folder)
	default:
	}
}

func waitClosed(t *testing.T, w *fakeIdleWatcher, what string) {
	t.Helper()
	select {
	case <-w.closed:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitEmpty(t *testing.T, m *idleWatcherManager) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m.size() == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("manager still tracks %d watcher(s)", m.size())
}

func waitManagerSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitAuthenticationRejected(t *testing.T, m *idleWatcherManager, sessionID uuid.UUID, broker *mailclient.IdleBroker) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	key := idleCredentialKey{sessionID: sessionID, broker: broker}
	for time.Now().Before(deadline) {
		m.mu.Lock()
		_, rejected := m.rejected[key]
		m.mu.Unlock()
		if rejected {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("manager did not cache the authentication rejection")
}

func testManager(t *testing.T, dial idleWatcherDialer, cfg idleWatcherConfig) *idleWatcherManager {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	m := newIdleWatcherManager(ctx, dial, cfg)
	t.Cleanup(func() {
		m.Close()
		cancel()
	})
	return m
}

// TestIdleWatcherManagerSharesOneWatcherPerKey is the reason the manager
// refcounts at all: several browser tabs share one session, and one IDLE
// connection per tab would multiply IMAP connections for no gain.
func TestIdleWatcherManagerSharesOneWatcherPerKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dialer := newRecordingDialer()
		m := testManager(t, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
		broker := mailclient.NewIdleBroker()
		sessionID := uuid.New()

		releaseFirst := m.Acquire(sessionID, "INBOX", broker)
		releaseSecond := m.Acquire(sessionID, "INBOX", broker)

		call := dialer.next(t, "the first dial")
		if call.folder != "INBOX" || call.sessionID != sessionID {
			t.Fatalf("dialed %q for session %s, want INBOX for %s", call.folder, call.sessionID, sessionID)
		}
		dialer.expectNoDial(t)

		releaseFirst()
		synctest.Wait()
		select {
		case <-call.watcher.closed:
			t.Fatal("watcher closed while a subscriber was still holding it")
		default:
		}

		releaseSecond()
		waitClosed(t, call.watcher, "the watcher to stop with its last subscriber")
		waitEmpty(t, m)
	})
}

// TestIdleWatcherManagerWatchesEachFolderSeparately keeps two mailboxes of the
// same session from sharing one watcher: IDLE reports the selected folder only.
func TestIdleWatcherManagerWatchesEachFolderSeparately(t *testing.T) {
	dialer := newRecordingDialer()
	m := testManager(t, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
	broker := mailclient.NewIdleBroker()
	sessionID := uuid.New()

	defer m.Acquire(sessionID, "INBOX", broker)()
	defer m.Acquire(sessionID, "Archive", broker)()

	folders := map[string]bool{}
	folders[dialer.next(t, "the first dial").folder] = true
	folders[dialer.next(t, "the second dial").folder] = true
	if !folders["INBOX"] || !folders["Archive"] {
		t.Fatalf("dialed folders %v, want INBOX and Archive", folders)
	}
}

// TestIdleWatcherManagerLingersForStreamRotation covers the SPA's ~2 minute
// stream-token rotation: it closes one stream and opens the next after an RPC
// round trip. Tearing the IMAP connection down in that gap would cost a login
// every rotation and lose the deliveries landing inside it.
func TestIdleWatcherManagerLingersForStreamRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dialer := newRecordingDialer()
		m := testManager(t, dialer.dial, idleWatcherConfig{
			Linger:   2 * time.Second,
			RetryMin: 10 * time.Millisecond,
		})
		broker := mailclient.NewIdleBroker()
		sessionID := uuid.New()

		release := m.Acquire(sessionID, "INBOX", broker)
		call := dialer.next(t, "the first dial")

		release()
		time.Sleep(m.cfg.Linger / 2)
		dialer.expectNoDial(t)
		select {
		case <-call.watcher.closed:
			t.Fatal("watcher closed inside the linger window")
		default:
		}
		reacquire := m.Acquire(sessionID, "INBOX", broker)
		defer reacquire()

		time.Sleep(m.cfg.Linger)
		dialer.expectNoDial(t)
		select {
		case <-call.watcher.closed:
			t.Fatal("watcher closed after a subscriber renewed the hold")
		default:
		}
	})
}

// TestIdleWatcherManagerStopsAfterLinger pins the other half: a session whose
// last tab closed must not keep an IMAP connection open indefinitely.
func TestIdleWatcherManagerStopsAfterLinger(t *testing.T) {
	dialer := newRecordingDialer()
	m := testManager(t, dialer.dial, idleWatcherConfig{
		Linger:   20 * time.Millisecond,
		RetryMin: 10 * time.Millisecond,
	})
	broker := mailclient.NewIdleBroker()

	release := m.Acquire(uuid.New(), "INBOX", broker)
	call := dialer.next(t, "the first dial")
	release()

	waitClosed(t, call.watcher, "the watcher to stop after the linger window")
	waitEmpty(t, m)
}

// TestIdleWatcherManagerReconnectsAfterConnectionLoss covers a dropped IMAP
// connection: without a reconnect the stream stays open and silent, which is
// indistinguishable from an empty mailbox.
func TestIdleWatcherManagerReconnectsAfterConnectionLoss(t *testing.T) {
	dialer := newRecordingDialer()
	m := testManager(t, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
	broker := mailclient.NewIdleBroker()

	defer m.Acquire(uuid.New(), "INBOX", broker)()
	first := dialer.next(t, "the first dial")

	first.watcher.die()

	second := dialer.next(t, "the reconnect")
	if second.watcher == nil {
		t.Fatal("reconnect did not produce a watcher")
	}
	waitClosed(t, first.watcher, "the dead watcher to be closed")
}

// TestIdleWatcherManagerRetriesTransientDialFailure keeps a mail server that
// is briefly unreachable from disabling live refresh until the next reload.
func TestIdleWatcherManagerRetriesTransientDialFailure(t *testing.T) {
	dialer := newRecordingDialer(errors.New("dial tcp: connection refused"))
	m := testManager(t, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
	broker := mailclient.NewIdleBroker()

	defer m.Acquire(uuid.New(), "INBOX", broker)()

	if call := dialer.next(t, "the failed dial"); call.watcher != nil {
		t.Fatal("first dial should have failed")
	}
	if call := dialer.next(t, "the retry"); call.watcher == nil {
		t.Fatal("retry did not produce a watcher")
	}
}

// TestIdleWatcherManagerSuppressesAuthenticationRetries pins the one failure
// that must remain cached for the pooled client's lifetime: repeated
// bad-password logins can lock the mailbox account, and its stored credential
// cannot change until the pool replaces the client and broker.
func TestIdleWatcherManagerSuppressesAuthenticationRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		authErr := &imap.Error{Code: imap.ResponseCodeAuthenticationFailed, Text: "authentication failed"}
		dialer := newRecordingDialer(authErr, authErr, authErr)
		m := testManager(t, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
		broker := mailclient.NewIdleBroker()
		sessionID := uuid.New()

		release := m.Acquire(sessionID, "INBOX", broker)
		dialer.next(t, "the rejected dial")
		waitAuthenticationRejected(t, m, sessionID, broker)
		reacquire := m.Acquire(sessionID, "Archive", broker)
		time.Sleep(2 * m.cfg.RetryMax)
		dialer.expectNoDial(t)
		reacquire()
		release()

		if m.size() == 0 {
			t.Fatal("authentication failure was forgotten while its broker remained live")
		}
		broker.Close()
		waitEmpty(t, m)
	})
}

// TestIdleWatcherManagerSerializesAuthenticationAttemptsPerCredential keeps
// two mailbox supervisors from submitting the same bad password concurrently.
// The first rejection must be cached before another folder can start login, or
// opening multiple tabs can consume several lockout attempts at once.
func TestIdleWatcherManagerSerializesAuthenticationAttemptsPerCredential(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		authErr := &imap.Error{Code: imap.ResponseCodeAuthenticationFailed, Text: "authentication failed"}
		dialStarted := make(chan string, 2)
		releaseDial := make(chan struct{})
		stopDial := sync.OnceFunc(func() { close(releaseDial) })
		defer stopDial()
		dial := func(_ context.Context, _ uuid.UUID, folder string, _ *mailclient.IdleBroker) (idleWatcher, error) {
			dialStarted <- folder
			<-releaseDial
			return nil, authErr
		}
		m := testManager(t, dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
		broker := mailclient.NewIdleBroker()
		sessionID := uuid.New()

		releaseFirst := m.Acquire(sessionID, "INBOX", broker)
		defer releaseFirst()
		releaseSecond := m.Acquire(sessionID, "Archive", broker)
		defer releaseSecond()

		select {
		case <-dialStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("neither authentication attempt started")
		}
		// Both supervisors are now blocked: the first inside its login, the
		// second either behind it or, if serialization broke, in a login of
		// its own that has already reported itself.
		synctest.Wait()
		select {
		case folder := <-dialStarted:
			t.Fatalf("second authentication attempt for %q started before the first completed", folder)
		default:
		}

		stopDial()
		waitAuthenticationRejected(t, m, sessionID, broker)
		time.Sleep(2 * m.cfg.RetryMax)
		synctest.Wait()
		select {
		case folder := <-dialStarted:
			t.Fatalf("authentication rejection did not suppress login for %q", folder)
		default:
		}

		broker.Close()
		waitEmpty(t, m)
	})
}

// TestIdleWatcherManagerConcurrentCloseWaitsForTeardown keeps every Close
// caller behind the same barrier. Returning from a second Close while the
// first is still closing a watcher lets shutdown continue with a live socket.
func TestIdleWatcherManagerConcurrentCloseWaitsForTeardown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dialer := newRecordingDialer()
		m := newIdleWatcherManager(context.Background(), dialer.dial, idleWatcherConfig{})
		defer m.Close()

		release := m.Acquire(uuid.New(), "INBOX", mailclient.NewIdleBroker())
		defer release()
		call := dialer.next(t, "the watcher dial")
		closeGate := make(chan struct{})
		unblockClose := sync.OnceFunc(func() { close(closeGate) })
		defer unblockClose()
		call.watcher.closeGate = closeGate

		firstDone := make(chan struct{})
		go func() {
			m.Close()
			close(firstDone)
		}()
		waitClosed(t, call.watcher, "the first Close to start watcher teardown")

		secondDone := make(chan struct{})
		go func() {
			m.Close()
			close(secondDone)
		}()
		synctest.Wait()
		select {
		case <-secondDone:
			t.Fatal("concurrent Close returned before watcher teardown finished")
		default:
		}

		unblockClose()
		waitManagerSignal(t, firstDone, "the first Close")
		waitManagerSignal(t, secondDone, "the concurrent Close")
	})
}

// TestIdleWatcherManagerCloseWaitsForDetachedTeardown covers a last-release
// race with shutdown. A zero linger detaches the entry before its supervisor
// closes the socket, but Close must still wait for that in-flight teardown.
func TestIdleWatcherManagerCloseWaitsForDetachedTeardown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dialer := newRecordingDialer()
		m := newIdleWatcherManager(context.Background(), dialer.dial, idleWatcherConfig{})
		defer m.Close()

		release := m.Acquire(uuid.New(), "INBOX", mailclient.NewIdleBroker())
		call := dialer.next(t, "the watcher dial")
		closeGate := make(chan struct{})
		unblockClose := sync.OnceFunc(func() { close(closeGate) })
		defer unblockClose()
		call.watcher.closeGate = closeGate
		release()
		waitClosed(t, call.watcher, "last release to start watcher teardown")

		closeDone := make(chan struct{})
		go func() {
			m.Close()
			close(closeDone)
		}()
		synctest.Wait()
		select {
		case <-closeDone:
			t.Fatal("Close returned while detached watcher teardown was running")
		default:
		}

		unblockClose()
		waitManagerSignal(t, closeDone, "Close to wait for detached teardown")
	})
}

// TestIdleWatcherManagerStopsWhenPooledClientGoes covers logout, session
// pruning and pool eviction: they close the pooled client's broker, so nothing
// can hear this watcher again and its connection is pure waste.
func TestIdleWatcherManagerStopsWhenPooledClientGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dialer := newRecordingDialer()
		m := testManager(t, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
		broker := mailclient.NewIdleBroker()

		release := m.Acquire(uuid.New(), "INBOX", broker)
		defer release()
		call := dialer.next(t, "the first dial")

		broker.Close()

		waitClosed(t, call.watcher, "the watcher to stop with its broker")
		waitEmpty(t, m)
		dialer.expectNoDial(t)
	})
}

// TestIdleWatcherManagerCloseStopsWatchers pins graceful shutdown: Close must
// not wait out the linger window, and it must not return before the IMAP
// connections are gone.
func TestIdleWatcherManagerCloseStopsWatchers(t *testing.T) {
	dialer := newRecordingDialer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := newIdleWatcherManager(ctx, dialer.dial, idleWatcherConfig{
		Linger:   time.Hour,
		RetryMin: 10 * time.Millisecond,
	})
	broker := mailclient.NewIdleBroker()
	sessionID := uuid.New()

	release := m.Acquire(sessionID, "INBOX", broker)
	held := m.Acquire(sessionID, "Archive", broker)
	defer held()
	first := dialer.next(t, "the first dial")
	second := dialer.next(t, "the second dial")
	release() // parked in the linger window

	m.Close()

	select {
	case <-first.watcher.closed:
	default:
		t.Fatal("Close returned before the lingering watcher stopped")
	}
	select {
	case <-second.watcher.closed:
	default:
		t.Fatal("Close returned before the active watcher stopped")
	}
	if m.size() != 0 {
		t.Fatalf("manager still tracks %d watcher(s) after Close", m.size())
	}
}

// TestIdleWatcherManagerIgnoresIncompleteKeys keeps a caller that could not
// resolve a folder from starting a watcher on an empty mailbox name.
func TestIdleWatcherManagerIgnoresIncompleteKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dialer := newRecordingDialer()
		m := testManager(t, dialer.dial, idleWatcherConfig{RetryMin: 10 * time.Millisecond})
		broker := mailclient.NewIdleBroker()

		m.Acquire(uuid.New(), "", broker)()
		m.Acquire(uuid.Nil, "INBOX", broker)()
		m.Acquire(uuid.New(), "INBOX", nil)()

		dialer.expectNoDial(t)
		if m.size() != 0 {
			t.Fatalf("manager tracks %d watcher(s) for incomplete keys", m.size())
		}
	})
}

// TestIdleWatcherSatisfiedByMailclient pins the production type against the
// surface the manager supervises.
func TestIdleWatcherSatisfiedByMailclient(t *testing.T) {
	var _ idleWatcher = (*mailclient.IdleWatcher)(nil)
}
