package caldav

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
)

// AccountStatus reports whether an account row is in a usable state.
// The caller uses this between cache hits and IMAP dials to gate
// suspended/deleted accounts on every request.
type AccountStatus int

const (
	// AccountStatusActive means the lookup found an account that is
	// not suspended, locked, or marked deleted.
	AccountStatusActive AccountStatus = iota
	// AccountStatusMissing means no account row matches the email.
	AccountStatusMissing
	// AccountStatusInactive means the account row exists but is in a
	// state that should reject CalDAV (deleted, suspended, locked).
	AccountStatusInactive
)

// AccountResolver bridges to the Phase 1 AccountLookup contract plus a
// status check we run every request. Production wires through
// mailadapter.NewAccountLookup with a status-aware shim.
type AccountResolver interface {
	Resolve(ctx context.Context, email string) (accountID uuid.UUID, ownerEmail string, status AccountStatus, err error)
}

// AccountResolverFunc adapts a function value to AccountResolver.
type AccountResolverFunc func(ctx context.Context, email string) (uuid.UUID, string, AccountStatus, error)

// Resolve implements AccountResolver.
func (f AccountResolverFunc) Resolve(ctx context.Context, email string) (uuid.UUID, string, AccountStatus, error) {
	if f == nil {
		return uuid.Nil, "", AccountStatusMissing, errors.New("caldav: nil account resolver")
	}
	return f(ctx, email)
}

// IMAPVerifier is the narrow surface AuthMiddleware uses to confirm
// the password against Dovecot. Production wires
// mailclient.Factory.Dial.
type IMAPVerifier interface {
	VerifyIMAP(ctx context.Context, email, password string) error
}

// IMAPVerifierFunc adapts a function value to IMAPVerifier.
type IMAPVerifierFunc func(ctx context.Context, email, password string) error

// VerifyIMAP implements IMAPVerifier.
func (f IMAPVerifierFunc) VerifyIMAP(ctx context.Context, email, password string) error {
	if f == nil {
		return errors.New("caldav: nil verifier")
	}
	return f(ctx, email, password)
}

// authContext is what AuthMiddleware stamps onto the request context
// when verification succeeds. Downstream handlers (DAV backend, RPC
// glue) read it via AccountFromContext.
type authContext struct {
	AccountID  uuid.UUID
	OwnerEmail string
	VerifiedAt time.Time
}

type ctxKey int

const (
	ctxAuth ctxKey = 0
	ctxCred ctxKey = 2
)

type credentialState struct {
	password []byte
	active   atomic.Bool
}

func newCredentialState(password []byte) *credentialState {
	state := &credentialState{password: password}
	state.active.Store(true)
	return state
}

func (s *credentialState) clear() {
	s.active.Store(false)
	for i := range s.password {
		s.password[i] = 0
	}
}

// AccountFromContext returns the auth context AuthMiddleware stamped
// on the request, plus an ok flag for the absent case.
func AccountFromContext(ctx context.Context) (uuid.UUID, string, bool) {
	v, ok := ctx.Value(ctxAuth).(authContext)
	if !ok {
		return uuid.Nil, "", false
	}
	return v.AccountID, v.OwnerEmail, true
}

// ContextWithAccount stamps an auth context onto ctx. Production
// code never calls this directly (AuthMiddleware does it); the
// CardDAV (Phase 5) backend tests use it to drive the backend
// without booting the auth middleware stack.
func ContextWithAccount(ctx context.Context, accountID uuid.UUID, ownerEmail string) context.Context {
	return context.WithValue(ctx, ctxAuth, authContext{
		AccountID:  accountID,
		OwnerEmail: ownerEmail,
		VerifiedAt: time.Now().UTC(),
	})
}

// CredentialFromContext returns the password []byte AuthMiddleware
// stamped onto the request for downstream agent-locality backends to
// forward as Basic auth. The slice is owned by the middleware: it is
// zeroed after the inner handler returns, so callers must finish using
// it before ServeHTTP unwinds and must not retain a reference. The
// (nil, false) return covers absent credentials, already-cleared
// credentials, and tests that drive backends without booting the
// middleware stack.
func CredentialFromContext(ctx context.Context) ([]byte, bool) {
	state, ok := ctx.Value(ctxCred).(*credentialState)
	if !ok || state == nil || !state.active.Load() || len(state.password) == 0 {
		return nil, false
	}
	return state.password, true
}

// ContextWithCredential stamps a password slice onto ctx for tests
// that need to drive agent-locality backends without booting the
// middleware. Production code never calls this directly.
func ContextWithCredential(ctx context.Context, password []byte) context.Context {
	ctx, _ = ContextWithCredentialLifecycle(ctx, password)
	return ctx
}

// ContextWithCredentialLifecycle stamps a password slice onto ctx and
// returns a cleanup function that makes CredentialFromContext report
// absent and zeroes the backing slice. Production RPC bridges use this
// when they reveal a session password outside AuthMiddleware.
func ContextWithCredentialLifecycle(ctx context.Context, password []byte) (context.Context, func()) {
	if len(password) == 0 {
		return ctx, func() {}
	}
	state := newCredentialState(password)
	return context.WithValue(ctx, ctxCred, state), state.clear
}

// IPResolver returns the source IP the rate limiter should key on.
// Production wires the same wmhttp.IPProvider Session/login uses.
type IPResolver interface {
	ClientIP(r *http.Request) net.IP
}

// IPResolverFunc adapts a function to IPResolver.
type IPResolverFunc func(r *http.Request) net.IP

// ClientIP implements IPResolver.
func (f IPResolverFunc) ClientIP(r *http.Request) net.IP {
	if f == nil {
		return nil
	}
	return f(r)
}

// MiddlewareConfig collects the collaborators the Basic-auth handler
// needs.
type MiddlewareConfig struct {
	Resolver    AccountResolver
	Verifier    IMAPVerifier
	Cache       *CredentialCache
	RateLimiter methods.RateLimiter
	IP          IPResolver
}

// AuthMiddleware returns a middleware that gates every downstream
// handler on HTTP Basic auth against a webmail mailbox. Successful
// requests carry an authContext so the DAV backend can read the
// account id without re-checking.
//
// The middleware never emits a 401 body containing the supplied
// credential, never logs the password, and never writes a webmail
// session row. It shares the rate limiter instance Session/login uses,
// with the same semantics: the lockout check runs before the credential
// cache, every credential check holds a reserved slot, and a success clears
// only the failures of its own client and account pair.
func AuthMiddleware(cfg MiddlewareConfig) func(http.Handler) http.Handler {
	if cfg.Resolver == nil || cfg.Verifier == nil || cfg.Cache == nil || cfg.RateLimiter == nil || cfg.IP == nil {
		panic("caldav: AuthMiddleware requires a complete MiddlewareConfig")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			email, password, ok := parseBasic(r.Header.Get("Authorization"))
			if !ok {
				writeUnauthorized(w)
				return
			}
			ip := cfg.IP.ClientIP(r)
			if !validClientIP(ip) {
				writeUnauthorized(w)
				return
			}
			// Checked before the cache: a locked-out client must not be
			// able to confirm guesses against cached credentials.
			if !cfg.RateLimiter.Allow(ip, email) {
				writeUnauthorized(w)
				return
			}
			accountID, ownerEmail, status, err := cfg.Resolver.Resolve(r.Context(), email)
			if err != nil {
				writeUnauthorized(w)
				return
			}
			ownerEmail = strings.TrimSpace(ownerEmail)
			if status != AccountStatusActive || accountID == uuid.Nil || ownerEmail == "" {
				if attempt, ok := cfg.RateLimiter.Reserve(ip, email); ok {
					attempt.Fail()
				}
				if accountID != uuid.Nil {
					cfg.Cache.ForgetAccount(accountID)
				}
				writeUnauthorized(w)
				return
			}
			call, leader := cfg.Cache.beginVerify(ip.String(), accountID, password)
			if leader {
				verifyShared(r.Context(), cfg, call, ip, email, ownerEmail, password)
			} else {
				select {
				case <-call.done:
				case <-r.Context().Done():
					writeUnauthorized(w)
					return
				}
			}
			entry := call.entry
			if entry.AccountID == uuid.Nil {
				writeUnauthorized(w)
				return
			}
			entry.OwnerEmail = ownerEmail
			serveWithCredential(w, r, next, entry, password)
		})
	}
}

// verifyShared checks the cache or IMAP under a limiter reservation and
// publishes the verdict to the requests waiting on call. Cache hits
// must reserve too, or exhausted IMAP slots turn the cache into an
// unthrottled password oracle. The IMAP check is detached from the
// requesting connection so a client that disconnects mid-LOGIN neither
// counts as a wrong password nor fails the requests sharing the check;
// LoginVerifyTimeout still bounds how long the slot stays reserved.
// Every verifier error counts as a failure on this path.
func verifyShared(ctx context.Context, cfg MiddlewareConfig, call *verifyCall, ip net.IP, email, ownerEmail, password string) {
	// Deferred so a panicking verifier cannot strand the waiters or leave
	// the call registered for this credential.
	var entry CredentialEntry
	defer func() { cfg.Cache.finishVerify(call, entry) }()
	attempt, ok := cfg.RateLimiter.Reserve(ip, email)
	if !ok {
		return
	}
	defer attempt.Release()
	if cached, hit := cfg.Cache.Lookup(call.key.cred.accountID, password); hit {
		entry = cached
		attempt.Succeed()
		return
	}
	verifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), methods.LoginVerifyTimeout)
	defer cancel()
	if err := cfg.Verifier.VerifyIMAP(verifyCtx, ownerEmail, password); err != nil {
		cfg.Cache.Forget(call.key.cred.accountID, password)
		attempt.Fail()
		return
	}
	entry = cfg.Cache.Store(call.key.cred.accountID, password, ownerEmail)
	attempt.Succeed()
}

// serveWithCredential stamps the verified authContext and a fresh
// password []byte onto the request context, runs next, then zeroes
// the byte slice. Centralising the call site keeps the zero-after-
// return contract in one spot so the cache-hit and IMAP-verify paths
// cannot drift apart.
func serveWithCredential(w http.ResponseWriter, r *http.Request, next http.Handler, entry CredentialEntry, password string) {
	cred := newCredentialState([]byte(password))
	defer cred.clear()
	ctx := context.WithValue(r.Context(), ctxAuth, authContext{
		AccountID:  entry.AccountID,
		OwnerEmail: entry.OwnerEmail,
		VerifiedAt: entry.VerifiedAt,
	})
	ctx = context.WithValue(ctx, ctxCred, cred)
	next.ServeHTTP(w, r.WithContext(ctx))
}

func parseBasic(header string) (email, password string, ok bool) {
	fields := strings.Fields(header)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Basic") {
		return "", "", false
	}
	raw := fields[1]
	if raw == "" {
		return "", "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(raw)
		if err != nil {
			return "", "", false
		}
	}
	idx := strings.IndexByte(string(decoded), ':')
	if idx < 0 {
		return "", "", false
	}
	email = strings.TrimSpace(string(decoded[:idx]))
	password = string(decoded[idx+1:])
	if email == "" || password == "" {
		return "", "", false
	}
	return email, password, true
}

func validClientIP(ip net.IP) bool {
	return ip != nil && ip.To16() != nil
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="webmail-caldav", charset="UTF-8"`)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "Unauthorized", http.StatusUnauthorized)
}
