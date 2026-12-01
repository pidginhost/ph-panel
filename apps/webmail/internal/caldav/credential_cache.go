// Package caldav holds the CalDAV-specific HTTP plumbing: HTTP Basic
// auth bridge into webmail sessions, the credential verification cache,
// and the go-webdav backend wiring.
//
// The credential cache turns the cost of an IMAP dial-per-request into
// an O(1) HMAC lookup for repeat traffic from the same DAV client. It
// never stores plaintext passwords; the HMAC of the password is the
// only secret material that crosses into the cache.
package caldav

import (
	"container/list"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/hkdf"
)

// CredentialCacheCapacity caps the per-process entries in the cache so
// a malicious caller cannot turn the table into a memory bomb by
// guessing credentials.
const CredentialCacheCapacity = 1024

// CredentialIdleTTL is the per-entry idle window. After this much
// inactivity an entry is evicted on the next access; subsequent
// requests must re-dial IMAP.
const CredentialIdleTTL = 5 * time.Minute

// CredentialAbsoluteTTL is the hard upper bound on entry age. Even
// continuously active entries expire after this so a long-running DAV
// client must occasionally re-verify against IMAP.
const CredentialAbsoluteTTL = 30 * time.Minute

// hkdfInfo binds the cache HMAC key to its purpose so a key reuse
// elsewhere in webmail (cryptobox, session encryption) cannot collide
// with cache keys.
const hkdfInfo = "webmail-caldav-basic-cache-v1"

// CredentialEntry is the verified-state record the cache keeps for one
// (account, credential-hmac) pair. We never store the plaintext
// password.
type CredentialEntry struct {
	AccountID   uuid.UUID
	OwnerEmail  string
	VerifiedAt  time.Time
	LastUsedAt  time.Time
	AbsoluteEnd time.Time
}

// CredentialCache is a bounded LRU keyed by (account_id, credential
// HMAC). It also coordinates in-flight IMAP verifications so concurrent
// requests presenting one credential share a single check. All public
// methods are safe for concurrent use.
type CredentialCache struct {
	hmacKey  []byte
	capacity int
	idleTTL  time.Duration
	absTTL   time.Duration
	now      func() time.Time

	mu      sync.Mutex
	items   map[cacheKey]*list.Element
	lru     *list.List
	flights map[verifyKey]*verifyCall
}

type cacheKey struct {
	accountID uuid.UUID
	credHash  [32]byte
}

// verifyKey identifies one in-flight verification: one credential from
// one client address. Keying by client too means every request sharing
// a check would have received the same limiter verdict on its own.
type verifyKey struct {
	client string
	cred   cacheKey
}

// verifyCall is an in-flight verification. entry is written before done is
// closed and read only after, so the channel close orders the accesses.
type verifyCall struct {
	key   verifyKey
	done  chan struct{}
	entry CredentialEntry
}

type cacheNode struct {
	key   cacheKey
	entry CredentialEntry
}

// NewCredentialCache returns a CredentialCache derived from secret.
// secret must be the decoded ENCRYPTION_KEY bytes; HKDF derives the
// cache HMAC key with the purpose-specific info string so the
// keyspace does not collide with cryptobox or session encryption.
func NewCredentialCache(secret []byte) (*CredentialCache, error) {
	if len(secret) != 32 {
		return nil, errors.New("caldav: credential cache requires 32 secret bytes")
	}
	reader := hkdf.New(sha256.New, secret, nil, []byte(hkdfInfo))
	hmacKey := make([]byte, 32)
	if _, err := reader.Read(hmacKey); err != nil {
		return nil, err
	}
	return &CredentialCache{
		hmacKey:  hmacKey,
		capacity: CredentialCacheCapacity,
		idleTTL:  CredentialIdleTTL,
		absTTL:   CredentialAbsoluteTTL,
		now:      func() time.Time { return time.Now().UTC() },
		items:    make(map[cacheKey]*list.Element),
		lru:      list.New(),
		flights:  make(map[verifyKey]*verifyCall),
	}, nil
}

// SetClock overrides the time source. Tests use this to drive TTL
// expiry without sleeping.
func (c *CredentialCache) SetClock(now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

// Lookup returns the cached entry for a (accountID, password) pair, if
// the entry is still inside both TTLs. A miss returns (CredentialEntry{},
// false) and the caller must run the IMAP dial path.
func (c *CredentialCache) Lookup(accountID uuid.UUID, password string) (CredentialEntry, bool) {
	if accountID == uuid.Nil || password == "" {
		return CredentialEntry{}, false
	}
	key := c.key(accountID, password)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lookupLocked(key)
}

func (c *CredentialCache) lookupLocked(key cacheKey) (CredentialEntry, bool) {
	elem, ok := c.items[key]
	if !ok {
		return CredentialEntry{}, false
	}
	node := elem.Value.(*cacheNode)
	now := c.now()
	if !now.Before(node.entry.AbsoluteEnd) || now.Sub(node.entry.LastUsedAt) >= c.idleTTL {
		c.removeLocked(elem, key)
		return CredentialEntry{}, false
	}
	node.entry.LastUsedAt = now
	c.lru.MoveToFront(elem)
	return node.entry, true
}

// beginVerify shares one credential check per client. Only the leader
// reserves a limiter slot, then checks the cache or IMAP and publishes
// the result with finishVerify. Even cache lookups need a reservation:
// their hit/miss response can confirm an attacker's password guess.
func (c *CredentialCache) beginVerify(client string, accountID uuid.UUID, password string) (call *verifyCall, leader bool) {
	key := verifyKey{client: client, cred: c.key(accountID, password)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.flights[key]; ok {
		return existing, false
	}
	call = &verifyCall{key: key, done: make(chan struct{})}
	c.flights[key] = call
	return call, true
}

// finishVerify publishes the verdict of a check begun with beginVerify.
// Waiters consume the original entry without storing it again, which
// would resurrect an entry evicted while they were waiting.
func (c *CredentialCache) finishVerify(call *verifyCall, entry CredentialEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.flights[call.key] == call {
		delete(c.flights, call.key)
	}
	call.entry = entry
	close(call.done)
}

// Store inserts or refreshes a verified entry. Calling Store on an
// existing key extends the idle TTL but keeps the absolute TTL anchor.
func (c *CredentialCache) Store(accountID uuid.UUID, password, ownerEmail string) CredentialEntry {
	if accountID == uuid.Nil || password == "" {
		return CredentialEntry{}
	}
	key := c.key(accountID, password)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.storeLocked(key, ownerEmail)
}

func (c *CredentialCache) storeLocked(key cacheKey, ownerEmail string) CredentialEntry {
	now := c.now()
	if elem, ok := c.items[key]; ok {
		node := elem.Value.(*cacheNode)
		node.entry.OwnerEmail = ownerEmail
		node.entry.LastUsedAt = now
		c.lru.MoveToFront(elem)
		return node.entry
	}
	entry := CredentialEntry{
		AccountID:   key.accountID,
		OwnerEmail:  ownerEmail,
		VerifiedAt:  now,
		LastUsedAt:  now,
		AbsoluteEnd: now.Add(c.absTTL),
	}
	elem := c.lru.PushFront(&cacheNode{key: key, entry: entry})
	c.items[key] = elem
	c.evictOverflowLocked()
	return entry
}

// Forget removes any entry for the (accountID, password) pair. Called
// when an IMAP dial fails so a subsequent attempt redials cleanly.
func (c *CredentialCache) Forget(accountID uuid.UUID, password string) {
	if accountID == uuid.Nil || password == "" {
		return
	}
	key := c.key(accountID, password)
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.removeLocked(elem, key)
	}
}

// ForgetAccount removes every entry for an account. Called when the
// account is suspended or deleted so the cache cannot serve a stale
// verified entry.
func (c *CredentialCache) ForgetAccount(accountID uuid.UUID) {
	if accountID == uuid.Nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, elem := range c.items {
		if key.accountID == accountID {
			c.removeLocked(elem, key)
		}
	}
}

// Size returns the current entry count. Useful for tests.
func (c *CredentialCache) Size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// key computes the LRU lookup key.
func (c *CredentialCache) key(accountID uuid.UUID, password string) cacheKey {
	mac := hmac.New(sha256.New, c.hmacKey)
	mac.Write(accountID[:])
	mac.Write([]byte{0})
	mac.Write([]byte(password))
	sum := mac.Sum(nil)
	var hash [32]byte
	copy(hash[:], sum)
	return cacheKey{accountID: accountID, credHash: hash}
}

func (c *CredentialCache) removeLocked(elem *list.Element, key cacheKey) {
	c.lru.Remove(elem)
	delete(c.items, key)
}

func (c *CredentialCache) evictOverflowLocked() {
	for len(c.items) > c.capacity {
		oldest := c.lru.Back()
		if oldest == nil {
			return
		}
		node := oldest.Value.(*cacheNode)
		c.removeLocked(oldest, node.key)
	}
}

// HexFingerprint returns a stable redacted token for a credential
// pair so logs can correlate a suspicious request to a cache entry
// without ever exposing the password. Returns the first 16 hex chars
// of the HMAC value.
func (c *CredentialCache) HexFingerprint(accountID uuid.UUID, password string) string {
	if accountID == uuid.Nil || password == "" {
		return ""
	}
	key := c.key(accountID, password)
	return hex.EncodeToString(key.credHash[:8])
}
