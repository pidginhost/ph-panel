package methods

import (
	"crypto/sha256"
	"net"
	"strings"
	"sync"
	"time"
)

// loginAttemptsBeforeLockout and loginLockoutWindow are the password
// throttle thresholds shared by Session/login and the CalDAV/CardDAV
// Basic-auth surfaces. They apply to each client network and to each
// target account independently: a counter that reaches five failures,
// each within a minute of the previous one, locks for one minute. The
// values stay in this package rather than the session package so the
// limiter is a transport-layer concern the domain service does not
// have to know about.
const (
	loginAttemptsBeforeLockout = 5
	loginLockoutWindow         = time.Minute
)

// knownSourceTTL and maxKnownSourcesPerAccount shape the smart account
// lockout. A client network that signed in to an account within
// knownSourceTTL is exempt from that account's lockout, so strangers
// failing against a mailbox cannot lock its owner out; the network still
// has its own per-network limit. Each account remembers at most
// maxKnownSourcesPerAccount networks, dropping the least recent first.
const (
	knownSourceTTL            = 30 * 24 * time.Hour
	maxKnownSourcesPerAccount = 16
)

// LoginVerifyTimeout bounds one password check against IMAP, covering
// the TCP/TLS dial and the LOGIN command. It also bounds how long a
// reserved limiter slot can stay in flight.
const LoginVerifyTimeout = 15 * time.Second

// ipv6ClientPrefix groups IPv6 clients by /64: a single subscriber is
// normally routed a whole /64 and can pick any address inside it, so a
// per-address counter would give an attacker 2^64 fresh counters.
const ipv6ClientPrefix = 64

var ipv6ClientMask = net.CIDRMask(ipv6ClientPrefix, 8*net.IPv6len)

// RateLimiter throttles password attempts for Session/login and the DAV
// Basic-auth middleware. Every attempt is counted against two keys: the
// client network (the IPv4 address, or the IPv6 /64) and the target
// account. Either key reaching loginAttemptsBeforeLockout failures arms
// a loginLockoutWindow lockout for that key. The account lockout does
// not apply to a client network that signed in to that account within
// knownSourceTTL.
//
// Implementations must be safe for concurrent use.
type RateLimiter interface {
	// Reserve atomically claims an attempt slot for ip and account. It
	// counts attempts still in flight as well as recorded failures, so
	// a burst of concurrent requests cannot all pass a check made before
	// any of them has failed. ok=false means the caller must refuse the
	// request without testing the password. The caller must settle the
	// returned attempt.
	Reserve(ip net.IP, account string) (attempt LoginAttempt, ok bool)
	// Allow reports whether neither key is locked out. It is only a
	// preliminary check; callers must Reserve before testing a password,
	// including against the credential cache.
	Allow(ip net.IP, account string) bool
	// RecordSuccess clears the failures ip recorded against account for
	// an already authenticated caller. It does not authorize testing a
	// supplied password without a reservation. Failures against other
	// accounts, or from other clients, are kept.
	RecordSuccess(ip net.IP, account string)
}

// LoginAttempt is one reserved slot. The first call to Fail, Succeed,
// or Release settles it and later calls are no-ops, so callers can
// defer Release as a backstop.
type LoginAttempt interface {
	// Fail records a credential rejection against both keys.
	Fail()
	// Succeed frees the slot, clears the failures the same client
	// recorded against the same account, and marks the client network
	// as known for that account.
	Succeed()
	// Release frees the slot without counting it, for attempts that
	// ended on a backend error rather than a password verdict.
	Release()
}

// MemoryRateLimiter is the in-process RateLimiter the production wiring
// shares between Session/login, CalDAV, and CardDAV.
type MemoryRateLimiter struct {
	mu       sync.Mutex
	clients  map[string]*loginBucket
	accounts map[string]*loginBucket
	// known maps an account key to the client keys that signed in to it
	// successfully, with the time of their latest success.
	known           map[string]map[string]time.Time
	maxFailures     int
	lockoutDuration time.Duration
	now             func() time.Time
	lastSweep       time.Time
}

// loginBucket is the counter for one client network or one account.
// failures is split by the other key (accounts inside a client bucket,
// clients inside an account bucket) so a success can clear exactly the
// failures of its own client and account pair.
type loginBucket struct {
	failures    map[string]int
	total       int
	inflight    int
	until       time.Time
	lastFailure time.Time
}

// NewMemoryRateLimiter constructs a limiter with the standard webmail
// thresholds. Production code holds a single instance for the lifetime
// of the process so the counters are shared across all requests.
func NewMemoryRateLimiter() *MemoryRateLimiter {
	return &MemoryRateLimiter{
		clients:         make(map[string]*loginBucket),
		accounts:        make(map[string]*loginBucket),
		known:           make(map[string]map[string]time.Time),
		maxFailures:     loginAttemptsBeforeLockout,
		lockoutDuration: loginLockoutWindow,
		now:             time.Now,
	}
}

// Reserve implements RateLimiter. A nil ip or an empty account skips
// that key; callers validate both before reserving.
func (l *MemoryRateLimiter) Reserve(ip net.IP, account string) (LoginAttempt, bool) {
	ck, ak := clientKey(ip), accountKey(account)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweepLocked(now)
	cb := l.bucketLocked(l.clients, ck, now)
	ab := l.bucketLocked(l.accounts, ak, now)
	if !l.admits(cb, true, now) || (!l.knownLocked(ak, ck, now) && !l.admits(ab, true, now)) {
		return nil, false
	}
	if ck != "" {
		cb = ensureBucket(l.clients, ck, cb)
		cb.inflight++
	}
	if ak != "" {
		ab = ensureBucket(l.accounts, ak, ab)
		ab.inflight++
	}
	return &memoryAttempt{limiter: l, client: ck, account: ak}, true
}

// Allow implements RateLimiter.
func (l *MemoryRateLimiter) Allow(ip net.IP, account string) bool {
	ck, ak := clientKey(ip), accountKey(account)
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweepLocked(now)
	return l.admits(l.bucketLocked(l.clients, ck, now), false, now) &&
		(l.knownLocked(ak, ck, now) || l.admits(l.bucketLocked(l.accounts, ak, now), false, now))
}

// knownLocked reports whether client signed in to account within
// knownSourceTTL.
func (l *MemoryRateLimiter) knownLocked(account, client string, now time.Time) bool {
	if account == "" || client == "" {
		return false
	}
	at, ok := l.known[account][client]
	return ok && now.Sub(at) <= knownSourceTTL
}

// rememberLocked records a successful sign-in of client to account,
// evicting the account's least recent network past the cap.
func (l *MemoryRateLimiter) rememberLocked(account, client string, now time.Time) {
	if account == "" || client == "" {
		return
	}
	sources := l.known[account]
	if sources == nil {
		sources = make(map[string]time.Time)
		l.known[account] = sources
	}
	sources[client] = now
	if len(sources) <= maxKnownSourcesPerAccount {
		return
	}
	var oldest string
	for key, at := range sources {
		if oldest == "" || at.Before(sources[oldest]) {
			oldest = key
		}
	}
	delete(sources, oldest)
}

// RecordSuccess implements RateLimiter.
func (l *MemoryRateLimiter) RecordSuccess(ip net.IP, account string) {
	ck, ak := clientKey(ip), accountKey(account)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.clearPairLocked(ck, ak)
}

// bucketLocked returns the live bucket for key, first dropping state
// that can no longer affect a decision: an expired lockout, or
// under-threshold failures whose last entry is older than the window,
// so long-tail typos do not add up to a lockout hours later.
func (l *MemoryRateLimiter) bucketLocked(m map[string]*loginBucket, key string, now time.Time) *loginBucket {
	if key == "" {
		return nil
	}
	b, ok := m[key]
	if !ok {
		return nil
	}
	if l.idle(b, now) {
		b.failures = nil
		b.total = 0
		b.until = time.Time{}
		b.lastFailure = time.Time{}
		if b.inflight == 0 {
			delete(m, key)
			return nil
		}
	}
	return b
}

// idle reports whether b's recorded failures have lapsed.
func (l *MemoryRateLimiter) idle(b *loginBucket, now time.Time) bool {
	if !b.until.IsZero() {
		return now.After(b.until)
	}
	return !b.lastFailure.IsZero() && now.Sub(b.lastFailure) > l.lockoutDuration
}

// admits reports whether b leaves room for another attempt. A
// reservation also counts the attempts in flight: the invariant
// total+inflight <= maxFailures means a lockout can only arm once every
// outstanding attempt has settled.
func (l *MemoryRateLimiter) admits(b *loginBucket, reserving bool, now time.Time) bool {
	if b == nil {
		return true
	}
	if !b.until.IsZero() && !now.After(b.until) {
		return false
	}
	used := b.total
	if reserving {
		used += b.inflight
	}
	return used < l.maxFailures
}

// sweepLocked drops every lapsed bucket once per lockout window. Keys
// are attacker-chosen (client addresses, typed account names), so
// buckets that are never looked up again must not accumulate.
func (l *MemoryRateLimiter) sweepLocked(now time.Time) {
	if now.Sub(l.lastSweep) < l.lockoutDuration {
		return
	}
	l.lastSweep = now
	for _, m := range []map[string]*loginBucket{l.clients, l.accounts} {
		for key := range m {
			l.bucketLocked(m, key, now)
		}
	}
	for account, sources := range l.known {
		for client, at := range sources {
			if now.Sub(at) > knownSourceTTL {
				delete(sources, client)
			}
		}
		if len(sources) == 0 {
			delete(l.known, account)
		}
	}
}

func (l *MemoryRateLimiter) settle(client, account string, outcome attemptOutcome) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, side := range []struct {
		m          map[string]*loginBucket
		key, other string
	}{
		{l.clients, client, account},
		{l.accounts, account, client},
	} {
		if side.key == "" {
			continue
		}
		b, ok := side.m[side.key]
		if !ok {
			continue
		}
		b.inflight--
		if outcome != attemptFailed {
			continue
		}
		if l.idle(b, now) {
			b.failures = nil
			b.total = 0
			b.until = time.Time{}
		}
		if b.failures == nil {
			b.failures = make(map[string]int)
		}
		b.failures[side.other]++
		b.total++
		b.lastFailure = now
		if b.total >= l.maxFailures {
			b.until = now.Add(l.lockoutDuration)
		}
	}
	switch outcome {
	case attemptSucceeded:
		l.clearPairLocked(client, account)
		l.rememberLocked(account, client, now)
	case attemptReleased:
		l.dropIfEmptyLocked(l.clients, client)
		l.dropIfEmptyLocked(l.accounts, account)
	}
}

// clearPairLocked removes the failures client recorded against account
// from both buckets. A success never disarms a lockout that is already
// running: it only takes back its own pair's contribution.
func (l *MemoryRateLimiter) clearPairLocked(client, account string) {
	if client != "" {
		if b, ok := l.clients[client]; ok {
			b.total -= b.failures[account]
			delete(b.failures, account)
		}
		l.dropIfEmptyLocked(l.clients, client)
	}
	if account != "" {
		if b, ok := l.accounts[account]; ok {
			b.total -= b.failures[client]
			delete(b.failures, client)
		}
		l.dropIfEmptyLocked(l.accounts, account)
	}
}

func (l *MemoryRateLimiter) dropIfEmptyLocked(m map[string]*loginBucket, key string) {
	if key == "" {
		return
	}
	if b, ok := m[key]; ok && b.total == 0 && b.inflight == 0 && b.until.IsZero() {
		delete(m, key)
	}
}

func ensureBucket(m map[string]*loginBucket, key string, b *loginBucket) *loginBucket {
	if b != nil {
		return b
	}
	b = &loginBucket{}
	m[key] = b
	return b
}

type attemptOutcome int

const (
	attemptFailed attemptOutcome = iota
	attemptSucceeded
	attemptReleased
)

type memoryAttempt struct {
	limiter *MemoryRateLimiter
	client  string
	account string
	once    sync.Once
}

func (a *memoryAttempt) Fail()    { a.settle(attemptFailed) }
func (a *memoryAttempt) Succeed() { a.settle(attemptSucceeded) }
func (a *memoryAttempt) Release() { a.settle(attemptReleased) }

func (a *memoryAttempt) settle(outcome attemptOutcome) {
	a.once.Do(func() { a.limiter.settle(a.client, a.account, outcome) })
}

// clientKey maps ip to its counter key: the IPv4 address (IPv4-mapped
// IPv6 included), or the IPv6 /64. A nil or malformed ip yields "" so
// no shared "<nil>" counter can form across unrelated clients.
func clientKey(ip net.IP) string {
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	if len(ip) != net.IPv6len {
		return ""
	}
	return ip.Mask(ipv6ClientMask).String() + "/64"
}

// accountKey maps the typed login name to a fixed-size counter key. The
// name is attacker-controlled and unbounded, so only its digest is kept.
func accountKey(account string) string {
	normalized := strings.ToLower(strings.TrimSpace(account))
	if normalized == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(normalized))
	return string(sum[:])
}
