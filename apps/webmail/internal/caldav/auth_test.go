package caldav

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

type stubResolver struct {
	accountID uuid.UUID
	owner     string
	status    AccountStatus
	err       error
	calls     atomic.Int32
}

func (s *stubResolver) Resolve(_ context.Context, _ string) (uuid.UUID, string, AccountStatus, error) {
	s.calls.Add(1)
	return s.accountID, s.owner, s.status, s.err
}

type countingVerifier struct {
	calls atomic.Int32
	err   error
}

func (c *countingVerifier) VerifyIMAP(_ context.Context, _ string, _ string) error {
	c.calls.Add(1)
	return c.err
}

type recordingLimiter struct {
	allow    bool
	failures atomic.Int32
	success  atomic.Int32
}

func (r *recordingLimiter) Allow(net.IP, string) bool {
	return r.allow
}

func (r *recordingLimiter) Reserve(net.IP, string) (methods.LoginAttempt, bool) {
	if !r.allow {
		return nil, false
	}
	return &recordingAttempt{limiter: r}, true
}

func (r *recordingLimiter) RecordSuccess(net.IP, string) {
	r.success.Add(1)
}

type recordingAttempt struct {
	limiter *recordingLimiter
	settled atomic.Bool
}

func (a *recordingAttempt) Fail() {
	if a.settled.CompareAndSwap(false, true) {
		a.limiter.failures.Add(1)
	}
}

func (a *recordingAttempt) Succeed() {
	if a.settled.CompareAndSwap(false, true) {
		a.limiter.success.Add(1)
	}
}

func (a *recordingAttempt) Release() {
	a.settled.Store(true)
}

func newMiddleware(t *testing.T, res AccountResolver, ver IMAPVerifier) (http.Handler, *CredentialCache, methods.RateLimiter) {
	t.Helper()
	cache, err := NewCredentialCache(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	limiter := methods.NewMemoryRateLimiter()
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    res,
		Verifier:    ver,
		Cache:       cache,
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.IPv4(127, 0, 0, 1) }),
	})
	final := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acc, owner, ok := AccountFromContext(r.Context())
		if !ok {
			t.Fatal("auth context missing")
		}
		w.Header().Set("X-Account", acc.String())
		w.Header().Set("X-Owner", owner)
		w.WriteHeader(http.StatusOK)
	})
	return mw(final), cache, limiter
}

func basicHeader(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

func TestAuthMiddleware_RejectsMissingAuth(t *testing.T) {
	res := &stubResolver{}
	h, _, _ := newMiddleware(t, res, &countingVerifier{})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic ") {
		t.Fatalf("missing WWW-Authenticate header: %q", rec.Header().Get("WWW-Authenticate"))
	}
}

func TestAuthMiddleware_RejectsMalformedAuth(t *testing.T) {
	h, _, _ := newMiddleware(t, &stubResolver{}, &countingVerifier{})
	bad := []string{
		"Bearer abc",
		"Basic",
		"Basic " + base64.StdEncoding.EncodeToString([]byte("noseparator")),
		"Basic " + base64.StdEncoding.EncodeToString([]byte(":")),
		"Basic " + base64.StdEncoding.EncodeToString([]byte(":pw")),
		"Basic " + base64.StdEncoding.EncodeToString([]byte("user:")),
		"Basic !!notbase64",
	}
	for _, head := range bad {
		req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
		req.Header.Set("Authorization", head)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%q: status %d", head, rec.Code)
		}
	}
}

func TestAuthMiddleware_HappyPathStampsContext(t *testing.T) {
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "user@example.com", status: AccountStatusActive}
	ver := &countingVerifier{}
	h, cache, _ := newMiddleware(t, res, ver)
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("user@example.com", "pw"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Account") != acc.String() {
		t.Fatalf("bad account header: %q", rec.Header().Get("X-Account"))
	}
	if ver.calls.Load() != 1 {
		t.Fatalf("expected 1 verifier call, got %d", ver.calls.Load())
	}
	if cache.Size() != 1 {
		t.Fatalf("expected cache to hold one entry, got %d", cache.Size())
	}
}

func TestAuthMiddleware_HitSkipsIMAPDial(t *testing.T) {
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "user@example.com", status: AccountStatusActive}
	ver := &countingVerifier{}
	h, _, _ := newMiddleware(t, res, ver)
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
		req.Header.Set("Authorization", basicHeader("user@example.com", "pw"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d (iter %d)", rec.Code, i)
		}
	}
	if got := ver.calls.Load(); got != 1 {
		t.Fatalf("expected 1 verifier call total, got %d", got)
	}
	if got := res.calls.Load(); got != 5 {
		t.Fatalf("resolver must re-check account status every request, got %d calls", got)
	}
}

func TestAuthMiddleware_CacheHitUsesFreshOwnerEmail(t *testing.T) {
	acc := uuid.New()
	owner := "old@example.com"
	res := AccountResolverFunc(func(_ context.Context, _ string) (uuid.UUID, string, AccountStatus, error) {
		return acc, owner, AccountStatusActive, nil
	})
	ver := &countingVerifier{}
	h, _, _ := newMiddleware(t, res, ver)

	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("old@example.com", "pw"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("first status %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Owner") != "old@example.com" {
		t.Fatalf("first owner = %q", rec.Header().Get("X-Owner"))
	}

	owner = "new@example.com"
	req = httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("new@example.com", "pw"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("second status %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Owner") != "new@example.com" {
		t.Fatalf("cache hit used stale owner: %q", rec.Header().Get("X-Owner"))
	}
	if got := ver.calls.Load(); got != 1 {
		t.Fatalf("expected cache hit to skip second verifier call, got %d", got)
	}
}

func TestAuthMiddleware_AcceptsCaseInsensitiveBasicScheme(t *testing.T) {
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "user@example.com", status: AccountStatusActive}
	h, _, _ := newMiddleware(t, res, &countingVerifier{})
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", strings.Replace(basicHeader("user@example.com", "pw"), "Basic", "basic", 1))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthMiddleware_RejectsInactiveAccount(t *testing.T) {
	res := &stubResolver{accountID: uuid.New(), owner: "u@x", status: AccountStatusInactive}
	ver := &countingVerifier{}
	h, _, _ := newMiddleware(t, res, ver)
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "pw"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	if ver.calls.Load() != 0 {
		t.Fatal("verifier called on inactive account")
	}
}

func TestAuthMiddleware_RejectsResolverError(t *testing.T) {
	res := &stubResolver{err: errors.New("db down")}
	ver := &countingVerifier{}
	h, _, _ := newMiddleware(t, res, ver)
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "pw"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestAuthMiddleware_ResolverErrorDoesNotRecordCredentialFailure(t *testing.T) {
	cache := newTestCache(t)
	limiter := &recordingLimiter{allow: true}
	res := &stubResolver{err: errors.New("db down")}
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    res,
		Verifier:    &countingVerifier{},
		Cache:       cache,
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.IPv4(127, 0, 0, 1) }),
	})
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "pw"))
	rec := httptest.NewRecorder()
	mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not run")
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	if limiter.failures.Load() != 0 {
		t.Fatalf("resolver outage recorded credential failure")
	}
}

func TestAuthMiddleware_RejectsBadPassword(t *testing.T) {
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "u@x", status: AccountStatusActive}
	ver := &countingVerifier{err: errors.New("LOGIN failed")}
	h, cache, _ := newMiddleware(t, res, ver)
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "wrong"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	if cache.Size() != 0 {
		t.Fatal("failed credential must not be cached")
	}
}

func TestAuthMiddleware_RateLimitTrips(t *testing.T) {
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "u@x", status: AccountStatusActive}
	ver := &countingVerifier{err: errors.New("bad")}
	h, _, limiter := newMiddleware(t, res, ver)
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "wrong"))
	badCredential := httptest.NewRecorder()
	h.ServeHTTP(badCredential, req)
	for i := 0; i < 10; i++ {
		req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
		req.Header.Set("Authorization", basicHeader("u@x", "wrong"))
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	// After enough failures the limiter must reject without calling
	// the verifier.
	verifierBaseline := ver.calls.Load()
	req = httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "wrong"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	if rec.Body.String() != badCredential.Body.String() {
		t.Fatalf("rate-limit body differs from bad credential: %q vs %q", rec.Body.String(), badCredential.Body.String())
	}
	if rec.Header().Get("WWW-Authenticate") != badCredential.Header().Get("WWW-Authenticate") {
		t.Fatalf("rate-limit challenge differs")
	}
	if rec.Header().Get("Cache-Control") != badCredential.Header().Get("Cache-Control") {
		t.Fatalf("rate-limit cache header differs")
	}
	if rec.Header().Get("Retry-After") != "" {
		t.Fatalf("rate-limit 401 must not expose Retry-After: %q", rec.Header().Get("Retry-After"))
	}
	if ver.calls.Load() != verifierBaseline {
		t.Fatal("verifier called after limiter denied request")
	}
	if !limiter.Allow(net.IPv4(127, 0, 0, 2), "other@x") {
		t.Fatal("limiter must not block unrelated IPs")
	}
	if limiter.Allow(net.IPv4(127, 0, 0, 2), "u@x") {
		t.Fatal("the attacked account must stay locked from other clients")
	}
}

func TestAuthMiddleware_RateLimitSkipsResolver(t *testing.T) {
	cache := newTestCache(t)
	limiter := &recordingLimiter{allow: false}
	res := &stubResolver{accountID: uuid.New(), owner: "u@x", status: AccountStatusActive}
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    res,
		Verifier:    &countingVerifier{},
		Cache:       cache,
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.IPv4(127, 0, 0, 1) }),
	})
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "pw"))
	rec := httptest.NewRecorder()
	mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not run")
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	if res.calls.Load() != 0 {
		t.Fatalf("resolver called after limiter denied request")
	}
}

func TestAuthMiddleware_RejectsMissingClientIP(t *testing.T) {
	cache := newTestCache(t)
	limiter := &recordingLimiter{allow: true}
	res := &stubResolver{accountID: uuid.New(), owner: "u@x", status: AccountStatusActive}
	ver := &countingVerifier{}
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    res,
		Verifier:    ver,
		Cache:       cache,
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return nil }),
	})
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "pw"))
	rec := httptest.NewRecorder()
	mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("next handler should not run")
	})).ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d", rec.Code)
	}
	if res.calls.Load() != 0 || ver.calls.Load() != 0 {
		t.Fatalf("auth should fail closed before resolver/verifier: resolver=%d verifier=%d", res.calls.Load(), ver.calls.Load())
	}
}

func TestAuthMiddleware_RequiresFullConfig(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic for empty config")
		}
	}()
	AuthMiddleware(MiddlewareConfig{})
}

func TestAuthMiddleware_StampsCredentialBytesInContext(t *testing.T) {
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "u@x", status: AccountStatusActive}
	cache, err := NewCredentialCache(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	limiter := methods.NewMemoryRateLimiter()
	var seenPassword string
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    res,
		Verifier:    &countingVerifier{},
		Cache:       cache,
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.IPv4(127, 0, 0, 1) }),
	})
	final := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		pw, ok := CredentialFromContext(r.Context())
		if !ok {
			t.Fatal("credential bytes missing from context")
		}
		seenPassword = string(pw)
	})
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "request-scoped-secret"))
	rec := httptest.NewRecorder()
	mw(final).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if seenPassword != "request-scoped-secret" {
		t.Fatalf("password readback: %q", seenPassword)
	}
}

func TestAuthMiddleware_ZeroesCredentialAfterHandler(t *testing.T) {
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "u@x", status: AccountStatusActive}
	cache, err := NewCredentialCache(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	limiter := methods.NewMemoryRateLimiter()
	var retained []byte
	var retainedCtx context.Context
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    res,
		Verifier:    &countingVerifier{},
		Cache:       cache,
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.IPv4(127, 0, 0, 1) }),
	})
	final := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		pw, ok := CredentialFromContext(r.Context())
		if !ok {
			t.Fatal("credential bytes missing from context")
		}
		// retain the slice past handler return so we can assert the
		// middleware zeroed the backing array.
		retained = pw
		retainedCtx = r.Context()
	})
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "zero-me"))
	rec := httptest.NewRecorder()
	mw(final).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if _, ok := CredentialFromContext(retainedCtx); ok {
		t.Fatal("credential context remained active after handler return")
	}
	for i, b := range retained {
		if b != 0 {
			t.Fatalf("byte %d not zeroed: %v", i, retained)
		}
	}
}

func TestAuthMiddleware_StampsCredentialBytesOnCacheHit(t *testing.T) {
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "u@x", status: AccountStatusActive}
	cache, err := NewCredentialCache(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	limiter := methods.NewMemoryRateLimiter()
	ver := &countingVerifier{}
	var seen []string
	mw := AuthMiddleware(MiddlewareConfig{
		Resolver:    res,
		Verifier:    ver,
		Cache:       cache,
		RateLimiter: limiter,
		IP:          IPResolverFunc(func(*http.Request) net.IP { return net.IPv4(127, 0, 0, 1) }),
	})
	final := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		pw, ok := CredentialFromContext(r.Context())
		if !ok {
			t.Fatal("credential bytes missing from context")
		}
		seen = append(seen, string(pw))
	})
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
		req.Header.Set("Authorization", basicHeader("u@x", "cache-hit-secret"))
		rec := httptest.NewRecorder()
		mw(final).ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d on request %d", rec.Code, i+1)
		}
	}
	if got := ver.calls.Load(); got != 1 {
		t.Fatalf("expected cache hit to skip second verifier call, got %d", got)
	}
	if len(seen) != 2 {
		t.Fatalf("credential captures = %d", len(seen))
	}
	for i, got := range seen {
		if got != "cache-hit-secret" {
			t.Fatalf("credential %d = %q", i, got)
		}
	}
}

func TestCredentialFromContext_AbsentReturnsFalse(t *testing.T) {
	_, ok := CredentialFromContext(context.Background())
	if ok {
		t.Fatal("expected ok=false for empty context")
	}
}

func TestAuthMiddleware_DoesNotLogPassword(t *testing.T) {
	// Smoke check: drive a happy path under a logger that captures
	// all records. Search for the literal "secret-pw" anywhere in
	// the output.
	buf := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{}))
	old := slog.Default()
	slog.SetDefault(logger)
	defer slog.SetDefault(old)
	acc := uuid.New()
	res := &stubResolver{accountID: acc, owner: "u@x", status: AccountStatusActive}
	ver := &countingVerifier{}
	h, _, _ := newMiddleware(t, res, ver)
	req := httptest.NewRequest(http.MethodGet, "/dav/calendar/", nil)
	req.Header.Set("Authorization", basicHeader("u@x", "secret-pw"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if bytes.Contains(buf.Bytes(), []byte("secret-pw")) {
		t.Fatal("password leaked into log buffer")
	}
}
