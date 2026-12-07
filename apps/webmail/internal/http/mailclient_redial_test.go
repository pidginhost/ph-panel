package http

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// stubSessions is the WithRevealedPassword surface the provider needs.
type stubSessions struct {
	sess              session.Session
	pw                []byte
	err               error
	reveals           atomic.Int32
	logouts           atomic.Int32
	logoutErr         error
	requireLiveLogout bool
	logoutCompleted   atomic.Bool
}

func (s *stubSessions) WithRevealedPassword(_ context.Context, _ uuid.UUID, fn func(session.Session, []byte) error) error {
	s.reveals.Add(1)
	if s.err != nil {
		return s.err
	}
	return fn(s.sess, s.pw)
}

func (s *stubSessions) Logout(ctx context.Context, _ uuid.UUID) error {
	s.logouts.Add(1)
	if s.requireLiveLogout {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	s.logoutCompleted.Store(true)
	return s.logoutErr
}

// TestMailclientPoolGetOrDialSingleFlights is the guard against closing a
// connection another request is using. Put closes whatever it replaces, so
// N concurrent cache misses dialling N clients would leave N-1 of them
// closed out from under their callers. One dial per session, one client.
func TestMailclientPoolGetOrDialSingleFlights(t *testing.T) {
	pool := NewMailclientPool()
	id := uuid.New()
	var dials atomic.Int32
	dial := func(context.Context) (*mailclient.MailClient, error) {
		dials.Add(1)
		return &mailclient.MailClient{}, nil
	}

	var wg sync.WaitGroup
	got := make([]*mailclient.MailClient, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mc, err := pool.GetOrDial(context.Background(), id, dial)
			if err != nil {
				t.Errorf("GetOrDial: %v", err)
				return
			}
			got[i] = mc
		}()
	}
	wg.Wait()

	if n := dials.Load(); n != 1 {
		t.Fatalf("dials = %d, want 1", n)
	}
	for i, mc := range got {
		if mc == nil {
			t.Fatalf("caller %d got no client", i)
		}
		if mc != got[0] {
			t.Fatalf("caller %d got a different client than caller 0", i)
		}
	}
}

// TestMailclientPoolGetOrDialReusesCachedClient keeps the hot path free of
// credential decryption: a session that already has a connection must never
// dial again.
func TestMailclientPoolGetOrDialReusesCachedClient(t *testing.T) {
	pool := NewMailclientPool()
	id := uuid.New()
	existing := &mailclient.MailClient{}
	pool.Put(id, existing)

	mc, err := pool.GetOrDial(context.Background(), id, func(context.Context) (*mailclient.MailClient, error) {
		t.Fatal("dialled despite a cached client")
		return nil, nil
	})
	if err != nil {
		t.Fatalf("GetOrDial: %v", err)
	}
	if mc != existing {
		t.Fatal("GetOrDial returned a different client than the cached one")
	}
}

// TestMailclientPoolGetOrDialDropsEntriesOnFailure stops a failing dial from
// leaking a lock entry per attempt.
func TestMailclientPoolGetOrDialDropsEntriesOnFailure(t *testing.T) {
	pool := NewMailclientPool()
	wantErr := errors.New("imap down")
	for range 20 {
		if _, err := pool.GetOrDial(context.Background(), uuid.New(), func(context.Context) (*mailclient.MailClient, error) {
			return nil, wantErr
		}); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	}
	if n := pool.dialSize(); n != 0 {
		t.Fatalf("pool retained %d dial entries, want 0", n)
	}
}

func TestMailclientPoolGetOrDialSharesDialFailure(t *testing.T) {
	pool := NewMailclientPool()
	id := uuid.New()
	wantErr := errors.New("imap down")
	started := make(chan struct{})
	release := make(chan struct{})
	var dials atomic.Int32
	dial := func(context.Context) (*mailclient.MailClient, error) {
		if dials.Add(1) == 1 {
			close(started)
		}
		<-release
		return nil, wantErr
	}

	const callers = 8
	errs := make(chan error, callers)
	go func() {
		_, err := pool.GetOrDial(context.Background(), id, dial)
		errs <- err
	}()
	<-started
	for range callers - 1 {
		go func() {
			_, err := pool.GetOrDial(context.Background(), id, dial)
			errs <- err
		}()
	}
	// Give every waiter time to join the in-flight call. The assertion is
	// still deterministic: a late caller sees the failure backoff instead.
	time.Sleep(20 * time.Millisecond)
	close(release)
	for range callers {
		if err := <-errs; !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("dials = %d, want 1", n)
	}
}

func TestMailclientPoolGetOrDialWaiterHonorsContext(t *testing.T) {
	pool := NewMailclientPool()
	id := uuid.New()
	started := make(chan struct{})
	release := make(chan struct{})
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = pool.GetOrDial(context.Background(), id, func(context.Context) (*mailclient.MailClient, error) {
			close(started)
			<-release
			return &mailclient.MailClient{}, nil
		})
	}()
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	waiterDone := make(chan error, 1)
	go func() {
		_, err := pool.GetOrDial(ctx, id, func(context.Context) (*mailclient.MailClient, error) {
			t.Error("waiter started a second dial")
			return nil, nil
		})
		waiterDone <- err
	}()

	select {
	case err := <-waiterDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context deadline", err)
		}
	case <-time.After(200 * time.Millisecond):
		close(release)
		<-leaderDone
		t.Fatal("waiter ignored its context while a dial was in flight")
	}
	close(release)
	<-leaderDone
}

func TestMailclientPoolGetOrDialLiveWaiterRetriesAfterLeaderCancellation(t *testing.T) {
	pool := NewMailclientPool()
	id := uuid.New()
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	firstStarted := make(chan struct{})
	var dials atomic.Int32
	dial := func(ctx context.Context) (*mailclient.MailClient, error) {
		if dials.Add(1) == 1 {
			close(firstStarted)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &mailclient.MailClient{}, nil
	}
	leaderDone := make(chan error, 1)
	go func() {
		_, err := pool.GetOrDial(leaderCtx, id, dial)
		leaderDone <- err
	}()
	<-firstStarted

	waiterDone := make(chan error, 1)
	go func() {
		_, err := pool.GetOrDial(context.Background(), id, dial)
		waiterDone <- err
	}()
	cancelLeader()
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader error = %v, want context canceled", err)
	}
	if err := <-waiterDone; err != nil {
		t.Fatalf("live waiter inherited leader cancellation: %v", err)
	}
	if n := dials.Load(); n != 2 {
		t.Fatalf("dials = %d, want canceled dial plus one retry", n)
	}
}

func TestMailclientPoolGetOrDialDoesNotRestoreDroppedSession(t *testing.T) {
	pool := NewMailclientPool()
	id := uuid.New()
	started := make(chan struct{})
	release := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		_, err := pool.GetOrDial(context.Background(), id, func(context.Context) (*mailclient.MailClient, error) {
			close(started)
			<-release
			return &mailclient.MailClient{}, nil
		})
		result <- err
	}()
	<-started
	pool.Drop(id)
	close(release)

	if err := <-result; !errors.Is(err, ErrNoMailclient) {
		t.Fatalf("err = %v, want ErrNoMailclient", err)
	}
	if _, ok := pool.Lookup(id); ok {
		t.Fatal("completed dial restored a client after Drop")
	}
}

func TestMailclientPoolGetOrDialKeepsConcurrentPutClient(t *testing.T) {
	pool := NewMailclientPool()
	id := uuid.New()
	started := make(chan struct{})
	release := make(chan struct{})
	redundant := &mailclient.MailClient{}
	redundantIdle, _ := redundant.Idle().Subscribe(1)
	result := make(chan *mailclient.MailClient, 1)
	go func() {
		mc, _ := pool.GetOrDial(context.Background(), id, func(context.Context) (*mailclient.MailClient, error) {
			close(started)
			<-release
			return redundant, nil
		})
		result <- mc
	}()
	<-started

	loginClient := &mailclient.MailClient{}
	loginIdle, _ := loginClient.Idle().Subscribe(1)
	pool.Put(id, loginClient)
	close(release)
	if got := <-result; got != loginClient {
		t.Fatal("GetOrDial replaced the client installed by concurrent Put")
	}
	select {
	case _, ok := <-redundantIdle:
		if ok {
			t.Fatal("unexpected redundant-client idle event")
		}
	case <-time.After(time.Second):
		t.Fatal("redundant dial was not closed")
	}
	select {
	case _, ok := <-loginIdle:
		if !ok {
			t.Fatal("concurrent Put client was closed")
		}
	default:
	}
	pool.CloseAll()
}

func TestMailclientPoolGetOrDialBacksOffAfterFailure(t *testing.T) {
	pool := NewMailclientPool()
	id := uuid.New()
	wantErr := errors.New("imap unavailable")
	var dials atomic.Int32
	dial := func(context.Context) (*mailclient.MailClient, error) {
		dials.Add(1)
		return nil, wantErr
	}

	for range 3 {
		if _, err := pool.GetOrDial(context.Background(), id, dial); !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("dials = %d, want 1 during retry backoff", n)
	}
}

func TestMailclientPoolGetOrDialClosesClientReturnedWithError(t *testing.T) {
	pool := NewMailclientPool()
	mc := &mailclient.MailClient{}
	idle, _ := mc.Idle().Subscribe(1)
	wantErr := errors.New("dial setup failed")

	if _, err := pool.GetOrDial(context.Background(), uuid.New(), func(context.Context) (*mailclient.MailClient, error) {
		return mc, wantErr
	}); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	select {
	case _, ok := <-idle:
		if ok {
			t.Fatal("unexpected idle event")
		}
	case <-time.After(time.Second):
		t.Fatal("client returned with a dial error was not closed")
	}
}

// TestContextMailclientProviderRedialsAfterRestart is the regression guard
// for the stranded-session bug. The pool is in-memory and populated only at
// login, so a webmail restart left every valid session with no IMAP
// connection: Session/me kept working while every mail call failed with
// "could not list mailboxes", and because that is a 500 and not a 401 the
// SPA never redirected to login. It stayed broken until the user signed out
// and back in.
func TestContextMailclientProviderRedialsAfterRestart(t *testing.T) {
	pool := NewMailclientPool()
	dialled := &mailclient.MailClient{}
	sessions := &stubSessions{
		sess: session.Session{OwnerEmail: "alice@example.com"},
		pw:   []byte("imap-secret"),
	}
	var gotEmail string
	provider := NewContextMailclientProvider(pool)
	provider.Sessions = sessions
	provider.DialClient = func(ctx context.Context, email string, passwordSource mailclient.PasswordSource) (*mailclient.MailClient, error) {
		gotEmail = email
		if err := passwordSource(ctx, func(password string) error {
			if password != "imap-secret" {
				t.Fatalf("password = %q, want revealed session password", password)
			}
			return nil
		}); err != nil {
			return nil, err
		}
		return dialled, nil
	}

	sess := newTestSession()
	ctx := context.WithValue(context.Background(), ctxSession, sess)

	mc, err := provider.Get(ctx)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if mc != dialled {
		t.Fatal("Get did not return the re-dialled client")
	}
	if gotEmail != "alice@example.com" {
		t.Fatalf("dialled for %q, want the session owner", gotEmail)
	}
	if cached, ok := pool.Lookup(sess.ID); !ok || cached != dialled {
		t.Fatal("re-dialled client was not cached for the session")
	}

	// Second call must be served from the pool, not another decrypt.
	if _, err := provider.Get(ctx); err != nil {
		t.Fatalf("second Get: %v", err)
	}
	if n := sessions.reveals.Load(); n != 1 {
		t.Fatalf("password reveals = %d, want 1", n)
	}
}

// TestContextMailclientProviderWithoutRedialWiring keeps the old behaviour
// when no session source is configured, so a deployment that has not wired
// re-dial still fails closed rather than panicking.
func TestContextMailclientProviderWithoutRedialWiring(t *testing.T) {
	provider := NewContextMailclientProvider(NewMailclientPool())
	ctx := context.WithValue(context.Background(), ctxSession, newTestSession())

	if _, err := provider.Get(ctx); !errors.Is(err, ErrNoMailclient) {
		t.Fatalf("err = %v, want ErrNoMailclient", err)
	}
}

// TestContextMailclientProviderSurfacesRedialFailure covers an expired
// mailbox password or a down IMAP server: the caller must see the dial
// error, and nothing may be cached.
func TestContextMailclientProviderSurfacesRedialFailure(t *testing.T) {
	pool := NewMailclientPool()
	wantErr := errors.New("imap auth rejected")
	provider := NewContextMailclientProvider(pool)
	provider.Sessions = &stubSessions{sess: session.Session{OwnerEmail: "a@b.c"}, pw: []byte("x")}
	provider.DialClient = func(context.Context, string, mailclient.PasswordSource) (*mailclient.MailClient, error) {
		return nil, wantErr
	}

	sess := newTestSession()
	ctx := context.WithValue(context.Background(), ctxSession, sess)

	if _, err := provider.Get(ctx); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if _, ok := pool.Lookup(sess.ID); ok {
		t.Fatal("a failed dial cached a client")
	}
}

func TestContextMailclientProviderInvalidatesStalePasswordSession(t *testing.T) {
	pool := NewMailclientPool()
	sessions := &stubSessions{
		sess: session.Session{OwnerEmail: "alice@example.com"},
		pw:   []byte("stale"),
	}
	provider := NewContextMailclientProvider(pool)
	provider.Sessions = sessions
	provider.DialClient = func(context.Context, string, mailclient.PasswordSource) (*mailclient.MailClient, error) {
		return nil, fmt.Errorf("imap login: %w", &imap.Error{
			Type: imap.StatusResponseTypeNo,
			Code: imap.ResponseCodeAuthenticationFailed,
			Text: "credentials rejected",
		})
	}

	sess := newTestSession()
	ctx := context.WithValue(context.Background(), ctxSession, sess)
	if _, err := provider.Get(ctx); err == nil {
		t.Fatal("Get succeeded with a stale password")
	}
	if n := sessions.logouts.Load(); n != 1 {
		t.Fatalf("session invalidations = %d, want 1", n)
	}
}

func TestContextMailclientProviderInvalidatesAfterRequestCancellation(t *testing.T) {
	pool := NewMailclientPool()
	sessions := &stubSessions{
		sess:              session.Session{OwnerEmail: "alice@example.com"},
		pw:                []byte("stale"),
		requireLiveLogout: true,
	}
	provider := NewContextMailclientProvider(pool)
	provider.Sessions = sessions
	started := make(chan struct{})
	provider.DialClient = func(ctx context.Context, _ string, _ mailclient.PasswordSource) (*mailclient.MailClient, error) {
		close(started)
		<-ctx.Done()
		return nil, &imap.Error{
			Type: imap.StatusResponseTypeNo,
			Code: imap.ResponseCodeAuthenticationFailed,
			Text: "credentials rejected",
		}
	}

	requestCtx, cancel := context.WithCancel(context.Background())
	ctx := context.WithValue(requestCtx, ctxSession, newTestSession())
	done := make(chan error, 1)
	go func() {
		_, err := provider.Get(ctx)
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; err == nil {
		t.Fatal("Get succeeded with a stale password")
	}
	if !sessions.logoutCompleted.Load() {
		t.Fatal("request cancellation prevented stale-session invalidation")
	}
}

func TestContextMailclientProviderDoesNotRepeatAuthWhenInvalidationFails(t *testing.T) {
	pool := NewMailclientPool()
	sessions := &stubSessions{
		sess:      session.Session{OwnerEmail: "alice@example.com"},
		pw:        []byte("stale"),
		logoutErr: errors.New("session store unavailable"),
	}
	provider := NewContextMailclientProvider(pool)
	provider.Sessions = sessions
	var dials atomic.Int32
	provider.DialClient = func(context.Context, string, mailclient.PasswordSource) (*mailclient.MailClient, error) {
		dials.Add(1)
		return nil, &imap.Error{
			Type: imap.StatusResponseTypeNo,
			Code: imap.ResponseCodeAuthenticationFailed,
			Text: "credentials rejected",
		}
	}

	ctx := context.WithValue(context.Background(), ctxSession, newTestSession())
	for range 2 {
		if _, err := provider.Get(ctx); err == nil {
			t.Fatal("Get succeeded with a stale password")
		}
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("authentication dials = %d, want 1", n)
	}
}

// TestContextMailclientProviderWatchesRedialedClient keeps a recovered
// connection wired up the same way a freshly logged-in one is.
//
// Session/login attaches a per-connection IDLE subscription
// (pushBridge.Watch) to the client it dials. A connection rebuilt by
// GetOrDial skipped that, so anything attaching watchers at login silently
// did not apply to recovered sessions.
//
// This is not sufficient for the SPA's live refresh: nothing in production
// calls mailclient.IdleBroker.Publish, so the broker never emits and no
// mailbox_changed event is produced for any session, recovered or not.
// Verified on the live deployment -- delivery confirmed in the mail log, SSE
// stream open with readyState 1, zero events.
func TestContextMailclientProviderWatchesRedialedClient(t *testing.T) {
	pool := NewMailclientPool()
	dialed := &mailclient.MailClient{}
	provider := NewContextMailclientProvider(pool)
	provider.Sessions = &stubSessions{
		sess: session.Session{OwnerEmail: "alice@example.com"},
		pw:   []byte("imap-secret"),
	}
	provider.DialClient = func(_ context.Context, _ string, _ mailclient.PasswordSource) (*mailclient.MailClient, error) {
		return dialed, nil
	}
	var (
		watched   *mailclient.MailClient
		watchedID uuid.UUID
		watches   atomic.Int32
	)
	provider.OnRedial = func(_ context.Context, mc *mailclient.MailClient, accountID uuid.UUID) {
		watches.Add(1)
		watched = mc
		watchedID = accountID
	}

	sess := newTestSession()
	sess.OwnerEmail = "alice@example.com"
	ctx := context.WithValue(context.Background(), ctxSession, sess)

	if _, err := provider.Get(ctx); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if watched != dialed {
		t.Fatal("re-dialled client was not handed to the idle watcher")
	}
	if watchedID != sess.EmailAccountID {
		t.Fatalf("watched account = %v, want %v", watchedID, sess.EmailAccountID)
	}

	// A cache hit must not start a second watcher for the same client.
	if _, err := provider.Get(ctx); err != nil {
		t.Fatalf("second Get: %v", err)
	}
	if n := watches.Load(); n != 1 {
		t.Fatalf("watcher starts = %d, want 1", n)
	}
}
