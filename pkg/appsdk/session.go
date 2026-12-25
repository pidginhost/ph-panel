package appsdk

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	// DefaultTTL is the sliding idle timeout: each access extends a session by
	// this much. DefaultMaxLifetime is the absolute ceiling from creation, which
	// access can never push past.
	DefaultTTL         = 1 * time.Hour
	DefaultMaxLifetime = 12 * time.Hour
	cleanupInterval    = 5 * time.Minute
)

// Closeable is an optional interface adapters may implement for cleanup.
type Closeable interface {
	Close() error
}

// Session holds an adapter and its metadata for a single user session. The
// effective and absolute deadlines stay private so callers cannot extend the
// lifetime, and expires is protected because callers may inspect it while the
// store renews the session.
type Session[T any] struct {
	ID       string
	Adapter  T
	PanelURL string
	Created  time.Time

	mu               sync.RWMutex
	absoluteDeadline time.Time
	expires          time.Time
	csrfToken        string
	accountID        string
	panelPreferences map[string]any
	// appPrefs is the app's own preference slice. Keeping it on the session
	// means logout and expiry drop it with everything else.
	appPrefs *appPreferences
	// The owning Store's mutex protects adapter lifecycle state.
	active  int
	retired bool
	closed  bool
}

// ExpiresAt reports the effective deadline: the earlier of the sliding idle
// deadline and the absolute lifetime cap.
func (s *Session[T]) ExpiresAt() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.expires
}

func (s *Session[T]) absoluteExpiresAt() time.Time {
	return s.absoluteDeadline
}

// Expired reports whether the session has passed its effective deadline.
func (s *Session[T]) Expired() bool {
	return s.expiredAt(time.Now())
}

func (s *Session[T]) expiredAt(now time.Time) bool {
	return !now.Before(s.ExpiresAt())
}

func (s *Session[T]) renew(now time.Time, ttl time.Duration) {
	deadline := now.Add(ttl)
	if s.absoluteDeadline.Before(deadline) {
		deadline = s.absoluteDeadline
	}

	s.mu.Lock()
	if deadline.After(s.expires) {
		s.expires = deadline
	}
	s.mu.Unlock()
}

// Store is a thread-safe, generic, in-memory session store.
type Store[T any] struct {
	mu          sync.Mutex
	sessions    map[string]*Session[T]
	ttl         time.Duration
	maxLifetime time.Duration
	now         func() time.Time
	done        chan struct{}
}

// NewStore creates a new session store and starts the background cleanup goroutine.
func NewStore[T any]() *Store[T] {
	return newStoreWithLimits[T](DefaultTTL, DefaultMaxLifetime)
}

// newStoreWithLimits builds a store with explicit sliding and absolute limits.
// Exposed to tests; callers use NewStore.
func newStoreWithLimits[T any](ttl, maxLifetime time.Duration) *Store[T] {
	return newStoreWithClock[T](ttl, maxLifetime, time.Now)
}

func newStoreWithClock[T any](ttl, maxLifetime time.Duration, now func() time.Time) *Store[T] {
	s := &Store[T]{
		sessions:    make(map[string]*Session[T]),
		ttl:         ttl,
		maxLifetime: maxLifetime,
		now:         now,
		done:        make(chan struct{}),
	}
	go s.cleanup()
	return s
}

// Create stores a new session with the given adapter and returns its ID.
func (s *Store[T]) Create(adapter T) string {
	return s.CreateWithPanelURL(adapter, "")
}

// CreateWithPanelURL stores a new session and records the panel URL that
// launched it, so the app's "Back to Panel" link returns to the panel's
// configured account origin rather than a single static per-node config value.
func (s *Store[T]) CreateWithPanelURL(adapter T, panelURL string) string {
	return s.CreateWithPanelURLAndCSRF(adapter, panelURL, "")
}

func (s *Store[T]) CreateWithPanelURLAndCSRF(adapter T, panelURL, csrfToken string) string {
	return s.createWithSessionMetadata(adapter, panelURL, csrfToken, "", nil)
}

func (s *Store[T]) createWithSessionMetadata(adapter T, panelURL, csrfToken, accountID string, preferences map[string]any) string {
	id := uuid.New().String()
	now := s.now()
	expires := now.Add(s.ttl)
	absolute := now.Add(s.maxLifetime)
	if absolute.Before(expires) {
		expires = absolute
	}
	sess := &Session[T]{
		ID:               id,
		Adapter:          adapter,
		PanelURL:         panelURL,
		Created:          now,
		absoluteDeadline: absolute,
		expires:          expires,
		csrfToken:        csrfToken,
		accountID:        accountID,
		panelPreferences: clonePreferences(preferences),
		appPrefs:         &appPreferences{},
	}
	s.mu.Lock()
	s.sessions[id] = sess
	s.mu.Unlock()
	slog.Info("session created", "session_fp", redactID(id))
	return id
}

func clonePreferences(preferences map[string]any) map[string]any {
	cloned := make(map[string]any, len(preferences))
	for key, value := range preferences {
		cloned[key] = value
	}
	return cloned
}

// Get returns session metadata for the given ID, or nil if not found or
// expired. Callers that use the adapter must use Acquire instead. Accessing a
// valid session extends its sliding deadline, bounded by the absolute lifetime
// cap. Lookup, expiry, renewal, and deletion are one store transaction.
func (s *Store[T]) Get(id string) *Session[T] {
	return s.lookup(id, false)
}

// Acquire returns a valid session and a release function. Callers that use the
// adapter must defer release so expiry or removal cannot close it mid-operation.
func (s *Store[T]) Acquire(id string) (*Session[T], func()) {
	sess := s.lookup(id, true)
	if sess == nil {
		return nil, nil
	}
	var once sync.Once
	return sess, func() {
		once.Do(func() { s.release(sess) })
	}
}

func (s *Store[T]) lookup(id string, acquire bool) *Session[T] {
	s.mu.Lock()
	now := s.now()
	sess, ok := s.sessions[id]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	if sess.expiredAt(now) {
		delete(s.sessions, id)
		closeNow := s.retireLocked(sess)
		s.mu.Unlock()
		if closeNow {
			closeAdapter(sess.Adapter)
		}
		// #nosec G706 -- redactID hashes the attacker-controlled lookup key before structured logging.
		slog.Info("session expired", "session_fp", redactID(id))
		return nil
	}
	sess.renew(now, s.ttl)
	if acquire {
		sess.active++
	}
	s.mu.Unlock()
	return sess
}

func (s *Store[T]) release(sess *Session[T]) {
	s.mu.Lock()
	sess.active--
	closeNow := sess.retired && sess.active == 0 && !sess.closed
	if closeNow {
		sess.closed = true
	}
	s.mu.Unlock()
	if closeNow {
		closeAdapter(sess.Adapter)
	}
}

func (s *Store[T]) retireLocked(sess *Session[T]) bool {
	sess.retired = true
	if sess.active != 0 || sess.closed {
		return false
	}
	sess.closed = true
	return true
}

// Remove deletes a session and closes its adapter if it implements Closeable.
func (s *Store[T]) Remove(id string) { s.remove(id) }

func (s *Store[T]) remove(id string) {
	s.mu.Lock()
	sess, ok := s.sessions[id]
	closeNow := false
	if ok {
		delete(s.sessions, id)
		closeNow = s.retireLocked(sess)
	}
	s.mu.Unlock()
	if ok {
		if closeNow {
			closeAdapter(sess.Adapter)
		}
		// #nosec G706 -- redactID hashes the attacker-controlled lookup key before structured logging.
		slog.Info("session removed", "session_fp", redactID(id))
	}
}

// Close stops the cleanup goroutine and closes all sessions.
func (s *Store[T]) Close() {
	close(s.done)
	s.mu.Lock()
	sessions := s.sessions
	s.sessions = make(map[string]*Session[T])
	var toClose []*Session[T]
	for _, sess := range sessions {
		if s.retireLocked(sess) {
			toClose = append(toClose, sess)
		}
	}
	s.mu.Unlock()
	for id := range sessions {
		slog.Info("session closed on shutdown", "session_fp", redactID(id))
	}
	for _, sess := range toClose {
		closeAdapter(sess.Adapter)
	}
}

func (s *Store[T]) cleanup() {
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			s.sweep()
		}
	}
}

func (s *Store[T]) sweep() {
	s.mu.Lock()
	now := s.now()
	var expired []*Session[T]
	var toClose []*Session[T]
	for id, sess := range s.sessions {
		if sess.expiredAt(now) {
			expired = append(expired, sess)
			delete(s.sessions, id)
			if s.retireLocked(sess) {
				toClose = append(toClose, sess)
			}
		}
	}
	s.mu.Unlock()
	for _, sess := range expired {
		slog.Info("session expired", "session_fp", redactID(sess.ID))
	}
	for _, sess := range toClose {
		closeAdapter(sess.Adapter)
	}
}

func closeAdapter[T any](a T) {
	if c, ok := any(a).(Closeable); ok {
		if err := c.Close(); err != nil {
			slog.Warn("error closing adapter", "error", err)
		}
	}
}

// redactID returns a short, stable, non-reversible fingerprint of a session id
// for logs. Session ids are bearer credentials, so the raw value must never be
// written to logs; the fingerprint lets operators correlate log lines without
// exposing the credential.
func redactID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return "sha256:" + hex.EncodeToString(sum[:8])
}
