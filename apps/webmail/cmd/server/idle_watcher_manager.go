// Lifecycle for the IMAP IDLE watchers behind the SSE live-refresh path.
//
// A watcher owns a second IMAP connection per (session, mailbox) pair, so it
// must exist exactly while something is listening. The manager refcounts them
// against SSE subscribers: the first subscriber starts a watcher, the last one
// stops it, and a session with no open tab costs nothing. That is what makes a
// dedicated connection affordable.
//
// The refcount + single-key turnstile mirrors MailclientPool.GetOrDial, which
// solves the same shape of problem for the pooled RPC connection.

package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

const (
	// defaultIdleWatcherLinger keeps a watcher alive briefly after its last
	// subscriber leaves. The SPA rotates its stream token about every two
	// minutes, closing one stream and opening the next after an RPC round
	// trip; without the grace period every rotation would cost an IMAP login
	// and drop whatever was delivered inside the gap.
	defaultIdleWatcherLinger = 30 * time.Second
	// defaultIdleWatcherRetryMin and Max bound reconnect attempts. A watcher
	// that cannot dial must not spin against the mail server.
	defaultIdleWatcherRetryMin = 2 * time.Second
	defaultIdleWatcherRetryMax = 2 * time.Minute
	// defaultIdleWatcherHealthyFor is how long a connection has to survive
	// before the backoff resets. Without it a server that accepts IDLE and
	// drops it immediately would be retried at full speed forever.
	defaultIdleWatcherHealthyFor  = time.Minute
	defaultIdleWatcherDialTimeout = 15 * time.Second
)

var (
	// errNilIdleWatcher guards against a dialer that reports success without a
	// watcher; supervising a nil one would silently stop live refresh.
	errNilIdleWatcher = errors.New("webmail: idle dialer returned no watcher")
	// errIdleWatcherCredentialsRejected lets supervisors waiting behind another
	// folder's failed login stop without submitting the rejected password again.
	errIdleWatcherCredentialsRejected = errors.New("webmail: idle watcher credentials rejected")
)

// idleWatcher is the surface the manager supervises. *mailclient.IdleWatcher
// is the production implementation; the interface keeps the lifecycle
// testable without a live IMAP server.
type idleWatcher interface {
	// Done closes when the watcher's connection is gone.
	Done() <-chan struct{}
	Close() error
}

var _ idleWatcher = (*mailclient.IdleWatcher)(nil)

// idleWatcherDialer opens one watcher publishing into broker. Production
// resolves the session's stored IMAP credentials and dials a second
// connection; the manager only supervises the result.
type idleWatcherDialer func(ctx context.Context, sessionID uuid.UUID, folder string, broker *mailclient.IdleBroker) (idleWatcher, error)

// idleWatcherConfig tunes the manager. Zero values take the defaults above,
// except Linger, where zero means "stop as soon as the last subscriber
// leaves"; production passes defaultIdleWatcherLinger explicitly.
type idleWatcherConfig struct {
	Linger      time.Duration
	RetryMin    time.Duration
	RetryMax    time.Duration
	HealthyFor  time.Duration
	DialTimeout time.Duration
	Logger      *slog.Logger
}

func (c idleWatcherConfig) withDefaults() idleWatcherConfig {
	if c.RetryMin <= 0 {
		c.RetryMin = defaultIdleWatcherRetryMin
	}
	if c.RetryMax < c.RetryMin {
		c.RetryMax = max(defaultIdleWatcherRetryMax, c.RetryMin)
	}
	if c.HealthyFor <= 0 {
		c.HealthyFor = defaultIdleWatcherHealthyFor
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = defaultIdleWatcherDialTimeout
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	return c
}

// idleWatcherKey identifies one watched mailbox. The broker pointer pins the
// pooled connection's generation: a re-dialled session gets a fresh broker,
// and a watcher still publishing into the old one is heard by nobody.
type idleWatcherKey struct {
	sessionID uuid.UUID
	folder    string
	broker    *mailclient.IdleBroker
}

type idleCredentialKey struct {
	sessionID uuid.UUID
	broker    *mailclient.IdleBroker
}

type idleCredentialDial struct {
	done chan struct{}
}

type idleWatcherEntry struct {
	refs     int
	cancel   context.CancelFunc
	linger   *time.Timer
	terminal bool
}

// idleWatcherManager starts and stops watchers on demand.
type idleWatcherManager struct {
	base context.Context
	dial idleWatcherDialer
	cfg  idleWatcherConfig

	mu          sync.Mutex
	supervisors sync.WaitGroup
	closed      bool
	closeDone   chan struct{} // set by the first Close, closed when it finishes
	entries     map[idleWatcherKey]*idleWatcherEntry
	rejected    map[idleCredentialKey]struct{}
	dialing     map[idleCredentialKey]*idleCredentialDial
}

// newIdleWatcherManager returns a manager whose watchers all end when base is
// cancelled or Close returns.
func newIdleWatcherManager(base context.Context, dial idleWatcherDialer, cfg idleWatcherConfig) *idleWatcherManager {
	return &idleWatcherManager{
		base:     base,
		dial:     dial,
		cfg:      cfg.withDefaults(),
		entries:  map[idleWatcherKey]*idleWatcherEntry{},
		rejected: map[idleCredentialKey]struct{}{},
		dialing:  map[idleCredentialKey]*idleCredentialDial{},
	}
}

// Acquire registers one subscriber for the (session, folder) pair and returns
// its release func. The first subscriber starts a watcher; the returned func
// is safe to call more than once and releases exactly one reference.
func (m *idleWatcherManager) Acquire(sessionID uuid.UUID, folder string, broker *mailclient.IdleBroker) func() {
	if m == nil || m.dial == nil || sessionID == uuid.Nil || folder == "" || broker == nil {
		return func() {}
	}
	key := idleWatcherKey{sessionID: sessionID, folder: folder, broker: broker}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return func() {}
	}
	if _, rejected := m.rejected[key.credentials()]; rejected {
		m.mu.Unlock()
		return func() {}
	}
	entry, ok := m.entries[key]
	if !ok {
		ctx, cancel := context.WithCancel(m.base)
		entry = &idleWatcherEntry{cancel: cancel}
		m.entries[key] = entry
		m.supervisors.Add(1)
		go func() {
			defer m.supervisors.Done()
			m.supervise(ctx, key, entry)
		}()
	}
	entry.refs++
	if entry.linger != nil {
		entry.linger.Stop()
		entry.linger = nil
	}
	m.mu.Unlock()

	return sync.OnceFunc(func() { m.release(key, entry) })
}

func (m *idleWatcherManager) release(key idleWatcherKey, entry *idleWatcherEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries[key] != entry {
		// The watcher already stopped on its own (broker closed, credentials
		// rejected, shutdown). Nothing left to release.
		return
	}
	entry.refs--
	if entry.refs > 0 {
		return
	}
	if entry.terminal {
		// A rejected credential cannot change while this pooled client and
		// broker generation remain live. Keep the failure cached so a later
		// stream cannot repeat the login and lock the mailbox account.
		return
	}
	if m.cfg.Linger <= 0 {
		m.stopLocked(key, entry)
		return
	}
	entry.linger = time.AfterFunc(m.cfg.Linger, func() { m.expire(key, entry) })
}

func (m *idleWatcherManager) expire(key idleWatcherKey, entry *idleWatcherEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries[key] != entry || entry.refs > 0 {
		return
	}
	m.stopLocked(key, entry)
}

// stopLocked detaches the entry and cancels its supervisor. The supervisor
// closes the watcher; Close waits for all supervisors after releasing the
// mutex.
func (m *idleWatcherManager) stopLocked(key idleWatcherKey, entry *idleWatcherEntry) {
	delete(m.entries, key)
	if entry.linger != nil {
		entry.linger.Stop()
		entry.linger = nil
	}
	entry.cancel()
}

// Close stops every watcher and waits for their connections to go, ignoring
// the linger window. Call it during shutdown, after the SSE server has ended
// its streams. Safe to call more than once and concurrently: every caller
// returns only after the teardown has finished.
func (m *idleWatcherManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closeDone != nil {
		done := m.closeDone
		m.mu.Unlock()
		<-done
		return
	}
	m.closeDone = make(chan struct{})
	m.closed = true
	for key, entry := range m.entries {
		m.stopLocked(key, entry)
	}
	m.mu.Unlock()
	m.supervisors.Wait()
	m.mu.Lock()
	clear(m.rejected)
	m.mu.Unlock()
	close(m.closeDone)
}

func (m *idleWatcherManager) size() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.entries)
}

// supervise owns one watcher for the lifetime of its entry: dial, wait for the
// connection to end, reconnect with bounded backoff, and stop for good when
// the credentials are rejected or the pooled client goes away.
func (m *idleWatcherManager) supervise(ctx context.Context, key idleWatcherKey, entry *idleWatcherEntry) {
	defer m.forget(key, entry)

	// The pooled client owns the broker. Once it closes -- logout, session
	// pruning, shutdown -- nothing downstream can hear this watcher again, so
	// a subscription of our own is how we notice.
	brokerEvents, unsubscribe := key.broker.Subscribe(1)
	defer unsubscribe()

	log := m.cfg.Logger.With("session_id", key.sessionID, "folder", key.folder)
	backoff := m.cfg.RetryMin
	for {
		if m.stopping(ctx, key, brokerEvents) {
			return
		}
		startedAt := time.Now()
		watcher, err := m.dialWatcher(ctx, key)
		switch {
		case err == nil:
		case errors.Is(err, errIdleWatcherCredentialsRejected):
			if !m.markTerminal(key, entry) {
				return
			}
			m.awaitTerminalEnd(ctx, brokerEvents)
			return
		case mailclient.IsAuthenticationError(err):
			// Retrying a rejected password can lock the mailbox account, and
			// the stored credential only changes at the next login.
			log.Warn("webmail: idle watcher credentials rejected; not retrying", "error", err)
			if !m.markTerminal(key, entry) {
				return
			}
			m.awaitTerminalEnd(ctx, brokerEvents)
			return
		default:
			log.Warn("webmail: idle watcher dial failed", "error", err, "retry_in", backoff)
			if !m.wait(ctx, brokerEvents, backoff) {
				return
			}
			backoff = m.nextBackoff(backoff)
			continue
		}

		if !m.awaitWatcherEnd(ctx, watcher, brokerEvents) {
			m.closeWatcher(log, watcher)
			return
		}
		m.closeWatcher(log, watcher)
		if time.Since(startedAt) >= m.cfg.HealthyFor {
			backoff = m.cfg.RetryMin
		}
		log.Info("webmail: idle watcher connection ended; reconnecting", "retry_in", backoff)
		if !m.wait(ctx, brokerEvents, backoff) {
			return
		}
		backoff = m.nextBackoff(backoff)
	}
}

func (m *idleWatcherManager) markTerminal(key idleWatcherKey, entry *idleWatcherEntry) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries[key] != entry {
		return false
	}
	m.rejected[key.credentials()] = struct{}{}
	entry.terminal = true
	if entry.linger != nil {
		entry.linger.Stop()
		entry.linger = nil
	}
	return true
}

func (m *idleWatcherManager) awaitTerminalEnd(ctx context.Context, brokerEvents <-chan mailclient.IdleEvent) {
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-brokerEvents:
			if !ok {
				return
			}
		}
	}
}

func (m *idleWatcherManager) closeWatcher(log *slog.Logger, watcher idleWatcher) {
	if err := watcher.Close(); err != nil {
		log.Warn("webmail: idle watcher close failed", "error", err)
	}
}

// stopping reports whether the supervisor should give up before dialling: the
// manager stopped, or the pooled client took its broker with it. Checking
// before the dial keeps a logged-out session from costing one more IMAP login.
func (m *idleWatcherManager) stopping(ctx context.Context, key idleWatcherKey, brokerEvents <-chan mailclient.IdleEvent) bool {
	for {
		m.mu.Lock()
		_, rejected := m.rejected[key.credentials()]
		m.mu.Unlock()
		if rejected {
			return true
		}
		select {
		case <-ctx.Done():
			return true
		case _, ok := <-brokerEvents:
			if !ok {
				return true
			}
			// A queued event of our own. Drain it and look again.
		default:
			return false
		}
	}
}

func (k idleWatcherKey) credentials() idleCredentialKey {
	return idleCredentialKey{sessionID: k.sessionID, broker: k.broker}
}

func (m *idleWatcherManager) dialWatcher(ctx context.Context, key idleWatcherKey) (idleWatcher, error) {
	credentialKey := key.credentials()
	attempt, err := m.beginCredentialDial(ctx, credentialKey)
	if err != nil {
		return nil, err
	}
	dialCtx, cancel := context.WithTimeout(ctx, m.cfg.DialTimeout)
	defer cancel()
	watcher, err := m.dial(dialCtx, key.sessionID, key.folder, key.broker)
	m.finishCredentialDial(credentialKey, attempt, mailclient.IsAuthenticationError(err))
	if err != nil {
		return nil, err
	}
	if watcher == nil {
		return nil, errNilIdleWatcher
	}
	return watcher, nil
}

// beginCredentialDial serializes watcher logins that reveal the same stored
// credential. Different mailboxes still need separate IMAP connections, but a
// rejected password must be cached before another one can submit it.
func (m *idleWatcherManager) beginCredentialDial(ctx context.Context, key idleCredentialKey) (*idleCredentialDial, error) {
	for {
		m.mu.Lock()
		if _, rejected := m.rejected[key]; rejected {
			m.mu.Unlock()
			return nil, errIdleWatcherCredentialsRejected
		}
		if m.closed {
			m.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return nil, context.Canceled
		}
		if attempt := m.dialing[key]; attempt != nil {
			done := attempt.done
			m.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
				continue
			}
		}
		attempt := &idleCredentialDial{done: make(chan struct{})}
		m.dialing[key] = attempt
		m.mu.Unlock()
		return attempt, nil
	}
}

func (m *idleWatcherManager) finishCredentialDial(key idleCredentialKey, attempt *idleCredentialDial, rejected bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rejected && m.hasCredentialEntryLocked(key) {
		m.rejected[key] = struct{}{}
	}
	if m.dialing[key] == attempt {
		delete(m.dialing, key)
		close(attempt.done)
	}
}

func (m *idleWatcherManager) hasCredentialEntryLocked(credentials idleCredentialKey) bool {
	for key := range m.entries {
		if key.credentials() == credentials {
			return true
		}
	}
	return false
}

// awaitWatcherEnd blocks until the watcher's connection ends. It reports
// whether the manager should dial a replacement; false means stop for good.
func (m *idleWatcherManager) awaitWatcherEnd(ctx context.Context, watcher idleWatcher, brokerEvents <-chan mailclient.IdleEvent) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-watcher.Done():
			return true
		case _, ok := <-brokerEvents:
			if !ok {
				return false
			}
			// Our own published events come back here. Draining them keeps
			// the broker's drop counter honest.
		}
	}
}

// wait sleeps for d, cutting the wait short when the manager stops or the
// pooled client goes away. It reports whether the caller should carry on.
func (m *idleWatcherManager) wait(ctx context.Context, brokerEvents <-chan mailclient.IdleEvent, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case _, ok := <-brokerEvents:
			if !ok {
				return false
			}
		}
	}
}

func (m *idleWatcherManager) nextBackoff(current time.Duration) time.Duration {
	next := current * 2
	if next > m.cfg.RetryMax {
		return m.cfg.RetryMax
	}
	return next
}

// forget drops the entry if it is still the live one for its key, so a
// watcher that stopped on its own does not block a later Acquire.
func (m *idleWatcherManager) forget(key idleWatcherKey, entry *idleWatcherEntry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.entries[key] != entry {
		return
	}
	delete(m.entries, key)
	if entry.terminal {
		delete(m.rejected, key.credentials())
	}
	if entry.linger != nil {
		entry.linger.Stop()
		entry.linger = nil
	}
	entry.cancel()
}
