package methods

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

func newTestLimiter(now *time.Time) *MemoryRateLimiter {
	l := NewMemoryRateLimiter()
	l.now = func() time.Time { return *now }
	return l
}

func failAttempt(t *testing.T, l *MemoryRateLimiter, ip net.IP, account string) {
	t.Helper()
	a, ok := l.Reserve(ip, account)
	if !ok {
		t.Fatalf("reserve %s/%s refused before the failure could be recorded", ip, account)
	}
	a.Fail()
}

// TestMemoryRateLimiterCountsInFlightAttempts proves Reserve counts slots
// that are still in flight: with no failures recorded yet, only
// loginAttemptsBeforeLockout reservations may be outstanding at once.
func TestMemoryRateLimiterCountsInFlightAttempts(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ip := net.ParseIP("203.0.113.9")

	var held []LoginAttempt
	for i := 0; i < loginAttemptsBeforeLockout; i++ {
		a, ok := l.Reserve(ip, fmt.Sprintf("user%d@example.com", i))
		if !ok {
			t.Fatalf("reservation %d refused below the limit", i)
		}
		held = append(held, a)
	}
	if _, ok := l.Reserve(ip, "other@example.com"); ok {
		t.Fatal("reservation past the limit must be refused while earlier attempts are in flight")
	}
	for _, a := range held {
		a.Release()
	}
	if _, ok := l.Reserve(ip, "other@example.com"); !ok {
		t.Fatal("released reservations must free their slots")
	}
}

// TestMemoryRateLimiterSuccessKeepsOtherAccountFailures is the
// interleave bypass: an attacker records failures against a victim,
// logs into a mailbox they own from the same address, and keeps
// guessing. The success must not clear the victim failures.
func TestMemoryRateLimiterSuccessKeepsOtherAccountFailures(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ip := net.ParseIP("203.0.113.9")

	for i := 0; i < loginAttemptsBeforeLockout-1; i++ {
		failAttempt(t, l, ip, "victim@example.com")
	}
	own, ok := l.Reserve(ip, "attacker@example.com")
	if !ok {
		t.Fatal("attacker own-account attempt refused before the limit")
	}
	own.Succeed()
	failAttempt(t, l, ip, "victim@example.com")

	if _, ok := l.Reserve(ip, "victim@example.com"); ok {
		t.Fatal("victim must stay locked after an interleaved success on another account")
	}
	if l.Allow(ip, "victim@example.com") {
		t.Fatal("Allow must report the lockout too")
	}
	if _, ok := l.Reserve(ip, "attacker@example.com"); ok {
		t.Fatal("the client lockout must cover every account from that client")
	}
}

// TestMemoryRateLimiterRecordSuccessKeepsOtherAccountFailures covers
// the reservation-free success path the DAV credential cache uses.
func TestMemoryRateLimiterRecordSuccessKeepsOtherAccountFailures(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ip := net.ParseIP("203.0.113.9")

	for i := 0; i < loginAttemptsBeforeLockout-1; i++ {
		failAttempt(t, l, ip, "victim@example.com")
	}
	l.RecordSuccess(ip, "attacker@example.com")
	failAttempt(t, l, ip, "victim@example.com")
	if l.Allow(ip, "victim@example.com") {
		t.Fatal("RecordSuccess on another account cleared the victim failures")
	}
}

// TestMemoryRateLimiterSuccessClearsOwnFailures keeps the recovery path:
// a user who mistypes their own password and then signs in starts clean.
func TestMemoryRateLimiterSuccessClearsOwnFailures(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ip := net.ParseIP("203.0.113.9")

	for i := 0; i < loginAttemptsBeforeLockout-1; i++ {
		failAttempt(t, l, ip, "user@example.com")
	}
	a, ok := l.Reserve(ip, "User@Example.com ")
	if !ok {
		t.Fatal("reservation refused below the limit")
	}
	a.Succeed()
	for i := 0; i < loginAttemptsBeforeLockout-1; i++ {
		failAttempt(t, l, ip, "user@example.com")
	}
	if !l.Allow(ip, "user@example.com") {
		t.Fatal("own success must clear own failures")
	}
}

// TestMemoryRateLimiterGroupsIPv6By64 proves an attacker cannot reset
// the client counter by rotating through addresses inside one /64.
func TestMemoryRateLimiterGroupsIPv6By64(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)

	for i := 0; i < loginAttemptsBeforeLockout; i++ {
		ip := net.ParseIP(fmt.Sprintf("2001:db8:1:2::%x", i+1))
		failAttempt(t, l, ip, fmt.Sprintf("user%d@example.com", i))
	}
	if _, ok := l.Reserve(net.ParseIP("2001:db8:1:2:ffff:ffff:ffff:ffff"), "fresh@example.com"); ok {
		t.Fatal("a new address in the same /64 must share the lockout")
	}
	if _, ok := l.Reserve(net.ParseIP("2001:db8:1:3::1"), "fresh@example.com"); !ok {
		t.Fatal("a different /64 must not be locked")
	}
}

func TestMemoryRateLimiterIPv4MappedSharesIPv4Counter(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)

	for i := 0; i < loginAttemptsBeforeLockout; i++ {
		failAttempt(t, l, net.ParseIP("198.51.100.4"), fmt.Sprintf("user%d@example.com", i))
	}
	if _, ok := l.Reserve(net.ParseIP("::ffff:198.51.100.4"), "fresh@example.com"); ok {
		t.Fatal("the IPv4-mapped form must share the IPv4 counter")
	}
	if _, ok := l.Reserve(net.ParseIP("198.51.100.5"), "fresh@example.com"); !ok {
		t.Fatal("IPv4 addresses are not grouped")
	}
}

// TestMemoryRateLimiterLocksAccountAcrossClients proves the account
// counter stops a guessing run spread across many client addresses.
func TestMemoryRateLimiterLocksAccountAcrossClients(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)

	for i := 0; i < loginAttemptsBeforeLockout; i++ {
		failAttempt(t, l, net.ParseIP(fmt.Sprintf("198.51.100.%d", i+1)), "victim@example.com")
	}
	if _, ok := l.Reserve(net.ParseIP("203.0.113.200"), "VICTIM@example.com"); ok {
		t.Fatal("the target account must be locked from every client")
	}
	if _, ok := l.Reserve(net.ParseIP("203.0.113.200"), "other@example.com"); !ok {
		t.Fatal("other accounts from a clean client must stay open")
	}
	now = now.Add(loginLockoutWindow + time.Second)
	if _, ok := l.Reserve(net.ParseIP("203.0.113.200"), "victim@example.com"); !ok {
		t.Fatal("the account lockout must lapse after the window")
	}
}

func succeedAttempt(t *testing.T, l *MemoryRateLimiter, ip net.IP, account string) {
	t.Helper()
	a, ok := l.Reserve(ip, account)
	if !ok {
		t.Fatalf("reserve %s/%s refused before the success could be recorded", ip, account)
	}
	a.Succeed()
}

// lockAccountFromStrangers records failures from fresh networks until the
// account lock arms. Failures the test already recorded against the account
// count toward the lock, so fewer strangers may be needed.
func lockAccountFromStrangers(t *testing.T, l *MemoryRateLimiter, account string) {
	t.Helper()
	for i := 0; i < loginAttemptsBeforeLockout; i++ {
		a, ok := l.Reserve(net.ParseIP(fmt.Sprintf("192.0.2.%d", i+1)), account)
		if !ok {
			break
		}
		a.Fail()
	}
	if l.Allow(net.ParseIP("192.0.2.250"), account) {
		t.Fatalf("stranger failures did not lock %s", account)
	}
}

// TestMemoryRateLimiterAccountLockSparesKnownSource is the lockout DoS:
// strangers failing against a mailbox must not lock its owner out of a
// network the owner signed in from before. Unknown networks stay locked.
func TestMemoryRateLimiterAccountLockSparesKnownSource(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	home := net.ParseIP("198.51.100.7")
	succeedAttempt(t, l, home, "user@example.com")

	now = now.Add(24 * time.Hour)
	lockAccountFromStrangers(t, l, "user@example.com")

	if !l.Allow(home, "User@Example.com") {
		t.Fatal("Allow refused the owner's known network during an account lock")
	}
	a, ok := l.Reserve(home, "user@example.com")
	if !ok {
		t.Fatal("Reserve refused the owner's known network during an account lock")
	}
	a.Succeed()
	if l.Allow(net.ParseIP("203.0.113.200"), "user@example.com") {
		t.Fatal("an unknown network must stay subject to the account lock")
	}
	if _, ok := l.Reserve(net.ParseIP("203.0.113.200"), "user@example.com"); ok {
		t.Fatal("an unknown network must stay subject to the account lock")
	}
}

// TestMemoryRateLimiterKnownSourceIsPerAccount: a success on one mailbox
// does not exempt that network from another mailbox's lock.
func TestMemoryRateLimiterKnownSourceIsPerAccount(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ip := net.ParseIP("198.51.100.7")
	succeedAttempt(t, l, ip, "attacker@example.com")
	lockAccountFromStrangers(t, l, "victim@example.com")
	if _, ok := l.Reserve(ip, "victim@example.com"); ok {
		t.Fatal("a success on another mailbox exempted the network from the victim lock")
	}
}

func TestMemoryRateLimiterKnownSourceKeepsOwnClientLimit(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	home := net.ParseIP("198.51.100.7")
	succeedAttempt(t, l, home, "user@example.com")
	for i := 0; i < loginAttemptsBeforeLockout; i++ {
		failAttempt(t, l, home, "user@example.com")
	}
	if _, ok := l.Reserve(home, "user@example.com"); ok {
		t.Fatal("a known network must still hit its own per-network lock")
	}
}

func TestMemoryRateLimiterKnownSourceExpires(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	home := net.ParseIP("198.51.100.7")
	succeedAttempt(t, l, home, "user@example.com")

	now = now.Add(knownSourceTTL + time.Minute)
	lockAccountFromStrangers(t, l, "user@example.com")
	if _, ok := l.Reserve(home, "user@example.com"); ok {
		t.Fatal("a network past the known-source window must be locked like any other")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.known) != 0 {
		t.Fatalf("expired known sources survived the sweep: %d accounts", len(l.known))
	}
}

func TestMemoryRateLimiterKnownSourceGroupsIPv6By64(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	succeedAttempt(t, l, net.ParseIP("2001:db8:1:2::1"), "user@example.com")
	lockAccountFromStrangers(t, l, "user@example.com")
	if _, ok := l.Reserve(net.ParseIP("2001:db8:1:2:ffff::9"), "user@example.com"); !ok {
		t.Fatal("another address in the known /64 must be exempt")
	}
	if _, ok := l.Reserve(net.ParseIP("2001:db8:1:3::1"), "user@example.com"); ok {
		t.Fatal("a different /64 must stay locked")
	}
}

// TestMemoryRateLimiterKnownSourcesAreBounded caps the remembered
// networks per account and drops the least recently successful first.
func TestMemoryRateLimiterKnownSourcesAreBounded(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ipFor := func(i int) net.IP { return net.ParseIP(fmt.Sprintf("198.51.100.%d", i+1)) }
	total := maxKnownSourcesPerAccount + 5
	for i := 0; i < total; i++ {
		now = now.Add(time.Second)
		succeedAttempt(t, l, ipFor(i), "user@example.com")
	}
	l.mu.Lock()
	for _, sources := range l.known {
		if len(sources) > maxKnownSourcesPerAccount {
			l.mu.Unlock()
			t.Fatalf("remembered %d networks, cap %d", len(sources), maxKnownSourcesPerAccount)
		}
	}
	l.mu.Unlock()

	lockAccountFromStrangers(t, l, "user@example.com")
	if _, ok := l.Reserve(ipFor(0), "user@example.com"); ok {
		t.Fatal("the least recent network should have been dropped from the known set")
	}
	if _, ok := l.Reserve(ipFor(total-1), "user@example.com"); !ok {
		t.Fatal("the most recent network must stay known")
	}
}

func TestMemoryRateLimiterFailureDoesNotMarkKnown(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ip := net.ParseIP("198.51.100.7")
	failAttempt(t, l, ip, "user@example.com")
	a, ok := l.Reserve(ip, "user@example.com")
	if !ok {
		t.Fatal("reserve refused below the limit")
	}
	a.Release()
	lockAccountFromStrangers(t, l, "user@example.com")
	if _, ok := l.Reserve(ip, "user@example.com"); ok {
		t.Fatal("failed or released attempts must not make a network known")
	}
}

// TestSessionLoginOwnerSignsInDuringStrangerLockout drives the smart
// lockout through Session/login: the owner's correct password from a
// known network works while strangers keep the mailbox locked.
func TestSessionLoginOwnerSignsInDuringStrangerLockout(t *testing.T) {
	deps, _, _, _, _ := newSessionDeps(t)
	limiter := NewMemoryRateLimiter()
	deps.RateLimiter = limiter
	ip := net.ParseIP("198.51.100.7")
	deps.IPProvider = func(context.Context) net.IP { return ip }
	deps.Mailclient = mailclientFunc(func(_ context.Context, _, password string) error {
		if password == "right" {
			return nil
		}
		return errors.New("imap: NO [AUTHENTICATIONFAILED] Authentication failed.")
	})
	h := SessionLogin(deps)
	if _, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"right"}`)); err != nil {
		t.Fatalf("first login: %v", err)
	}
	lockAccountFromStrangers(t, limiter, "user@example.com")
	if _, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"right"}`)); err != nil {
		t.Fatalf("owner refused from a known network during a stranger lockout: %v", err)
	}
	ip = net.ParseIP("203.0.113.200")
	_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"right"}`))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 429 {
		t.Fatalf("unknown network must stay locked, got %v", err)
	}
}

func TestMemoryRateLimiterReleaseDoesNotCount(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ip := net.ParseIP("203.0.113.9")

	for i := 0; i < 3*loginAttemptsBeforeLockout; i++ {
		a, ok := l.Reserve(ip, "user@example.com")
		if !ok {
			t.Fatalf("release %d was counted as a failure", i)
		}
		a.Release()
	}
}

// TestMemoryRateLimiterAttemptSettlesOnce lets callers defer Release as a
// backstop after Fail or Succeed without double counting.
func TestMemoryRateLimiterAttemptSettlesOnce(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	ip := net.ParseIP("203.0.113.9")

	for i := 0; i < loginAttemptsBeforeLockout-1; i++ {
		a, ok := l.Reserve(ip, "user@example.com")
		if !ok {
			t.Fatalf("reservation %d refused", i)
		}
		a.Fail()
		a.Fail()
		a.Release()
		a.Succeed()
	}
	if !l.Allow(ip, "user@example.com") {
		t.Fatal("repeated settle calls were counted more than once")
	}
	a, ok := l.Reserve(ip, "user@example.com")
	if !ok {
		t.Fatal("in-flight count leaked from repeated settle calls")
	}
	a.Fail()
	if l.Allow(ip, "user@example.com") {
		t.Fatal("fifth failure must lock")
	}
}

// TestMemoryRateLimiterSweepsIdleCounters bounds memory: counters for
// clients and accounts that went quiet are dropped once they can no
// longer affect a decision, even if the same key never returns.
func TestMemoryRateLimiterSweepsIdleCounters(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)

	for i := 0; i < 50; i++ {
		failAttempt(t, l, net.ParseIP(fmt.Sprintf("198.51.100.%d", i+1)), fmt.Sprintf("user%d@example.com", i))
	}
	for i := 0; i < loginAttemptsBeforeLockout; i++ {
		failAttempt(t, l, net.ParseIP("203.0.113.9"), "locked@example.com")
	}
	now = now.Add(2*loginLockoutWindow + time.Second)
	a, ok := l.Reserve(net.ParseIP("192.0.2.1"), "late@example.com")
	if !ok {
		t.Fatal("fresh client refused")
	}
	a.Release()

	l.mu.Lock()
	defer l.mu.Unlock()
	if got := len(l.clients) + len(l.accounts); got != 0 {
		t.Fatalf("idle counters survived the sweep: clients=%d accounts=%d", len(l.clients), len(l.accounts))
	}
}

func TestMemoryRateLimiterAccountKeyIsBounded(t *testing.T) {
	now := time.Now()
	l := newTestLimiter(&now)
	failAttempt(t, l, net.ParseIP("203.0.113.9"), strings.Repeat("a", 1<<16)+"@example.com")

	l.mu.Lock()
	defer l.mu.Unlock()
	for key, b := range l.accounts {
		if len(key) > 64 {
			t.Fatalf("account key stored verbatim: %d bytes", len(key))
		}
		for peer := range b.failures {
			if len(peer) > 64 {
				t.Fatalf("client key too long: %d bytes", len(peer))
			}
		}
	}
	for _, b := range l.clients {
		for peer := range b.failures {
			if len(peer) > 64 {
				t.Fatalf("account key stored verbatim in client counter: %d bytes", len(peer))
			}
		}
	}
}

// TestSessionLoginConcurrentAttemptsCannotOutrunLimiter fires 20 logins
// at once against an IMAP dial that blocks. Only the reserved slots may
// reach IMAP; the rest are refused before dialing.
func TestSessionLoginConcurrentAttemptsCannotOutrunLimiter(t *testing.T) {
	deps, _, _, _, _ := newSessionDeps(t)
	deps.RateLimiter = NewMemoryRateLimiter()
	var dials atomic.Int32
	release := make(chan struct{})
	deps.Mailclient = mailclientFunc(func(ctx context.Context, _, _ string) error {
		dials.Add(1)
		select {
		case <-release:
			return errors.New("imap: NO [AUTHENTICATIONFAILED] Authentication failed.")
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	h := SessionLogin(deps)

	const n = 20
	var wg sync.WaitGroup
	var returned atomic.Int32
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := h(context.Background(), json.RawMessage(fmt.Sprintf(`{"email":"user@example.com","password":"guess-%d"}`, i)))
			returned.Add(1)
			errs <- err
		}(i)
	}

	deadline := time.Now().Add(10 * time.Second)
	for int(dials.Load()+returned.Load()) < n {
		if time.Now().After(deadline) {
			close(release)
			wg.Wait()
			t.Fatalf("requests neither dialed nor returned: dials=%d returned=%d", dials.Load(), returned.Load())
		}
		time.Sleep(time.Millisecond)
	}
	gotDials := dials.Load()
	close(release)
	wg.Wait()
	close(errs)

	if gotDials > loginAttemptsBeforeLockout {
		t.Fatalf("%d concurrent logins reached IMAP, want at most %d", gotDials, loginAttemptsBeforeLockout)
	}
	var limited int
	for err := range errs {
		var p *wmhttp.Problem
		if !errors.As(err, &p) {
			t.Fatalf("expected a problem, got %v", err)
		}
		if p.Status == 429 {
			limited++
		}
	}
	if limited != n-int(gotDials) {
		t.Fatalf("rate-limited responses = %d, want %d", limited, n-int(gotDials))
	}

	before := dials.Load()
	_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"one-more"}`))
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 429 {
		t.Fatalf("expected lockout after the burst, got %v", err)
	}
	if dials.Load() != before {
		t.Fatal("locked-out login reached IMAP")
	}
}

// TestSessionLoginSuccessDoesNotClearVictimFailures drives the
// interleave bypass through the handler: failures against a victim,
// one real login on the attacker's own mailbox, one more failure.
func TestSessionLoginSuccessDoesNotClearVictimFailures(t *testing.T) {
	deps, _, _, _, _ := newSessionDeps(t)
	deps.RateLimiter = NewMemoryRateLimiter()
	deps.AccountLookup = accountLookupFunc(func(email string) (uuid.UUID, string) {
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte(email)), email
	})
	deps.Mailclient = mailclientFunc(func(_ context.Context, email, password string) error {
		if email == "attacker@example.com" && password == "own-password" {
			return nil
		}
		return errors.New("imap: NO [AUTHENTICATIONFAILED] Authentication failed.")
	})
	h := SessionLogin(deps)
	login := func(email, password string) error {
		_, err := h(context.Background(), json.RawMessage(fmt.Sprintf(`{"email":%q,"password":%q}`, email, password)))
		return err
	}

	for i := 0; i < loginAttemptsBeforeLockout-1; i++ {
		if err := login("victim@example.com", fmt.Sprintf("guess-%d", i)); err == nil {
			t.Fatal("wrong password accepted")
		}
	}
	if err := login("attacker@example.com", "own-password"); err != nil {
		t.Fatalf("attacker own login: %v", err)
	}
	if err := login("victim@example.com", "guess-last"); err == nil {
		t.Fatal("wrong password accepted")
	}
	err := login("victim@example.com", "guess-after")
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 429 {
		t.Fatalf("victim must stay locked, got %v", err)
	}
}

func TestSessionLoginReleasesSlotOnBackendError(t *testing.T) {
	deps, _, mc, _, _ := newSessionDeps(t)
	deps.RateLimiter = NewMemoryRateLimiter()
	mc.err = errors.New("dial tcp 192.0.2.10:993: connect: connection refused")
	h := SessionLogin(deps)

	for i := 0; i < 3*loginAttemptsBeforeLockout; i++ {
		_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"secret"}`))
		var p *wmhttp.Problem
		if !errors.As(err, &p) || p.Status != 500 {
			t.Fatalf("attempt %d: expected backend error, got %v", i, err)
		}
	}
}

type accountLookupFunc func(email string) (uuid.UUID, string)

func (f accountLookupFunc) FindByEmail(_ context.Context, email string) (uuid.UUID, string, uuid.UUID, error) {
	id, owner := f(email)
	return id, owner, uuid.New(), nil
}
