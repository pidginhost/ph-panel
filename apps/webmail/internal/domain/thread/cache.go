package thread

import (
	"sync"

	"github.com/hashicorp/golang-lru/v2/simplelru"
)

// CacheKey scopes a cache entry to a single mailbox state. StateTok
// is opaque from the cache's point of view; in practice callers pass
// a string built from UIDVALIDITY plus the highest UID observed (or
// any equivalent state token) so a mailbox mutation invalidates the
// entry implicitly. AccountID groups entries for the per-account
// memory bound.
type CacheKey struct {
	AccountID string
	MailboxID string
	StateTok  string
}

// Cache memory bounds. Both entry counts and estimated bytes are limited
// per account: small lists must not bypass tenant isolation by filling the
// global entry count. A list above the account byte bound is not cached.
const (
	cacheMaxBytes        = 64 << 20
	cacheMaxAccountBytes = 16 << 20
)

// threadHeaderBytes is the in-slice size of one Thread on 64-bit: a
// string header (16) plus a slice header (24).
const threadHeaderBytes = 40

// Cache is a tiny LRU around BuildThreads' output. Every method holds
// mu, so the non-thread-safe simplelru underneath and the byte counters
// always move together.
type Cache struct {
	mu                sync.Mutex
	l                 *simplelru.LRU[CacheKey, cacheEntry]
	bytes             int64
	accountBytes      map[string]int64
	accountEntries    map[string]int
	maxBytes          int64
	maxAccountBytes   int64
	maxAccountEntries int
}

type cacheEntry struct {
	threads []Thread
	size    int64
}

// NewCache returns an LRU cache with the given entry capacity and the
// standard memory bounds. Each account can use at most a quarter of the
// entries, with a minimum of one. A capacity of zero or less is treated as
// 1 so the constructor cannot fail.
func NewCache(capacity int) *Cache {
	return newCache(capacity, cacheMaxBytes, cacheMaxAccountBytes)
}

func newCache(capacity int, maxBytes, maxAccountBytes int64) *Cache {
	if capacity < 1 {
		capacity = 1
	}
	c := &Cache{
		accountBytes:      make(map[string]int64),
		accountEntries:    make(map[string]int),
		maxBytes:          maxBytes,
		maxAccountBytes:   maxAccountBytes,
		maxAccountEntries: max(1, capacity/4),
	}
	c.l, _ = simplelru.NewLRU[CacheKey, cacheEntry](capacity, c.onEvict)
	return c
}

// onEvict runs synchronously inside every simplelru removal, always
// under mu.
func (c *Cache) onEvict(k CacheKey, e cacheEntry) {
	c.bytes -= e.size
	c.accountBytes[k.AccountID] -= e.size
	if left := c.accountEntries[k.AccountID] - 1; left > 0 {
		c.accountEntries[k.AccountID] = left
	} else {
		delete(c.accountBytes, k.AccountID)
		delete(c.accountEntries, k.AccountID)
	}
}

// Get returns the cached thread list for k, if any. The boolean
// follows the standard Go "comma ok" convention.
func (c *Cache) Get(k CacheKey) ([]Thread, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.l.Get(k)
	if !ok {
		return nil, false
	}
	return cloneThreads(e.threads), true
}

// Put inserts v under k. An existing entry for k is overwritten. Older
// entries of the same account are evicted first to respect the
// per-account bounds, then the least recently used entries overall.
func (c *Cache) Put(k CacheKey, v []Thread) {
	size := entrySize(k, v)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.l.Remove(k)
	if size > c.maxAccountBytes || size > c.maxBytes {
		return
	}
	if c.accountBytes[k.AccountID]+size > c.maxAccountBytes || c.accountEntries[k.AccountID] >= c.maxAccountEntries {
		for _, old := range c.l.Keys() {
			if c.accountBytes[k.AccountID]+size <= c.maxAccountBytes && c.accountEntries[k.AccountID] < c.maxAccountEntries {
				break
			}
			if old.AccountID == k.AccountID {
				c.l.Remove(old)
			}
		}
	}
	for c.bytes+size > c.maxBytes {
		if _, _, ok := c.l.RemoveOldest(); !ok {
			break
		}
	}
	c.l.Add(k, cacheEntry{threads: cloneThreads(v), size: size})
	c.bytes += size
	c.accountBytes[k.AccountID] += size
	c.accountEntries[k.AccountID]++
}

// Invalidate drops every entry whose MailboxID matches the given
// value. Used after mutating IMAP operations (move, delete, flag
// change) to force the next list to recompute threads.
func (c *Cache) Invalidate(mailboxID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range c.l.Keys() {
		if k.MailboxID == mailboxID {
			c.l.Remove(k)
		}
	}
}

// entrySize estimates the heap one cached list holds: its key strings,
// the Thread slice, and each thread's ID bytes and UID array.
func entrySize(k CacheKey, v []Thread) int64 {
	n := int64(len(k.AccountID) + len(k.MailboxID) + len(k.StateTok))
	n += int64(len(v)) * threadHeaderBytes
	for _, th := range v {
		n += int64(len(th.ID)) + 4*int64(len(th.EmailUIDs))
	}
	return n
}

func cloneThreads(in []Thread) []Thread {
	if in == nil {
		return nil
	}
	out := make([]Thread, len(in))
	for i, th := range in {
		out[i] = Thread{
			ID:        th.ID,
			EmailUIDs: append([]uint32(nil), th.EmailUIDs...),
		}
	}
	return out
}
