package caldav

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

func davRequest(ctx context.Context, user, pass string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil).WithContext(ctx)
	req.Header.Set("Authorization", basicHeader(user, pass))
	return req
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func emailResolver() AccountResolver {
	return AccountResolverFunc(func(_ context.Context, email string) (uuid.UUID, string, AccountStatus, error) {
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte(email)), email, AccountStatusActive, nil
	})
}

// TestAuthMiddleware_ConcurrentGuessesCannotOutrunLimiter fires 20
// wrong passwords at once against a verifier that blocks. Only the
// reserved slots may reach IMAP.
func TestAuthMiddleware_ConcurrentGuessesCannotOutrunLimiter(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	ver := IMAPVerifierFunc(func(ctx context.Context, _, _ string) error {
		calls.Add(1)
		select {
		case <-release:
			return errors.New("imap: NO [AUTHENTICATIONFAILED] Authentication failed.")
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    emailResolver(),
		Verifier:    ver,
		Cache:       newTestCache(t),
		RateLimiter: methods.NewMemoryRateLimiter(),
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.ParseIP("203.0.113.7") }),
	})
	h := mw(okHandler())

	const n = 20
	var wg sync.WaitGroup
	var returned atomic.Int32
	codes := make(chan int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, davRequest(context.Background(), "victim@example.com", fmt.Sprintf("guess-%d", i)))
			returned.Add(1)
			codes <- rec.Code
		}(i)
	}
	deadline := time.Now().Add(10 * time.Second)
	for int(calls.Load()+returned.Load()) < n {
		if time.Now().After(deadline) {
			close(release)
			wg.Wait()
			t.Fatalf("requests neither verified nor returned: calls=%d returned=%d", calls.Load(), returned.Load())
		}
		time.Sleep(time.Millisecond)
	}
	got := calls.Load()
	close(release)
	wg.Wait()
	close(codes)
	if got > 5 {
		t.Fatalf("%d concurrent guesses reached IMAP, want at most 5", got)
	}
	for code := range codes {
		if code != http.StatusUnauthorized {
			t.Fatalf("wrong password answered %d", code)
		}
	}
}

// TestAuthMiddleware_ConcurrentSameCredentialVerifiesOnce covers the
// DAV client that opens many parallel requests on a cold cache. The
// requests share one verification, so the limiter's in-flight cap does
// not reject a correct password.
func TestAuthMiddleware_ConcurrentSameCredentialVerifiesOnce(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	ver := IMAPVerifierFunc(func(ctx context.Context, _, _ string) error {
		calls.Add(1)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    emailResolver(),
		Verifier:    ver,
		Cache:       newTestCache(t),
		RateLimiter: methods.NewMemoryRateLimiter(),
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.ParseIP("203.0.113.7") }),
	})
	h := mw(okHandler())

	const n = 20
	var wg sync.WaitGroup
	var returned atomic.Int32
	codes := make(chan int, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, davRequest(context.Background(), "user@example.com", "right-password"))
			returned.Add(1)
			codes <- rec.Code
		}()
	}
	close(start)
	// Hold the verification open until every request has either reached
	// IMAP or answered, or a grace period passes with requests parked
	// behind the shared verification.
	grace := time.Now().Add(500 * time.Millisecond)
	for int(calls.Load()+returned.Load()) < n && time.Now().Before(grace) {
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	close(codes)
	for code := range codes {
		if code != http.StatusOK {
			t.Fatalf("correct password answered %d (verifier calls=%d)", code, calls.Load())
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("verifier calls = %d, want 1", got)
	}
}

// TestAuthMiddleware_CacheHitDoesNotClearOtherAccountFailures is the
// interleave bypass through DAV: failures against a victim, a cheap
// cache-hit success on the attacker's own mailbox, one more failure.
func TestAuthMiddleware_CacheHitDoesNotClearOtherAccountFailures(t *testing.T) {
	var victimCalls atomic.Int32
	ver := IMAPVerifierFunc(func(_ context.Context, email, password string) error {
		if email == "attacker@example.com" && password == "own-password" {
			return nil
		}
		victimCalls.Add(1)
		return errors.New("imap: NO [AUTHENTICATIONFAILED] Authentication failed.")
	})
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    emailResolver(),
		Verifier:    ver,
		Cache:       newTestCache(t),
		RateLimiter: methods.NewMemoryRateLimiter(),
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.ParseIP("203.0.113.7") }),
	})
	h := mw(okHandler())
	serve := func(user, pass string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, davRequest(context.Background(), user, pass))
		return rec.Code
	}

	if code := serve("attacker@example.com", "own-password"); code != http.StatusOK {
		t.Fatalf("attacker verify: %d", code)
	}
	for i := 0; i < 4; i++ {
		if code := serve("victim@example.com", fmt.Sprintf("guess-%d", i)); code != http.StatusUnauthorized {
			t.Fatalf("victim guess %d: %d", i, code)
		}
	}
	if code := serve("attacker@example.com", "own-password"); code != http.StatusOK {
		t.Fatalf("attacker cache hit: %d", code)
	}
	if code := serve("victim@example.com", "guess-4"); code != http.StatusUnauthorized {
		t.Fatalf("victim guess 4: %d", code)
	}
	before := victimCalls.Load()
	if code := serve("victim@example.com", "guess-5"); code != http.StatusUnauthorized {
		t.Fatalf("victim guess 5: %d", code)
	}
	if victimCalls.Load() != before {
		t.Fatal("victim guess reached IMAP after an interleaved success on another account")
	}
}

// TestAuthMiddleware_VerifyIsBoundedAndSurvivesDisconnect proves the
// IMAP check runs under the login dial deadline and is not cut short
// when the requesting client goes away, so a disconnect is neither
// counted as a wrong password nor left holding a slot forever.
func TestAuthMiddleware_VerifyIsBoundedAndSurvivesDisconnect(t *testing.T) {
	entered := make(chan context.Context, 1)
	release := make(chan struct{})
	ver := IMAPVerifierFunc(func(ctx context.Context, _, _ string) error {
		entered <- ctx
		<-release
		return ctx.Err()
	})
	limiter := &recordingLimiter{allow: true}
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    emailResolver(),
		Verifier:    ver,
		Cache:       newTestCache(t),
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.ParseIP("203.0.113.7") }),
	})
	h := mw(okHandler())

	reqCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	start := time.Now()
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), davRequest(reqCtx, "user@example.com", "right-password"))
	}()
	verifyCtx := <-entered
	deadline, ok := verifyCtx.Deadline()
	if !ok {
		t.Fatal("IMAP verification has no deadline")
	}
	if limit := start.Add(methods.LoginVerifyTimeout + time.Second); deadline.After(limit) {
		t.Fatalf("verification deadline %s is past the login dial bound", deadline.Sub(start))
	}
	cancel()
	if err := verifyCtx.Err(); err != nil {
		t.Fatalf("client disconnect cancelled the shared verification: %v", err)
	}
	close(release)
	<-done
	if limiter.failures.Load() != 0 {
		t.Fatal("client disconnect was counted as a wrong password")
	}
	if limiter.success.Load() != 1 {
		t.Fatalf("successful verification not recorded, got %d", limiter.success.Load())
	}
}

// TestAuthMiddleware_PanickingVerifierReleasesState proves a verifier
// panic neither strands the in-flight verification for that credential
// nor leaks a reserved limiter slot.
func TestAuthMiddleware_PanickingVerifierReleasesState(t *testing.T) {
	var calls atomic.Int32
	ver := IMAPVerifierFunc(func(context.Context, string, string) error {
		if calls.Add(1) == 1 {
			panic("verifier blew up")
		}
		return nil
	})
	limiter := methods.NewMemoryRateLimiter()
	ip := net.ParseIP("203.0.113.7")
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    emailResolver(),
		Verifier:    ver,
		Cache:       newTestCache(t),
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return ip }),
	})
	h := mw(okHandler())

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected the verifier panic to propagate")
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), davRequest(context.Background(), "user@example.com", "pw"))
	}()

	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, davRequest(context.Background(), "user@example.com", "pw"))
		done <- rec.Code
	}()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Fatalf("retry after panic answered %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("retry after a verifier panic hung on the stranded verification")
	}

	for i := 0; i < 5; i++ {
		a, ok := limiter.Reserve(ip, "user@example.com")
		if !ok {
			t.Fatalf("reservation %d refused: the panicking attempt leaked its slot", i)
		}
		defer a.Release()
	}
}

func TestAuthMiddleware_CachedCredentialRequiresReservation(t *testing.T) {
	for _, exhausted := range []string{"client", "account"} {
		t.Run(exhausted, func(t *testing.T) {
			cache := newTestCache(t)
			accountID := uuid.New()
			const email = "user@example.com"
			cache.Store(accountID, "cached-password", email)
			ip := net.ParseIP("203.0.113.7")
			limiter := methods.NewMemoryRateLimiter()
			var held []methods.LoginAttempt
			for i := 0; i < 5; i++ {
				client, account := ip, email
				if exhausted == "client" {
					account = fmt.Sprintf("other-%d@example.com", i)
				} else {
					client = net.ParseIP(fmt.Sprintf("198.51.100.%d", i+1))
				}
				attempt, ok := limiter.Reserve(client, account)
				require.True(t, ok)
				t.Cleanup(attempt.Release)
				held = append(held, attempt)
			}
			verifier := &countingVerifier{}
			h := AuthMiddleware(MiddlewareConfig{
				Resolver:    &stubResolver{accountID: accountID, owner: email},
				Verifier:    verifier,
				Cache:       cache,
				RateLimiter: limiter,
				IP:          IPResolverFunc(func(*http.Request) net.IP { return ip }),
			})(okHandler())

			for _, password := range []string{"wrong-password", "cached-password"} {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, davRequest(context.Background(), email, password))
				require.Equal(t, http.StatusUnauthorized, rec.Code,
					"exhausted reservations must not expose whether a password is cached")
			}
			_, cached := cache.Lookup(accountID, "cached-password")
			require.True(t, cached, "a limiter refusal must not invalidate a verified credential")
			held[0].Release()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, davRequest(context.Background(), email, "cached-password"))
			require.Equal(t, http.StatusOK, rec.Code)
			require.Zero(t, verifier.calls.Load(), "recovery should use the cached credential")
			attempt, ok := limiter.Reserve(ip, email)
			require.True(t, ok, "a cache hit must release its reservation")
			attempt.Release()
		})
	}
}

func TestAuthMiddleware_ReservationRefusalKeepsConcurrentCacheEntry(t *testing.T) {
	cache := newTestCache(t)
	accountID := uuid.New()
	const email = "user@example.com"
	verifier := &countingVerifier{}
	h := AuthMiddleware(MiddlewareConfig{
		Resolver: &stubResolver{accountID: accountID, owner: email},
		Verifier: verifier,
		Cache:    cache,
		RateLimiter: &cacheWarmingLimiter{
			RateLimiter: methods.NewMemoryRateLimiter(),
			warm:        func() { cache.Store(accountID, "pw", email) },
		},
		IP: IPResolverFunc(func(*http.Request) net.IP { return net.ParseIP("203.0.113.7") }),
	})(okHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, davRequest(context.Background(), email, "pw"))
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Zero(t, verifier.calls.Load())
	_, cached := cache.Lookup(accountID, "pw")
	require.True(t, cached, "refusing an attempt must not erase another client's successful verification")
}

type cacheWarmingLimiter struct {
	methods.RateLimiter
	warm func()
}

func (l *cacheWarmingLimiter) Reserve(net.IP, string) (methods.LoginAttempt, bool) {
	// Model another client's verification finishing between this
	// request's cache coordination and its failed reservation.
	l.warm()
	return nil, false
}

// A waiter may resume after the shared result has already been evicted.
// Consuming that result must not create a fresh cache lifetime.
func TestAuthMiddleware_SharedResultDoesNotRepopulateCache(t *testing.T) {
	cache := newTestCache(t)
	cache.capacity = 1
	const email = "user@example.com"
	accountID := uuid.New()
	verifying := make(chan struct{})
	releaseVerify := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseVerify) }) })
	waiter := &gatedWaitContext{
		Context: context.Background(),
		entered: make(chan struct{}),
		resume:  make(chan struct{}),
	}
	var resumeOnce sync.Once
	t.Cleanup(func() { resumeOnce.Do(func() { close(waiter.resume) }) })
	h := AuthMiddleware(MiddlewareConfig{
		Resolver: &stubResolver{accountID: accountID, owner: email},
		Verifier: IMAPVerifierFunc(func(context.Context, string, string) error {
			close(verifying)
			<-releaseVerify
			return nil
		}),
		Cache:       cache,
		RateLimiter: methods.NewMemoryRateLimiter(),
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.ParseIP("203.0.113.7") }),
	})(okHandler())
	serve := func(ctx context.Context) <-chan int {
		done := make(chan int, 1)
		go func() {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, davRequest(ctx, email, "pw"))
			done <- rec.Code
		}()
		return done
	}
	leaderDone := serve(context.Background())
	select {
	case <-verifying:
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not reach IMAP")
	}
	waiterDone := serve(waiter)
	select {
	case <-waiter.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("follower did not join the shared verification")
	}
	releaseOnce.Do(func() { close(releaseVerify) })
	select {
	case code := <-leaderDone:
		require.Equal(t, http.StatusOK, code)
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not finish")
	}
	_, cached := cache.Lookup(accountID, "pw")
	require.True(t, cached)
	cache.Store(uuid.New(), "other", "other@example.com")
	_, cached = cache.Lookup(accountID, "pw")
	require.False(t, cached, "the shared credential should have been evicted")
	resumeOnce.Do(func() { close(waiter.resume) })
	select {
	case code := <-waiterDone:
		require.Equal(t, http.StatusOK, code)
	case <-time.After(5 * time.Second):
		t.Fatal("follower did not finish")
	}
	_, cached = cache.Lookup(accountID, "pw")
	require.False(t, cached, "a waiter must not republish an evicted verification")
}

type gatedWaitContext struct {
	context.Context
	entered chan struct{}
	resume  chan struct{}
}

func (c *gatedWaitContext) Done() <-chan struct{} {
	close(c.entered)
	<-c.resume
	return nil
}
