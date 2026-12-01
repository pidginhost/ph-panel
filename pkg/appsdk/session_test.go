package appsdk

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type closeCountingAdapter struct {
	closes atomic.Int32
}

func (a *closeCountingAdapter) Close() error {
	a.closes.Add(1)
	return nil
}

func TestStoreGetConcurrentIsRaceFree(t *testing.T) {
	store := NewStore[stubAdapter]()
	defer store.Close()
	id := store.Create(stubAdapter{})

	var missing atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if sess := store.Get(id); sess == nil {
					missing.Add(1)
				} else {
					_ = sess.ExpiresAt()
				}
			}
		}()
	}
	wg.Wait()

	if got := missing.Load(); got != 0 {
		t.Fatalf("Get returned nil %d times for a fresh session", got)
	}
}

func TestStoreSlidingDeadlineExtendsFromLastAccess(t *testing.T) {
	start := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: start}
	store := newStoreWithClock[stubAdapter](time.Hour, 12*time.Hour, clock.Now)
	defer store.Close()
	id := store.Create(stubAdapter{})

	sess := store.Get(id)
	if sess == nil {
		t.Fatal("fresh session is missing")
	}
	if got, want := sess.ExpiresAt(), start.Add(time.Hour); !got.Equal(want) {
		t.Fatalf("initial expiry = %s, want %s", got, want)
	}

	clock.Advance(30 * time.Minute)
	sess = store.Get(id)
	if sess == nil {
		t.Fatal("session expired inside its idle window")
	}
	if got, want := sess.ExpiresAt(), start.Add(90*time.Minute); !got.Equal(want) {
		t.Fatalf("renewed expiry = %s, want %s", got, want)
	}
}

func TestStoreAbsoluteLifetimeCap(t *testing.T) {
	start := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: start}
	adapter := &closeCountingAdapter{}
	store := newStoreWithClock[*closeCountingAdapter](time.Hour, 10*time.Minute, clock.Now)
	defer store.Close()
	id := store.Create(adapter)

	sess := store.Get(id)
	if sess == nil {
		t.Fatal("fresh session is missing")
	}
	if got, want := sess.ExpiresAt(), start.Add(10*time.Minute); !got.Equal(want) {
		t.Fatalf("capped expiry = %s, want %s", got, want)
	}
	// Created is public session metadata. Changing it must not change the
	// private absolute deadline used for authorization decisions.
	sess.Created = sess.Created.Add(24 * time.Hour)

	clock.Advance(9 * time.Minute)
	if sess = store.Get(id); sess == nil {
		t.Fatal("session expired before its absolute lifetime")
	}
	if got, want := sess.ExpiresAt(), start.Add(10*time.Minute); !got.Equal(want) {
		t.Fatalf("renewal moved absolute cap: got %s, want %s", got, want)
	}

	clock.Advance(time.Minute)
	if sess = store.Get(id); sess != nil {
		t.Fatal("session remained valid at its absolute deadline")
	}
	if got := adapter.closes.Load(); got != 1 {
		t.Fatalf("adapter close count = %d, want 1", got)
	}
	if sess = store.Get(id); sess != nil {
		t.Fatal("session resurrected after absolute expiry")
	}
	if got := adapter.closes.Load(); got != 1 {
		t.Fatalf("adapter close count after repeated Get = %d, want 1", got)
	}
}

func TestStoreIdleDeadlineIsExclusive(t *testing.T) {
	start := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: start}
	adapter := &closeCountingAdapter{}
	store := newStoreWithClock[*closeCountingAdapter](time.Hour, 12*time.Hour, clock.Now)
	defer store.Close()
	id := store.Create(adapter)

	clock.Advance(time.Hour)
	if sess := store.Get(id); sess != nil {
		t.Fatal("session remained valid at its idle deadline")
	}
	if got := adapter.closes.Load(); got != 1 {
		t.Fatalf("adapter close count = %d, want 1", got)
	}
}

func TestStoreAcquireKeepsAdapterOpenUntilRelease(t *testing.T) {
	start := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: start}
	adapter := &closeCountingAdapter{}
	store := newStoreWithClock[*closeCountingAdapter](time.Hour, 12*time.Hour, clock.Now)
	defer store.Close()
	id := store.Create(adapter)

	sess, release := store.Acquire(id)
	if sess == nil {
		t.Fatal("fresh session is missing")
	}

	clock.Advance(time.Hour)
	store.sweep()
	if got := adapter.closes.Load(); got != 0 {
		t.Fatalf("adapter closed %d times while acquired", got)
	}
	if got := store.Get(id); got != nil {
		t.Fatal("expired session remained available to new callers")
	}

	release()
	if got := adapter.closes.Load(); got != 1 {
		t.Fatalf("adapter close count after release = %d, want 1", got)
	}
}

func TestCookieSessionMiddlewareReleasesAdapterAfterHandler(t *testing.T) {
	start := time.Date(2026, time.July, 11, 12, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: start}
	adapter := &closeCountingAdapter{}
	store := newStoreWithClock[*closeCountingAdapter](time.Hour, 12*time.Hour, clock.Now)
	defer store.Close()
	id := store.CreateWithPanelURLAndCSRF(adapter, "", "bound-token")

	router := chi.NewRouter()
	router.Group(func(r chi.Router) {
		r.Use(CookieSessionMiddleware(store, "file-manager"))
		r.Get("/hold", func(w http.ResponseWriter, r *http.Request) {
			if got := AdapterFromCtx[*closeCountingAdapter](r.Context()); got != adapter {
				t.Fatal("middleware did not inject the acquired adapter")
			}
			clock.Advance(time.Hour)
			store.sweep()
			if got := adapter.closes.Load(); got != 0 {
				t.Fatalf("adapter closed %d times before handler completed", got)
			}
			w.WriteHeader(http.StatusNoContent)
		})
	})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/hold", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName("file-manager"), Value: id})
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("response status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if got := adapter.closes.Load(); got != 1 {
		t.Fatalf("adapter close count after handler = %d, want 1", got)
	}
}

func TestRedactIDNeverReturnsRawID(t *testing.T) {
	id := "11111111-2222-3333-4444-555555555555"
	fp := redactID(id)
	if fp == "" {
		t.Fatal("empty fingerprint")
	}
	if fp == id || strings.Contains(fp, id) {
		t.Fatalf("fingerprint %q leaks raw id", fp)
	}
	if redactID(id) != fp {
		t.Fatal("fingerprint not stable across calls")
	}
	if fp == redactID("11111111-2222-3333-4444-555555555556") {
		t.Fatal("fingerprint collides across distinct ids")
	}
	if got, want := len(fp), len("sha256:")+16; got != want {
		t.Fatalf("fingerprint length = %d, want %d", got, want)
	}
}
