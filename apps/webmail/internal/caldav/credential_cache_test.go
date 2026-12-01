package caldav

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func newTestCache(t *testing.T) *CredentialCache {
	t.Helper()
	cache, err := NewCredentialCache(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("new cache: %v", err)
	}
	return cache
}

func TestCredentialCache_RequiresSecret(t *testing.T) {
	if _, err := NewCredentialCache(nil); err == nil {
		t.Fatal("expected error for empty secret")
	}
	if _, err := NewCredentialCache(bytes.Repeat([]byte{1}, 8)); err == nil {
		t.Fatal("expected error for too-short secret")
	}
	if _, err := NewCredentialCache(bytes.Repeat([]byte{1}, 16)); err == nil {
		t.Fatal("expected error for non-ENCRYPTION_KEY-sized secret")
	}
}

func TestCredentialCache_HitAfterStore(t *testing.T) {
	c := newTestCache(t)
	acc := uuid.New()
	if _, ok := c.Lookup(acc, "pw"); ok {
		t.Fatal("expected miss")
	}
	c.Store(acc, "pw", "user@example.com")
	got, ok := c.Lookup(acc, "pw")
	if !ok || got.AccountID != acc || got.OwnerEmail != "user@example.com" {
		t.Fatalf("expected hit, got=%+v ok=%v", got, ok)
	}
}

func TestCredentialCache_MissOnDifferentPassword(t *testing.T) {
	c := newTestCache(t)
	acc := uuid.New()
	c.Store(acc, "right", "user@example.com")
	if _, ok := c.Lookup(acc, "wrong"); ok {
		t.Fatal("wrong password must not hit")
	}
}

func TestCredentialCache_MissOnDifferentAccount(t *testing.T) {
	c := newTestCache(t)
	c.Store(uuid.New(), "pw", "a@example.com")
	if _, ok := c.Lookup(uuid.New(), "pw"); ok {
		t.Fatal("different account must not hit")
	}
}

func TestCredentialCache_IdleTTL(t *testing.T) {
	c := newTestCache(t)
	now := time.Now()
	c.SetClock(func() time.Time { return now })
	acc := uuid.New()
	c.Store(acc, "pw", "u")
	// Just inside idle TTL.
	now = now.Add(CredentialIdleTTL - time.Second)
	if _, ok := c.Lookup(acc, "pw"); !ok {
		t.Fatal("expected hit before idle TTL")
	}
	// After last touch + idle TTL.
	now = now.Add(CredentialIdleTTL)
	if _, ok := c.Lookup(acc, "pw"); ok {
		t.Fatal("expected miss after idle TTL")
	}
}

func TestCredentialCache_AbsoluteTTL(t *testing.T) {
	c := newTestCache(t)
	start := time.Now()
	now := start
	c.SetClock(func() time.Time { return now })
	acc := uuid.New()
	c.Store(acc, "pw", "u")
	// Step through the cache with frequent touches that would
	// otherwise keep the idle TTL fresh; absolute TTL must still
	// expire.
	for elapsed := CredentialIdleTTL / 2; elapsed < CredentialAbsoluteTTL; elapsed += CredentialIdleTTL / 2 {
		now = start.Add(elapsed)
		if _, ok := c.Lookup(acc, "pw"); !ok {
			t.Fatalf("expected hit before absolute TTL at %s", elapsed)
		}
	}
	now = start.Add(CredentialAbsoluteTTL)
	if _, ok := c.Lookup(acc, "pw"); ok {
		t.Fatal("expected absolute TTL eviction")
	}
}

func TestCredentialCache_LRUEvictionAtCapacity(t *testing.T) {
	c := newTestCache(t)
	first := uuid.New()
	c.Store(first, "pw", "first")
	for i := 0; i < CredentialCacheCapacity; i++ {
		c.Store(uuid.New(), "pw", "filler")
	}
	if c.Size() > CredentialCacheCapacity {
		t.Fatalf("size %d above cap %d", c.Size(), CredentialCacheCapacity)
	}
	if _, ok := c.Lookup(first, "pw"); ok {
		t.Fatal("expected oldest entry to be evicted")
	}
}

func TestCredentialCache_Forget(t *testing.T) {
	c := newTestCache(t)
	acc := uuid.New()
	c.Store(acc, "pw", "u")
	c.Forget(acc, "pw")
	if _, ok := c.Lookup(acc, "pw"); ok {
		t.Fatal("Forget did not remove entry")
	}
}

func TestCredentialCache_ForgetAccount(t *testing.T) {
	c := newTestCache(t)
	acc := uuid.New()
	c.Store(acc, "pw1", "u")
	c.Store(acc, "pw2", "u")
	c.Store(uuid.New(), "other", "v")
	c.ForgetAccount(acc)
	if _, ok := c.Lookup(acc, "pw1"); ok {
		t.Fatal("Forget account pw1: hit")
	}
	if _, ok := c.Lookup(acc, "pw2"); ok {
		t.Fatal("Forget account pw2: hit")
	}
	if c.Size() != 1 {
		t.Fatalf("unrelated account dropped: size=%d", c.Size())
	}
}

func TestCredentialCache_HexFingerprintIsStableAndOpaque(t *testing.T) {
	c := newTestCache(t)
	acc := uuid.New()
	a := c.HexFingerprint(acc, "pw")
	b := c.HexFingerprint(acc, "pw")
	if a == "" || a != b {
		t.Fatalf("fingerprint not stable: %q vs %q", a, b)
	}
	if a == c.HexFingerprint(acc, "pw2") {
		t.Fatal("fingerprint collision across passwords")
	}
	if strings.Contains(a, "pw") {
		t.Fatal("fingerprint leaks password substring")
	}
}

func TestCredentialCache_StoreRefreshesIdleAnchor(t *testing.T) {
	c := newTestCache(t)
	now := time.Now()
	c.SetClock(func() time.Time { return now })
	acc := uuid.New()
	c.Store(acc, "pw", "u")
	now = now.Add(CredentialIdleTTL - time.Second)
	c.Store(acc, "pw", "u")
	now = now.Add(CredentialIdleTTL - time.Second)
	if _, ok := c.Lookup(acc, "pw"); !ok {
		t.Fatal("Store should refresh idle anchor")
	}
}
