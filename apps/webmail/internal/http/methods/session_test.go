package methods

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// fakeSessions is a in-memory SessionService that records every Login /
// Logout call so the tests can assert on the inputs the handler builds.
type fakeSessions struct {
	mu          sync.Mutex
	loginCalls  []SessionLoginInput
	loginErr    error
	loginOut    SessionLoginOutput
	logoutCalls []uuid.UUID
	logoutErr   error
}

func (f *fakeSessions) Login(_ context.Context, in SessionLoginInput) (SessionLoginOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loginCalls = append(f.loginCalls, in)
	if f.loginErr != nil {
		return SessionLoginOutput{}, f.loginErr
	}
	out := f.loginOut
	if out.SessionID == uuid.Nil {
		out.SessionID = uuid.New()
	}
	if out.CSRFToken == "" {
		out.CSRFToken = "csrf-token"
	}
	if out.ExpiresAt.IsZero() {
		out.ExpiresAt = time.Now().Add(time.Hour)
	}
	return out, nil
}

func (f *fakeSessions) Logout(_ context.Context, id uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logoutCalls = append(f.logoutCalls, id)
	return f.logoutErr
}

// fakeMailclient records the Dial credentials so the test can verify
// that the handler forwards the lookup-resolved owner email, not the
// raw login email the user typed. The err field lets tests simulate an
// IMAP credential rejection.
type fakeMailclient struct {
	mu    sync.Mutex
	calls []struct{ Email, Password string }
	err   error
}

func (f *fakeMailclient) Dial(_ context.Context, email, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, struct{ Email, Password string }{email, password})
	return f.err
}

type mailclientFunc func(context.Context, string, string) error

func (f mailclientFunc) Dial(ctx context.Context, email, password string) error {
	return f(ctx, email, password)
}

// fakeAccounts is the AccountLookup stub. Setting accountID to uuid.Nil
// or returning an empty owner exercises the boundary-check paths.
type fakeAccounts struct {
	authVersion uuid.UUID
	accountID   uuid.UUID
	owner       string
	err         error
}

func (f fakeAccounts) FindByEmail(_ context.Context, _ string) (uuid.UUID, string, uuid.UUID, error) {
	return f.accountID, f.owner, f.authVersion, f.err
}

// fakeAudit captures every Record call so the tests can assert on the
// action and the per-event details the handler emits. Errors are
// swallowed by the production code; tests still observe the call.
type fakeAudit struct {
	mu     sync.Mutex
	events []AuditEvent
	err    error
}

func (f *fakeAudit) Record(_ context.Context, ev AuditEvent) error {
	if f.err != nil {
		return f.err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	return nil
}

func (f *fakeAudit) actions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.events))
	for _, ev := range f.events {
		out = append(out, ev.Action)
	}
	return out
}

// stubLimiter is a hand-driven RateLimiter so the test can flip the
// reservation verdict and observe how each attempt settles without time
// mocking.
type stubLimiter struct {
	mu              sync.Mutex
	allow           bool
	failureCalls    int
	successCalls    int
	releaseCalls    int
	recordedIPs     []string
	reservedAccount []string
}

func newStubLimiter(allow bool) *stubLimiter {
	return &stubLimiter{allow: allow}
}

func (l *stubLimiter) Allow(_ net.IP, _ string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.allow
}

func (l *stubLimiter) Reserve(ip net.IP, account string) (LoginAttempt, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.allow {
		return nil, false
	}
	l.reservedAccount = append(l.reservedAccount, account)
	return &stubAttempt{limiter: l, ip: ip}, true
}

func (l *stubLimiter) RecordSuccess(_ net.IP, _ string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.successCalls++
}

type stubAttempt struct {
	limiter *stubLimiter
	ip      net.IP
	settled bool
}

func (a *stubAttempt) Fail() {
	a.limiter.mu.Lock()
	defer a.limiter.mu.Unlock()
	if a.settled {
		return
	}
	a.settled = true
	a.limiter.failureCalls++
	a.limiter.recordedIPs = append(a.limiter.recordedIPs, a.ip.String())
}

func (a *stubAttempt) Succeed() {
	a.limiter.mu.Lock()
	defer a.limiter.mu.Unlock()
	if a.settled {
		return
	}
	a.settled = true
	a.limiter.successCalls++
}

func (a *stubAttempt) Release() {
	a.limiter.mu.Lock()
	defer a.limiter.mu.Unlock()
	if a.settled {
		return
	}
	a.settled = true
	a.limiter.releaseCalls++
}

// fakeIdentities, fakePrefs, fakeFolders are the Session/me collaborators.
type fakeIdentities struct {
	items []any
	err   error
}

func (f fakeIdentities) ListIdentities(_ context.Context, _ uuid.UUID) ([]any, error) {
	return f.items, f.err
}

type fakePrefs struct {
	values map[string]any
	err    error
}

func (f fakePrefs) ListPrefs(_ context.Context, _ uuid.UUID) (map[string]any, error) {
	return f.values, f.err
}

type fakeFolders struct {
	values map[string]any
	err    error
}

func (f fakeFolders) ListSpecialFolders(_ context.Context) (map[string]any, error) {
	return f.values, f.err
}

func newSessionDeps(t *testing.T) (SessionDeps, *fakeSessions, *fakeMailclient, *fakeAudit, *stubLimiter) {
	t.Helper()
	sessions := &fakeSessions{loginOut: SessionLoginOutput{SessionID: uuid.New(), CSRFToken: "csrf-token", ExpiresAt: time.Now().Add(time.Hour)}}
	mailclient := &fakeMailclient{}
	audit := &fakeAudit{}
	limiter := newStubLimiter(true)
	deps := SessionDeps{
		Sessions:          sessions,
		Mailclient:        mailclient,
		AccountLookup:     fakeAccounts{accountID: uuid.New(), authVersion: uuid.New(), owner: "user@example.com"},
		Audit:             audit,
		RateLimiter:       limiter,
		IPProvider:        func(_ context.Context) net.IP { return net.ParseIP("203.0.113.7") },
		UserAgentProvider: func(_ context.Context) string { return "go-test" },
		IdentityLister:    fakeIdentities{items: []any{}},
		PrefLister:        fakePrefs{values: map[string]any{}},
		FolderLister:      fakeFolders{values: map[string]any{}},
	}
	return deps, sessions, mailclient, audit, limiter
}

func TestSessionLoginCarriesRevocationVersion(t *testing.T) {
	deps, sessions, _, _, _ := newSessionDeps(t)
	version := deps.AccountLookup.(fakeAccounts).authVersion
	_, err := SessionLogin(deps)(t.Context(), json.RawMessage(`{"email":"user@example.com","password":"test-password"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions.loginCalls) != 1 || sessions.loginCalls[0].AuthVersion != version {
		t.Fatal("session creation did not receive the lookup's revocation version")
	}
}

func TestSessionLoginRejectsMissingRevocationVersion(t *testing.T) {
	deps, sessions, mailclient, _, _ := newSessionDeps(t)
	deps.AccountLookup = fakeAccounts{accountID: uuid.New(), owner: "user@example.com"}
	_, err := SessionLogin(deps)(t.Context(), json.RawMessage(`{"email":"user@example.com","password":"test-password"}`))
	var problem *wmhttp.Problem
	if !errors.As(err, &problem) || problem.Status != 401 {
		t.Fatalf("expected authentication rejection, got %v", err)
	}
	if len(mailclient.calls) != 0 || len(sessions.loginCalls) != 0 {
		t.Fatal("an unversioned lookup reached authentication or session creation")
	}
}

func TestSessionLoginReportsRevocationAsAuthenticationFailure(t *testing.T) {
	deps, sessions, _, audit, _ := newSessionDeps(t)
	sessions.loginErr = ErrLoginRevoked
	out, err := SessionLogin(deps)(t.Context(), json.RawMessage(`{"email":"user@example.com","password":"test-password"}`))
	var problem *wmhttp.Problem
	if !errors.As(err, &problem) || problem.Status != 401 || out != nil {
		t.Fatalf("expected authentication rejection, got %v, %v", out, err)
	}
	for _, action := range audit.actions() {
		if action == "webmail.login.success" {
			t.Fatal("revoked login was audited as a success")
		}
	}
}

// TestSessionLoginStampsServerAttemptID: the IMAP dial and the session
// create share one server-generated attempt id, fresh for every login,
// which keys the connection handoff instead of a client request id.
func TestSessionLoginStampsServerAttemptID(t *testing.T) {
	deps, _, _, _, _ := newSessionDeps(t)
	var dialIDs []string
	deps.Mailclient = mailclientFunc(func(ctx context.Context, _, _ string) error {
		dialIDs = append(dialIDs, LoginAttemptID(ctx))
		return nil
	})
	sessions := &attemptRecordingSessions{}
	deps.Sessions = sessions
	h := SessionLogin(deps)
	for i := 0; i < 2; i++ {
		if _, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"hunter2"}`)); err != nil {
			t.Fatalf("login %d: %v", i, err)
		}
	}
	if len(dialIDs) != 2 || len(sessions.ids) != 2 {
		t.Fatalf("dial ids %v, session ids %v", dialIDs, sessions.ids)
	}
	for i := range dialIDs {
		if dialIDs[i] == "" || dialIDs[i] != sessions.ids[i] {
			t.Fatalf("login %d: dial id %q, session id %q", i, dialIDs[i], sessions.ids[i])
		}
	}
	if dialIDs[0] == dialIDs[1] {
		t.Fatal("two logins reused one attempt id")
	}
}

type attemptRecordingSessions struct {
	fakeSessions
	ids []string
}

func (s *attemptRecordingSessions) Login(ctx context.Context, in SessionLoginInput) (SessionLoginOutput, error) {
	s.ids = append(s.ids, LoginAttemptID(ctx))
	return s.fakeSessions.Login(ctx, in)
}

// TestSessionLoginHappyPath verifies that the handler:
//   - lowercases + trims the email before lookup
//   - forwards the lookup-resolved owner email (not the raw user input)
//     to both the mail client and the session service
//   - returns the marker payload the HTTP outer layer needs to write
//     cookies
//   - records exactly one webmail.login.success audit event
func TestSessionLoginHappyPath(t *testing.T) {
	deps, sessions, mc, audit, limiter := newSessionDeps(t)
	deps.AccountLookup = fakeAccounts{accountID: uuid.New(), authVersion: uuid.New(), owner: "user@example.com"}
	h := SessionLogin(deps)

	raw := json.RawMessage(`{"email":"  User@Example.COM ","password":"hunter2","remember":true}`)
	out, err := h(context.Background(), raw)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	body, ok := out.(SessionLoginOut)
	if !ok {
		t.Fatalf("expected SessionLoginOut, got %T", out)
	}
	if body.SessionState == "" || body.CSRFToken == "" {
		t.Fatalf("missing marker fields: %+v", body)
	}
	if body.Email != "user@example.com" {
		t.Fatalf("expected owner email in response, got %q", body.Email)
	}
	if len(body.Capabilities) == 0 || body.Capabilities[0] != CapabilityCore {
		t.Fatalf("expected core capability, got %v", body.Capabilities)
	}
	if len(mc.calls) != 1 {
		t.Fatalf("expected 1 IMAP dial, got %d", len(mc.calls))
	}
	if mc.calls[0].Email != "user@example.com" || mc.calls[0].Password != "hunter2" {
		t.Fatalf("dial got %+v", mc.calls[0])
	}
	if len(sessions.loginCalls) != 1 {
		t.Fatalf("expected 1 session create, got %d", len(sessions.loginCalls))
	}
	if !sessions.loginCalls[0].Remember {
		t.Fatal("expected Remember=true passed through")
	}
	if got := audit.actions(); len(got) != 1 || got[0] != "webmail.login.success" {
		t.Fatalf("expected one login.success audit event, got %v", got)
	}
	if limiter.failureCalls != 0 {
		t.Fatalf("expected no limiter failures on happy path, got %d", limiter.failureCalls)
	}
	if limiter.successCalls != 1 {
		t.Fatalf("expected limiter success reset on happy path, got %d", limiter.successCalls)
	}
}

// TestSessionLoginMissingCredentials proves the wire-shape validation
// runs BEFORE the rate limiter and the account lookup so empty
// credentials never burn a limiter slot.
func TestSessionLoginMissingCredentials(t *testing.T) {
	deps, sessions, mc, audit, limiter := newSessionDeps(t)
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`{"email":"","password":""}`))
	if err == nil {
		t.Fatal("expected error on empty credentials")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 {
		t.Fatalf("expected 401 problem, got %v", err)
	}
	if len(sessions.loginCalls) != 0 || len(mc.calls) != 0 || limiter.failureCalls != 0 {
		t.Fatalf("collaborators should not be hit: sessions=%d mc=%d failures=%d", len(sessions.loginCalls), len(mc.calls), limiter.failureCalls)
	}
	if len(audit.events) != 0 {
		t.Fatalf("missing-credentials should not audit: %v", audit.actions())
	}
}

// TestSessionLoginRateLimited verifies that the limiter veto short-
// circuits before AccountLookup runs, and that the lockout emits a
// dedicated locked_out audit event.
func TestSessionLoginRateLimited(t *testing.T) {
	deps, sessions, mc, audit, _ := newSessionDeps(t)
	deps.RateLimiter = newStubLimiter(false)
	deps.AccountLookup = fakeAccounts{accountID: uuid.Nil, err: errors.New("should not be called")}
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"x"}`))
	if err == nil {
		t.Fatal("expected rate-limit error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 429 || p.Type != problemRateLimited {
		t.Fatalf("expected 429 problem, got %v", err)
	}
	if len(sessions.loginCalls) != 0 || len(mc.calls) != 0 {
		t.Fatalf("downstream collaborators should not be hit: sessions=%d mc=%d", len(sessions.loginCalls), len(mc.calls))
	}
	actions := audit.actions()
	if len(actions) != 1 || actions[0] != "webmail.login.locked_out" {
		t.Fatalf("expected one locked_out event, got %v", actions)
	}
}

func TestSessionLoginRequiresClientIP(t *testing.T) {
	deps, sessions, mc, audit, _ := newSessionDeps(t)
	deps.IPProvider = func(_ context.Context) net.IP { return nil }
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"x"}`))
	if err == nil {
		t.Fatal("expected missing-IP error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if len(sessions.loginCalls) != 0 || len(mc.calls) != 0 || len(audit.events) != 0 {
		t.Fatalf("collaborators should not be hit: sessions=%d mc=%d audit=%d", len(sessions.loginCalls), len(mc.calls), len(audit.events))
	}
}

func TestSessionLoginAuditFailureRollsBackSession(t *testing.T) {
	deps, sessions, _, audit, limiter := newSessionDeps(t)
	sessionID := uuid.New()
	sessions.loginOut.SessionID = sessionID
	audit.err = errors.New("audit down")
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"hunter2"}`))
	if err == nil {
		t.Fatal("expected audit error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 problem, got %v", err)
	}
	if len(sessions.logoutCalls) != 1 || sessions.logoutCalls[0] != sessionID {
		t.Fatalf("expected rollback logout for %s, got %v", sessionID, sessions.logoutCalls)
	}
	if limiter.successCalls != 0 {
		t.Fatalf("success counter should not reset when audit fails, got %d", limiter.successCalls)
	}
}

// TestSessionLoginAccountNotFoundRejectsNilUUID enforces the explicit
// uuid.Nil reject: a buggy AccountLookup that returns (uuid.Nil, "", nil)
// must NOT be treated as a successful lookup. The handler must instead
// record a login.failure and abort.
func TestSessionLoginAccountNotFoundRejectsNilUUID(t *testing.T) {
	deps, sessions, mc, audit, limiter := newSessionDeps(t)
	// Simulate a buggy lookup: no error, but nil id + empty owner.
	deps.AccountLookup = fakeAccounts{accountID: uuid.Nil, owner: "", err: nil}
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`{"email":"ghost@example.com","password":"x"}`))
	if err == nil {
		t.Fatal("expected rejection on nil account id")
	}
	if len(sessions.loginCalls) != 0 || len(mc.calls) != 0 {
		t.Fatalf("downstream collaborators should not be hit: sessions=%d mc=%d", len(sessions.loginCalls), len(mc.calls))
	}
	if limiter.failureCalls != 1 {
		t.Fatalf("expected one limiter failure recorded, got %d", limiter.failureCalls)
	}
	actions := audit.actions()
	if len(actions) != 1 || actions[0] != "webmail.login.failure" {
		t.Fatalf("expected one login.failure event, got %v", actions)
	}
}

func TestSessionLoginAccountLookupErrorDoesNotRecordLimiterFailure(t *testing.T) {
	deps, sessions, mc, _, limiter := newSessionDeps(t)
	deps.AccountLookup = fakeAccounts{accountID: uuid.New(), authVersion: uuid.New(), owner: "user@example.com", err: errors.New("database unavailable")}
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"x"}`))
	if err == nil {
		t.Fatal("expected account lookup backend error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 || p.Type != wmhttp.ProblemInternal {
		t.Fatalf("expected 500 internal problem, got %v", err)
	}
	if p.Title != "store-error" {
		t.Fatalf("expected store-error title, got %q", p.Title)
	}
	if len(sessions.loginCalls) != 0 || len(mc.calls) != 0 {
		t.Fatalf("downstream collaborators should not be hit: sessions=%d mc=%d", len(sessions.loginCalls), len(mc.calls))
	}
	if limiter.failureCalls != 0 {
		t.Fatalf("backend lookup errors must not record limiter failures, got %d", limiter.failureCalls)
	}
}

func TestSessionLoginIMAPTransportErrorDoesNotRecordLimiterFailure(t *testing.T) {
	deps, sessions, mc, audit, limiter := newSessionDeps(t)
	mc.err = errors.New("dial tcp 203.0.113.10:993: connect: connection refused")
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"secret"}`))
	if err == nil {
		t.Fatal("expected IMAP transport error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 || p.Type != wmhttp.ProblemInternal {
		t.Fatalf("expected 500 internal problem, got %v", err)
	}
	if p.Title != "imap-store-error" {
		t.Fatalf("expected imap-store-error title, got %q", p.Title)
	}
	if len(sessions.loginCalls) != 0 {
		t.Fatalf("expected no session create on IMAP transport error, got %d", len(sessions.loginCalls))
	}
	if limiter.failureCalls != 0 {
		t.Fatalf("transport errors must not record limiter failures, got %d", limiter.failureCalls)
	}
	if len(audit.events) != 0 {
		t.Fatalf("transport errors should not emit auth audit events, got %v", audit.actions())
	}
}

func TestSessionLoginIMAPDialTimeoutBoundsBlockedDial(t *testing.T) {
	deps, sessions, _, audit, limiter := newSessionDeps(t)
	dialCalls := make(chan struct{}, 1)
	dialErr := make(chan error, 1)
	deps.Mailclient = mailclientFunc(func(ctx context.Context, _, _ string) error {
		dialCalls <- struct{}{}
		<-ctx.Done()
		err := ctx.Err()
		dialErr <- err
		return err
	})
	h := SessionLogin(deps)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type handlerResult struct {
		out any
		err error
	}
	done := make(chan handlerResult, 1)
	start := time.Now()
	go func() {
		out, err := h(ctx, json.RawMessage(`{"email":"user@example.com","password":"secret"}`))
		done <- handlerResult{out: out, err: err}
	}()

	var got handlerResult
	select {
	case got = <-done:
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("Session/login did not return within 30s for a blocked IMAP dial")
	}
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Fatalf("Session/login returned after %s, want under 30s", elapsed)
	}
	if got.err == nil {
		t.Fatalf("expected blocked IMAP dial to return an error, got output %+v", got.out)
	}
	var p *wmhttp.Problem
	if !errors.As(got.err, &p) || p.Status != 500 || p.Type != wmhttp.ProblemInternal {
		t.Fatalf("expected 500 internal problem, got %v", got.err)
	}
	if p.Title != "imap-store-error" {
		t.Fatalf("expected imap-store-error title, got %q", p.Title)
	}
	select {
	case <-dialCalls:
	default:
		t.Fatal("expected IMAP dial to be attempted")
	}
	select {
	case err := <-dialErr:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected IMAP dial context deadline, got %v", err)
		}
	default:
		t.Fatal("expected IMAP dial to observe context cancellation")
	}
	if len(sessions.loginCalls) != 0 {
		t.Fatalf("expected no session create on IMAP timeout, got %d", len(sessions.loginCalls))
	}
	if limiter.failureCalls != 0 {
		t.Fatalf("IMAP timeouts must not record limiter failures, got %d", limiter.failureCalls)
	}
	if len(audit.events) != 0 {
		t.Fatalf("IMAP timeouts should not emit auth audit events, got %v", audit.actions())
	}
}

func TestSessionLoginIMAPAuthRejectionRecordsLimiterFailure(t *testing.T) {
	deps, sessions, mc, audit, limiter := newSessionDeps(t)
	mc.err = errors.New("authentication failed")
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`{"email":"user@example.com","password":"wrong"}`))
	if err == nil {
		t.Fatal("expected IMAP-failure error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != wmhttp.ProblemInvalidArgs || !strings.Contains(strings.ToLower(p.Detail), "invalid credentials") {
		t.Fatalf("expected generic invalid-credentials problem, got %v", err)
	}
	if len(sessions.loginCalls) != 0 {
		t.Fatalf("expected no session create on IMAP failure, got %d", len(sessions.loginCalls))
	}
	if limiter.failureCalls != 1 {
		t.Fatalf("expected one limiter failure recorded, got %d", limiter.failureCalls)
	}
	if len(audit.events) != 1 || audit.events[0].Action != "webmail.login.failure" {
		t.Fatalf("expected login.failure event, got %v", audit.actions())
	}
	if audit.events[0].Details["reason"] != "imap-auth" {
		t.Fatalf("expected imap-auth audit reason, got %+v", audit.events[0].Details)
	}
}

func TestSessionLoginBadJSON(t *testing.T) {
	deps, _, _, _, _ := newSessionDeps(t)
	h := SessionLogin(deps)

	_, err := h(context.Background(), json.RawMessage(`not json`))
	if err == nil {
		t.Fatal("expected decode error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 400 {
		t.Fatalf("expected 400 problem, got %v", err)
	}
}

func TestSessionLoginMissingCollaborator(t *testing.T) {
	// Wiring-bug branch: with no Sessions provider, the constructor
	// returns a stub handler that always emits an internal problem.
	h := SessionLogin(SessionDeps{})
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected wiring error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 500 {
		t.Fatalf("expected 500 wiring problem, got %v", err)
	}
}

// TestSessionLogoutHappyPath logs a session out and verifies the
// ClearSession marker is true, the session id is forwarded, and one
// webmail.logout audit event lands.
func TestSessionLogoutHappyPath(t *testing.T) {
	deps, sessions, _, audit, _ := newSessionDeps(t)
	h := SessionLogout(deps)
	sessID := uuid.New()
	ctx := contextWithSession(t, session.Session{ID: sessID, OwnerEmail: "user@example.com", IP: net.ParseIP("203.0.113.7")})
	out, err := h(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	body, ok := out.(SessionLogoutOut)
	if !ok || !body.ClearSession || !body.OK {
		t.Fatalf("expected ClearSession+OK output, got %+v", out)
	}
	if len(sessions.logoutCalls) != 1 || sessions.logoutCalls[0] != sessID {
		t.Fatalf("expected logout for %s, got %v", sessID, sessions.logoutCalls)
	}
	if !containsString(audit.actions(), "webmail.logout") {
		t.Fatalf("expected webmail.logout audit, got %v", audit.actions())
	}
}

func TestSessionLogoutAuditsRequestIP(t *testing.T) {
	deps, _, _, audit, _ := newSessionDeps(t)
	deps.IPProvider = func(_ context.Context) net.IP { return net.ParseIP("198.51.100.12") }
	h := SessionLogout(deps)
	sessID := uuid.New()
	ctx := contextWithSession(t, session.Session{ID: sessID, OwnerEmail: "user@example.com", IP: net.ParseIP("203.0.113.7")})

	_, err := h(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("logout: %v", err)
	}
	if len(audit.events) != 1 {
		t.Fatalf("expected one audit event, got %d", len(audit.events))
	}
	if audit.events[0].IPAddress != "198.51.100.12" {
		t.Fatalf("expected request IP in audit row, got %q", audit.events[0].IPAddress)
	}
}

func TestSessionLogoutMissingSession(t *testing.T) {
	deps, _, _, _, _ := newSessionDeps(t)
	h := SessionLogout(deps)
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 problem, got %v", err)
	}
}

func TestSessionLogoutAuditFailureStillClearsSession(t *testing.T) {
	// The session row is already deleted, so a failed audit write must not
	// block the ClearSession marker — otherwise the browser keeps a cookie
	// for a session that no longer exists. Audit failure is logged, not
	// surfaced.
	deps, sessions, _, audit, _ := newSessionDeps(t)
	audit.err = errors.New("audit down")
	h := SessionLogout(deps)
	sessID := uuid.New()
	ctx := contextWithSession(t, session.Session{ID: sessID, OwnerEmail: "user@example.com", IP: net.ParseIP("203.0.113.7")})

	res, err := h(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("logout must succeed despite audit failure, got %v", err)
	}
	out, ok := res.(SessionLogoutOut)
	if !ok || !out.ClearSession || !out.OK {
		t.Fatalf("expected ClearSession+OK output, got %#v", res)
	}
	if len(sessions.logoutCalls) != 1 || sessions.logoutCalls[0] != sessID {
		t.Fatalf("expected the session to be deleted, got %v", sessions.logoutCalls)
	}
}

func TestSessionMeHappyPath(t *testing.T) {
	deps, _, _, _, _ := newSessionDeps(t)
	deps.IdentityLister = fakeIdentities{items: []any{map[string]any{"id": "id-1", "from_email": "user@example.com"}}}
	deps.PrefLister = fakePrefs{values: map[string]any{"display.density": "compact"}}
	deps.FolderLister = fakeFolders{values: map[string]any{"inbox": "INBOX", "sent": "Sent"}}
	h := SessionMe(deps)
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: uuid.New(), OwnerEmail: "user@example.com"})
	out, err := h(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("me: %v", err)
	}
	body, ok := out.(SessionMeOut)
	if !ok {
		t.Fatalf("expected SessionMeOut, got %T", out)
	}
	if body.Email != "user@example.com" {
		t.Fatalf("expected owner email, got %q", body.Email)
	}
	if len(body.Identities) != 1 {
		t.Fatalf("expected 1 identity, got %d", len(body.Identities))
	}
	if body.Prefs["display.density"] != "compact" {
		t.Fatalf("missing pref: %+v", body.Prefs)
	}
	if body.SpecialFolders["inbox"] != "INBOX" {
		t.Fatalf("missing folder map: %+v", body.SpecialFolders)
	}
	if len(body.Capabilities) == 0 || body.Capabilities[0] != CapabilityCore {
		t.Fatalf("expected core capability, got %v", body.Capabilities)
	}
}

func TestSessionMeReissuesCSRFTokenFromSession(t *testing.T) {
	// Regression for the deep-link hard-refresh bug: Session/me must echo
	// the session's bound CSRF token + expiry so the HTTP layer can
	// re-mint the readable csrf cookie without forcing a re-login.
	deps, _, _, _, _ := newSessionDeps(t)
	deps.IdentityLister = fakeIdentities{items: []any{}}
	deps.PrefLister = fakePrefs{values: map[string]any{}}
	deps.FolderLister = fakeFolders{values: map[string]any{}}
	h := SessionMe(deps)
	expiry := time.Now().Add(2 * time.Hour)
	ctx := contextWithSession(t, session.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		CSRFToken:      "bound-token-789",
		ExpiresAt:      expiry,
	})
	out, err := h(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("me: %v", err)
	}
	body, ok := out.(SessionMeOut)
	if !ok {
		t.Fatalf("expected SessionMeOut, got %T", out)
	}
	if body.CSRFToken != "bound-token-789" {
		t.Fatalf("csrf token = %q, want bound-token-789", body.CSRFToken)
	}
	if !body.ExpiresAt.Equal(expiry.UTC()) {
		t.Fatalf("expires_at = %s, want %s", body.ExpiresAt, expiry.UTC())
	}
}

func TestSessionMeMissingSession(t *testing.T) {
	deps, _, _, _, _ := newSessionDeps(t)
	h := SessionMe(deps)
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated error")
	}
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 401 || p.Type != problemUnauthenticated {
		t.Fatalf("expected 401 problem, got %v", err)
	}
}

// TestMemoryRateLimiter walks the limiter through five failures, a
// lockout, and the post-window recovery. The clock is mocked so the
// test is deterministic.
func TestMemoryRateLimiter(t *testing.T) {
	now := time.Now()
	l := NewMemoryRateLimiter()
	l.now = func() time.Time { return now }
	ip := net.ParseIP("203.0.113.9")
	const account = "user@example.com"

	if !l.Allow(ip, account) {
		t.Fatal("fresh limiter should allow")
	}
	for i := 0; i < 4; i++ {
		failAttempt(t, l, ip, account)
	}
	if !l.Allow(ip, account) {
		t.Fatal("4 failures should still allow (threshold is 5)")
	}
	success, ok := l.Reserve(ip, account)
	if !ok {
		t.Fatal("4 failures should still reserve (threshold is 5)")
	}
	success.Succeed()
	for i := 0; i < 4; i++ {
		failAttempt(t, l, ip, account)
	}
	if !l.Allow(ip, account) {
		t.Fatal("success should reset stale failures before later typos")
	}
	failAttempt(t, l, ip, account)
	if l.Allow(ip, account) {
		t.Fatal("5th failure should arm the lockout")
	}
	// Step forward past the lockout window; Allow must return true and
	// drop the counters so the next failure starts fresh.
	now = now.Add(2 * time.Minute)
	if !l.Allow(ip, account) {
		t.Fatal("post-lockout Allow should return true")
	}
	failAttempt(t, l, ip, account)
	if !l.Allow(ip, account) {
		t.Fatal("single failure after window should still allow")
	}
}

func TestMemoryRateLimiterStaleFailuresDoNotTripLockout(t *testing.T) {
	now := time.Now()
	l := NewMemoryRateLimiter()
	l.now = func() time.Time { return now }
	ip := net.ParseIP("203.0.113.9")
	const account = "user@example.com"

	for i := 0; i < 4; i++ {
		failAttempt(t, l, ip, account)
	}
	now = now.Add(2 * time.Minute)
	failAttempt(t, l, ip, account)
	if !l.Allow(ip, account) {
		t.Fatal("single failure after a stale counter should not lock out")
	}
	if got := l.clients[clientKey(ip)].total; got != 1 {
		t.Fatalf("stale failure counter should reset before incrementing, got %d", got)
	}
}

func TestMemoryRateLimiterIgnoresNilIP(t *testing.T) {
	l := NewMemoryRateLimiter()
	if !l.Allow(nil, "user@example.com") {
		t.Fatal("nil IP should always be allowed (no key to track)")
	}
	// A failure with a nil IP must not create a client counter; an
	// in-memory key of "<nil>" would let an attacker share a counter
	// across unrelated clients.
	a, ok := l.Reserve(nil, "user@example.com")
	if !ok {
		t.Fatal("nil IP reservation refused on a fresh limiter")
	}
	a.Fail()
	if got := len(l.clients); got != 0 {
		t.Fatalf("nil IP should not populate client state, got %d", got)
	}
}

// containsString is a small linear-search helper the tests use to assert
// audit-action membership without importing slices.Contains (which is
// fine, just keeps the test file dependency-free).
func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// contextWithSession builds a context that mirrors what SessionMiddleware
// would have stamped onto a real request. We round-trip through the
// real wmhttp accessor in SessionFromContext so the test fails if the
// re-export ever drifts away from the production helper.
func contextWithSession(t *testing.T, s session.Session) context.Context {
	t.Helper()
	if s.ExpiresAt.IsZero() {
		s.ExpiresAt = time.Now().Add(time.Hour)
	}
	store := contextSessionStore{sess: s}
	kr, err := cryptobox.NewKeyring(strings.Repeat("0", 64), "")
	if err != nil {
		t.Fatal(err)
	}
	svc := session.NewService(store, kr, time.Hour)
	req := httptest.NewRequest(nethttp.MethodPost, "/api/rpc", nil)
	req.AddCookie(&nethttp.Cookie{Name: wmhttp.CookieSession, Value: s.ID.String()})
	rec := httptest.NewRecorder()
	var ctx context.Context
	wmhttp.SessionMiddleware(svc)(nethttp.HandlerFunc(func(_ nethttp.ResponseWriter, r *nethttp.Request) {
		ctx = r.Context()
	})).ServeHTTP(rec, req)
	if ctx == nil {
		t.Fatalf("session middleware did not authenticate request: status=%d body=%s", rec.Code, rec.Body.String())
	}
	got, ok := SessionFromContext(ctx)
	if !ok || got.ID != s.ID {
		t.Fatalf("session re-export broke: ok=%v got=%+v", ok, got)
	}
	return ctx
}

type contextSessionStore struct {
	sess session.Session
}

func (s contextSessionStore) Create(context.Context, session.CreateInput) (session.Session, error) {
	return session.Session{}, errors.New("unexpected session create")
}

func (s contextSessionStore) Get(_ context.Context, id uuid.UUID) (session.Session, error) {
	if id != s.sess.ID {
		return session.Session{}, session.ErrNotFound
	}
	return s.sess, nil
}

func (s contextSessionStore) Touch(context.Context, uuid.UUID) error {
	return nil
}

func (s contextSessionStore) Delete(context.Context, uuid.UUID) error {
	return nil
}

func (s contextSessionStore) DeleteExpired(context.Context) (int64, error) {
	return 0, nil
}
