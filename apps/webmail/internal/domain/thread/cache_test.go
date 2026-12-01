package thread

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCache_PutGet(t *testing.T) {
	c := NewCache(4)
	k := CacheKey{MailboxID: "m1", StateTok: "v1-100"}
	c.Put(k, []Thread{{ID: "t-1", EmailUIDs: []uint32{1, 2}}})

	got, ok := c.Get(k)
	if !ok {
		t.Fatal("expected hit after Put")
	}
	if len(got) != 1 || got[0].ID != "t-1" {
		t.Fatalf("unexpected value: %+v", got)
	}
}

func TestCache_CopiesStoredAndReturnedThreads(t *testing.T) {
	c := NewCache(4)
	k := CacheKey{MailboxID: "m1", StateTok: "v1"}
	threads := []Thread{{ID: "t-1", EmailUIDs: []uint32{1, 2}}}

	c.Put(k, threads)
	threads[0].ID = "mutated"
	threads[0].EmailUIDs[0] = 99

	got, ok := c.Get(k)
	if !ok {
		t.Fatal("expected cache hit")
	}
	if !reflect.DeepEqual(got, []Thread{{ID: "t-1", EmailUIDs: []uint32{1, 2}}}) {
		t.Fatalf("cache aliased caller-owned input: %+v", got)
	}

	got[0].ID = "changed-after-get"
	got[0].EmailUIDs[1] = 100
	again, ok := c.Get(k)
	if !ok {
		t.Fatal("expected second cache hit")
	}
	if !reflect.DeepEqual(again, []Thread{{ID: "t-1", EmailUIDs: []uint32{1, 2}}}) {
		t.Fatalf("cache aliased returned value: %+v", again)
	}
}

func TestCache_Miss(t *testing.T) {
	c := NewCache(4)
	if _, ok := c.Get(CacheKey{MailboxID: "nope", StateTok: "x"}); ok {
		t.Fatal("expected miss on unknown key")
	}
}

func TestCache_Invalidate(t *testing.T) {
	c := NewCache(8)
	k := CacheKey{MailboxID: "m1", StateTok: "v1"}
	c.Put(k, []Thread{{ID: "t-1"}})
	if _, ok := c.Get(k); !ok {
		t.Fatal("expected hit before invalidate")
	}
	c.Invalidate("m1")
	if _, ok := c.Get(k); ok {
		t.Fatal("expected miss after invalidate")
	}
}

func TestCache_InvalidateLeavesOtherMailboxes(t *testing.T) {
	c := NewCache(8)
	a := CacheKey{MailboxID: "m1", StateTok: "v1"}
	b := CacheKey{MailboxID: "m2", StateTok: "v1"}
	c.Put(a, []Thread{{ID: "t-a"}})
	c.Put(b, []Thread{{ID: "t-b"}})

	c.Invalidate("m1")

	if _, ok := c.Get(a); ok {
		t.Fatal("m1 entry should have been evicted")
	}
	if _, ok := c.Get(b); !ok {
		t.Fatal("m2 entry should remain")
	}
}

func TestCache_ZeroCapacityIsSafe(t *testing.T) {
	// Constructor must not panic on zero / negative capacity. The
	// resulting cache is allowed to evict aggressively; we just
	// want it to behave like a cache.
	c := NewCache(0)
	k := CacheKey{MailboxID: "m", StateTok: "v"}
	c.Put(k, []Thread{{ID: "t"}})
	_, _ = c.Get(k)
}

func threadsOfSize(n int) []Thread {
	out := make([]Thread, n)
	for i := range out {
		out[i] = Thread{ID: "t-0123456789abcdef", EmailUIDs: []uint32{uint32(i + 1)}}
	}
	return out
}

// TestCache_BoundsTotalBytes proves the entry count is not the only
// bound: large thread lists evict the least recently used entries once
// their estimated size passes the byte cap.
func TestCache_BoundsTotalBytes(t *testing.T) {
	big := threadsOfSize(100)
	one := entrySize(CacheKey{AccountID: "a0", MailboxID: "m", StateTok: "s"}, big)
	c := newCache(1000, 3*one, 3*one)
	for i := 0; i < 10; i++ {
		c.Put(CacheKey{AccountID: "a" + string(rune('0'+i)), MailboxID: "m", StateTok: "s"}, big)
	}
	c.mu.Lock()
	gotBytes, gotLen := c.bytes, c.l.Len()
	c.mu.Unlock()
	if gotBytes > 3*one || gotLen != 3 {
		t.Fatalf("byte bound not enforced: bytes=%d (cap %d) entries=%d", gotBytes, 3*one, gotLen)
	}
	if _, ok := c.Get(CacheKey{AccountID: "a0", MailboxID: "m", StateTok: "s"}); ok {
		t.Fatal("oldest entry should have been evicted by the byte bound")
	}
	if _, ok := c.Get(CacheKey{AccountID: "a9", MailboxID: "m", StateTok: "s"}); !ok {
		t.Fatal("newest entry must survive")
	}
}

// TestCache_PerAccountBoundKeepsOtherAccounts is the flood case: one
// account inserting many distinct keys must only evict its own entries.
func TestCache_PerAccountBoundKeepsOtherAccounts(t *testing.T) {
	big := threadsOfSize(100)
	one := entrySize(CacheKey{AccountID: "attacker", MailboxID: "m", StateTok: "s-00"}, big)
	c := newCache(1000, 100*one, 2*one)
	victim := CacheKey{AccountID: "victim", MailboxID: "m", StateTok: "s"}
	c.Put(victim, big)
	for i := 0; i < 50; i++ {
		c.Put(CacheKey{AccountID: "attacker", MailboxID: "m", StateTok: "s-" + string(rune('A'+i))}, big)
	}
	if _, ok := c.Get(victim); !ok {
		t.Fatal("another account's flood evicted the victim entry")
	}
	c.mu.Lock()
	attackerBytes := c.accountBytes["attacker"]
	c.mu.Unlock()
	if attackerBytes > 2*one {
		t.Fatalf("per-account bound not enforced: %d > %d", attackerBytes, 2*one)
	}
}

func TestCache_SmallEntriesCannotEvictOtherAccounts(t *testing.T) {
	c := NewCache(1000)
	victim := CacheKey{AccountID: "victim", MailboxID: "inbox", StateTok: "s"}
	c.Put(victim, threadsOfSize(1))
	for i := range 2000 {
		c.Put(CacheKey{AccountID: "attacker", MailboxID: "empty", StateTok: fmt.Sprint(i)}, nil)
	}
	_, ok := c.Get(victim)
	require.True(t, ok, "small entries must not bypass account isolation through the global entry cap")
	_, ok = c.Get(CacheKey{AccountID: "attacker", MailboxID: "empty", StateTok: "1999"})
	require.True(t, ok, "the newest entry must still be cached")
}

func TestCache_AccountEntryEvictionUsesRecency(t *testing.T) {
	c := NewCache(8)
	a := CacheKey{AccountID: "a", MailboxID: "a", StateTok: "1"}
	b := CacheKey{AccountID: "a", MailboxID: "b", StateTok: "1"}
	d := CacheKey{AccountID: "a", MailboxID: "d", StateTok: "1"}
	c.Put(a, nil)
	c.Put(b, nil)
	c.Put(b, nil) // Replacing an entry must not consume another slot.
	_, ok := c.Get(a)
	require.True(t, ok)
	c.Put(d, nil)
	_, ok = c.Get(a)
	require.True(t, ok, "keep the recently accessed entry")
	_, ok = c.Get(b)
	require.False(t, ok, "evict the account's least recently used entry")
	c.Invalidate("a")
	c.Put(b, nil)
	_, ok = c.Get(d)
	require.True(t, ok, "invalidation must free the account slot")
}

func TestCache_SkipsListLargerThanAccountBound(t *testing.T) {
	c := newCache(10, 1<<20, 64)
	k := CacheKey{AccountID: "a", MailboxID: "m", StateTok: "s"}
	c.Put(k, threadsOfSize(100))
	if _, ok := c.Get(k); ok {
		t.Fatal("a list above the per-account bound must not be cached")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bytes != 0 || len(c.accountBytes) != 0 {
		t.Fatalf("skipped put leaked accounting: bytes=%d accounts=%d", c.bytes, len(c.accountBytes))
	}
}

// TestCache_AccountingTracksOverwriteAndEviction keeps the counters
// exact across replacement, count eviction and invalidation.
func TestCache_AccountingTracksOverwriteAndEviction(t *testing.T) {
	c := newCache(2, 1<<20, 1<<20)
	a := CacheKey{AccountID: "x", MailboxID: "m1", StateTok: "s"}
	b := CacheKey{AccountID: "z", MailboxID: "m2", StateTok: "s"}
	d := CacheKey{AccountID: "y", MailboxID: "m3", StateTok: "s"}
	c.Put(a, threadsOfSize(10))
	c.Put(a, threadsOfSize(20))
	c.Put(b, threadsOfSize(5))
	c.Put(d, threadsOfSize(3)) // count cap 2 evicts a
	c.Invalidate("m2")
	c.mu.Lock()
	defer c.mu.Unlock()
	want := entrySize(d, threadsOfSize(3))
	if c.bytes != want || c.accountBytes["y"] != want || len(c.accountBytes) != 1 {
		t.Fatalf("accounting drifted: bytes=%d want %d accounts=%v", c.bytes, want, c.accountBytes)
	}
	require.Equal(t, map[string]int{"y": 1}, c.accountEntries)
}
