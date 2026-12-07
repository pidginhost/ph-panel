package methods

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// ErrLoginRevoked means the mailbox changed after the login lookup.
var ErrLoginRevoked = errors.New("webmail: login revoked")

const (
	// CapabilityCore is the urn the webmail server advertises in
	// Session/me. Future method families append new urns as they ship.
	CapabilityCore = "urn:phpanel:webmail:core"

	problemUnauthenticated = "urn:phpanel:webmail:problem:unauthenticated"
	problemRateLimited     = "urn:phpanel:webmail:problem:rateLimited"
)

// SessionLoginIn is the wire shape the dispatcher resolves for the
// Session/login arguments. Remember toggles the 30-day "remember me"
// expiry handled inside session.Service.
type SessionLoginIn struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Remember bool   `json:"remember"`
}

// SessionLoginOut is the marker payload Session/login returns. The HTTP
// outer layer recognises the SessionState + CSRFToken pair on any
// method_response slot and writes the matching cookies before flushing
// the envelope. ExpiresAt mirrors the cookie Max-Age so the SPA can show
// "session expires at" without a second roundtrip.
type SessionLoginOut struct {
	SessionState string    `json:"session_state"`
	CSRFToken    string    `json:"csrf_token"`
	ExpiresAt    time.Time `json:"expires_at"`
	Email        string    `json:"email"`
	Capabilities []string  `json:"capabilities"`
}

// SessionLogoutOut is the marker payload Session/logout returns. The
// HTTP outer layer detects ClearSession=true and emits expired Set-Cookie
// headers for both session and csrf cookies on the response.
type SessionLogoutOut struct {
	ClearSession bool `json:"clear_session"`
	OK           bool `json:"ok"`
}

// SessionMeOut is the response shape Session/me returns. The
// special_folders field is an opaque map -- the dispatcher passes the
// map through unchanged so future folder-role additions do not require
// a wire-shape change.
//
// CSRFToken + ExpiresAt are re-issue markers, not application data: the
// HTTP outer layer recognises a csrf_token paired with an expires_at on
// a Session/me response and refreshes the readable double-submit cookie
// so a deep-link hard refresh (valid session cookie, missing csrf
// cookie) can prime the token without forcing a re-login. The value is
// the CSRF token already bound to the active session row, so the cookie
// it writes is identical to the one Session/login would have set.
type SessionMeOut struct {
	Email          string         `json:"email"`
	Identities     []any          `json:"identities"`
	Prefs          map[string]any `json:"prefs"`
	SpecialFolders map[string]any `json:"special_folders"`
	Capabilities   []string       `json:"capabilities"`
	CSRFToken      string         `json:"csrf_token"`
	ExpiresAt      time.Time      `json:"expires_at"`
}

// SessionLoginInput is the domain-layer shape the SessionService.Login
// adapter expects. Keeping it inside methods/ rather than reusing
// session.LoginInput directly lets the methods package stay
// dependency-light: tests inject a fake SessionService without pulling
// the full domain/session package's transitive deps.
type SessionLoginInput struct {
	EmailAccountID uuid.UUID
	AuthVersion    uuid.UUID
	OwnerEmail     string
	IMAPPassword   string
	IP             net.IP
	UserAgent      string
	Remember       bool
}

// SessionLoginOutput is the matching adapter output for Login.
type SessionLoginOutput struct {
	SessionID uuid.UUID
	CSRFToken string
	ExpiresAt time.Time
}

// SessionService is the narrow surface Session/login and Session/logout
// need from the domain session service. Production code wires a thin
// adapter over *session.Service; tests pass a fake.
type SessionService interface {
	Login(ctx context.Context, in SessionLoginInput) (SessionLoginOutput, error)
	Logout(ctx context.Context, id uuid.UUID) error
}

// MailclientFactory authenticates the user against IMAP using the
// supplied plaintext password. Dial errors can be either credential
// rejections or backend transport/server failures; Session/login only
// counts confirmed auth rejections against the login limiter.
type MailclientFactory interface {
	Dial(ctx context.Context, email, password string) error
}

// AccountLookup resolves the mailbox identity and revocation version
// before IMAP authentication. Returning a nil account ID signals
// "no such account"; the handler rejects that explicitly so callers
// cannot smuggle the nil id past tenant boundary checks downstream.
type AccountLookup interface {
	FindByEmail(ctx context.Context, email string) (accountID uuid.UUID, ownerEmail string, authVersion uuid.UUID, err error)
}

// AuditRecorder is the audit-log surface Session/login + Session/logout
// write to. The narrow interface (over audit.Repo.Record) keeps the
// methods package decoupled from the panel database pool used in
// production.
type AuditRecorder interface {
	Record(ctx context.Context, ev AuditEvent) error
}

// AuditEvent mirrors audit.Event. We re-declare it here to keep the
// methods package free of a hard dependency on the audit package, but
// the field set is the same so the production adapter is a one-to-one
// translation.
type AuditEvent struct {
	UserID       *uuid.UUID
	Role         string
	Action       string
	ResourceType string
	ResourceID   string
	IPAddress    string
	Details      map[string]any
}

// SessionDeps bundles every collaborator Session/* handlers consume.
// One struct per handler family keeps wiring mechanical: the caller
// constructs SessionDeps once and then calls the SessionLogin,
// SessionLogout, and SessionMe constructors with it.
type SessionDeps struct {
	Sessions      SessionService
	Mailclient    MailclientFactory
	AccountLookup AccountLookup
	Audit         AuditRecorder
	RateLimiter   RateLimiter
	IPProvider    func(ctx context.Context) net.IP

	// UserAgentProvider returns the User-Agent for the request bound to
	// ctx. Empty values are tolerated; sessions persist them as-is and
	// surface them in admin audit views.
	UserAgentProvider func(ctx context.Context) string

	// IdentityLister and PrefLister back the Session/me response.
	// Both are required for Session/me to operate; nil providers
	// produce a problemInternal at call time so the wiring layer fails
	// noisily during startup wiring tests.
	IdentityLister IdentityLister
	PrefLister     PrefLister
	FolderLister   FolderLister
}

// IdentityLister returns the identities the SPA renders in the From
// dropdown. The return type is []any so the wire shape stays a thin
// pass-through; the production adapter marshals identity.Identity values
// into the spec-defined JSON shape.
type IdentityLister interface {
	ListIdentities(ctx context.Context, accountID uuid.UUID) ([]any, error)
}

// PrefLister returns the tenant's full preference map. The current
// handler fetches every key on every Session/me call; a future filter can
// narrow that if it becomes hot.
type PrefLister interface {
	ListPrefs(ctx context.Context, accountID uuid.UUID) (map[string]any, error)
}

// FolderLister returns the active session's special-folder map. The
// values are the same shape the legacy /api/folders endpoint returned so
// the SPA can keep the existing renderer.
type FolderLister interface {
	ListSpecialFolders(ctx context.Context) (map[string]any, error)
}

// loginProblem is a small helper that builds a method-level invalid
// arguments problem the dispatcher will surface alongside the call id.
// Detail is the human-readable message; the type stays generic so the
// SPA does not have to map per-cause subtypes for the login form.
func loginProblem(detail string) *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "login failed",
		Status: 401,
		Detail: detail,
	}
}

// rateLimitProblem maps the limiter veto to a 429-like method-level
// problem. The HTTP outer layer still returns 200 (per the dispatcher
// contract) but the per-call status field gives the SPA the canonical
// "back off" signal.
func rateLimitProblem() *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   problemRateLimited,
		Title:  "too many failed attempts",
		Status: 429,
		Detail: "too many failed login attempts; try again in a minute",
	}
}

// notAuthenticatedProblem is returned by Session/logout and Session/me
// when no session is stamped into the request context. Both methods
// require a live session; an absent one is an unauthenticated request,
// not an invalid argument.
func notAuthenticatedProblem() *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   problemUnauthenticated,
		Title:  "unauthenticated",
		Status: 401,
		Detail: "request has no active webmail session",
	}
}

// internalProblem wraps an unexpected backend error. The detail field
// stays generic; the original error is logged by the dispatcher's
// panic-recovery / handler-error path and never echoed to clients.
func internalProblem(title string) *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInternal,
		Title:  title,
		Status: 500,
	}
}

type loginAttemptKey struct{}

// ContextWithLoginAttempt stamps a fresh random id for one Session/login
// attempt. The IMAP connection opened by the password check is handed to
// the new session under this id. It is server generated because the
// request id is not: chi copies a client's X-Request-Id.
func ContextWithLoginAttempt(ctx context.Context) context.Context {
	return context.WithValue(ctx, loginAttemptKey{}, rand.Text())
}

// LoginAttemptID returns the id ContextWithLoginAttempt stamped on ctx,
// or "" when there is none.
func LoginAttemptID(ctx context.Context) string {
	id, _ := ctx.Value(loginAttemptKey{}).(string)
	return id
}

// SessionLogin returns the Session/login dispatcher handler. The
// returned function captures deps so the wiring layer can register the
// handler with a single d.Register call. The flow is: limiter
// reservation -> account lookup -> IMAP dial -> session create ->
// audit. The reservation is taken before any password check and held
// until the attempt settles, so concurrent requests cannot all pass the
// limiter before the first of them fails.
func SessionLogin(deps SessionDeps) wmhttp.Handler {
	if deps.RateLimiter == nil || deps.AccountLookup == nil || deps.Mailclient == nil || deps.Sessions == nil || deps.Audit == nil || deps.IPProvider == nil {
		// Wiring bug: every collaborator is mandatory. Returning a
		// stub that always errors lets startup wiring tests catch the
		// gap without panicking the process.
		return func(ctx context.Context, _ json.RawMessage) (any, error) {
			return nil, internalProblem("Session/login is not wired")
		}
	}
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		ctx = ContextWithLoginAttempt(ctx)
		var in SessionLoginIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &wmhttp.Problem{
				Type:   wmhttp.ProblemInvalidArgs,
				Title:  "malformed Session/login arguments",
				Status: 400,
				Detail: err.Error(),
			}
		}
		email := strings.ToLower(strings.TrimSpace(in.Email))
		if email == "" || in.Password == "" {
			return nil, loginProblem("email and password are required")
		}
		ip := deps.IPProvider(ctx)
		if !validClientIP(ip) {
			return nil, internalProblem("client IP is not available")
		}
		attempt, allowed := deps.RateLimiter.Reserve(ip, email)
		if !allowed {
			// Rate-limit lockouts are audited separately so SOC dashboards
			// can pivot off the locked_out event without sifting through
			// per-attempt failures.
			if err := deps.Audit.Record(ctx, AuditEvent{
				Role:         "webmail",
				Action:       "webmail.login.locked_out",
				ResourceType: "session",
				ResourceID:   email,
				IPAddress:    ipString(ip),
				Details:      map[string]any{"reason": "rate-limited"},
			}); err != nil {
				return nil, internalProblem("could not record login audit")
			}
			return nil, rateLimitProblem()
		}
		// Backstop for every exit that is not a password verdict (lookup,
		// transport, session-store, or audit errors): the slot is freed
		// without counting. Fail and Succeed settle first and make this a
		// no-op.
		defer attempt.Release()
		accountID, owner, authVersion, err := deps.AccountLookup.FindByEmail(ctx, email)
		// FindByEmail must reject empty owner / nil ids -- a malformed
		// lookup MUST NOT silently bind the dispatcher to "account
		// uuid.Nil" which downstream tenant scoping treats as wildcard.
		if err != nil {
			return nil, internalProblem("store-error")
		}
		if accountID == uuid.Nil || strings.TrimSpace(owner) == "" || authVersion == uuid.Nil {
			attempt.Fail()
			if err := deps.Audit.Record(ctx, AuditEvent{
				Role:         "webmail",
				Action:       "webmail.login.failure",
				ResourceType: "session",
				ResourceID:   email,
				IPAddress:    ipString(ip),
				Details:      map[string]any{"reason": "no-account"},
			}); err != nil {
				return nil, internalProblem("could not record login audit")
			}
			return nil, loginProblem("invalid credentials")
		}
		// The deadline covers both the TCP/TLS dial and the IMAP LOGIN:
		// mailclient.Dial races LOGIN against ctx and closes the
		// connection if the server stalls mid-command, so a hung LOGIN
		// cannot hold the reserved limiter slot past this timeout.
		dialCtx, cancel := context.WithTimeout(ctx, LoginVerifyTimeout)
		err = deps.Mailclient.Dial(dialCtx, owner, in.Password)
		cancel()
		if err != nil {
			if !isAuthRejection(err) {
				return nil, internalProblem("imap-store-error")
			}
			attempt.Fail()
			if err := deps.Audit.Record(ctx, AuditEvent{
				Role:         "webmail",
				Action:       "webmail.login.failure",
				ResourceType: "session",
				ResourceID:   owner,
				IPAddress:    ipString(ip),
				Details:      map[string]any{"reason": "imap-auth"},
			}); err != nil {
				return nil, internalProblem("could not record login audit")
			}
			return nil, loginProblem("invalid credentials")
		}
		ua := ""
		if deps.UserAgentProvider != nil {
			ua = deps.UserAgentProvider(ctx)
		}
		out, err := deps.Sessions.Login(ctx, SessionLoginInput{
			EmailAccountID: accountID,
			AuthVersion:    authVersion,
			OwnerEmail:     owner,
			IMAPPassword:   in.Password,
			IP:             ip,
			UserAgent:      ua,
			Remember:       in.Remember,
		})
		if err != nil {
			// IMAP accepted the credentials. Neither a later revocation
			// nor a storage failure counts as a password guess.
			if auditErr := deps.Audit.Record(ctx, AuditEvent{
				Role:         "webmail",
				Action:       "webmail.login.failure",
				ResourceType: "session",
				ResourceID:   owner,
				IPAddress:    ipString(ip),
				Details:      map[string]any{"reason": "session-store"},
			}); auditErr != nil {
				return nil, internalProblem("could not record login audit")
			}
			if errors.Is(err, ErrLoginRevoked) {
				return nil, loginProblem("invalid credentials")
			}
			return nil, internalProblem("could not create session")
		}
		if err := deps.Audit.Record(ctx, AuditEvent{
			Role:         "webmail",
			Action:       "webmail.login.success",
			ResourceType: "session",
			ResourceID:   owner,
			IPAddress:    ipString(ip),
			Details:      map[string]any{"remember": in.Remember},
		}); err != nil {
			if logoutErr := deps.Sessions.Logout(ctx, out.SessionID); logoutErr != nil {
				return nil, internalProblem("could not record login audit or roll back session")
			}
			return nil, internalProblem("could not record login audit")
		}
		attempt.Succeed()
		return SessionLoginOut{
			SessionState: out.SessionID.String(),
			CSRFToken:    out.CSRFToken,
			ExpiresAt:    out.ExpiresAt.UTC(),
			Email:        owner,
			Capabilities: []string{CapabilityCore},
		}, nil
	}
}

// SessionLogout returns the Session/logout dispatcher handler. It
// removes the persistent session row, audits the logout, and returns
// the ClearSession marker the HTTP outer layer reacts to by emitting
// expired Set-Cookie headers for both session and csrf cookies.
func SessionLogout(deps SessionDeps) wmhttp.Handler {
	if deps.Sessions == nil || deps.Audit == nil || deps.IPProvider == nil {
		return func(ctx context.Context, _ json.RawMessage) (any, error) {
			return nil, internalProblem("Session/logout is not wired")
		}
	}
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		ip := deps.IPProvider(ctx)
		if !validClientIP(ip) {
			return nil, internalProblem("client IP is not available")
		}
		if err := deps.Sessions.Logout(ctx, s.ID); err != nil {
			return nil, internalProblem("could not delete session")
		}
		// The session row is already deleted, so logout has succeeded; the
		// audit write is best-effort. Returning a problem here would stop the
		// HTTP layer from emitting the ClearSession marker, stranding a stale
		// cookie on a browser whose session no longer exists. Log and proceed.
		if err := deps.Audit.Record(ctx, AuditEvent{
			Role:         "webmail",
			Action:       "webmail.logout",
			ResourceType: "session",
			ResourceID:   s.ID.String(),
			IPAddress:    ipString(ip),
			Details:      map[string]any{"owner_email": s.OwnerEmail},
		}); err != nil {
			slog.Warn("webmail: logout audit record failed",
				"session_id", s.ID.String(), "error", err)
		}
		return SessionLogoutOut{ClearSession: true, OK: true}, nil
	}
}

// SessionMe returns the Session/me dispatcher handler. The handler
// returns the SPA's bootstrap payload: identities, prefs, special
// folders, and the urn capability list the server supports.
func SessionMe(deps SessionDeps) wmhttp.Handler {
	if deps.IdentityLister == nil || deps.PrefLister == nil || deps.FolderLister == nil {
		return func(ctx context.Context, _ json.RawMessage) (any, error) {
			return nil, internalProblem("Session/me is not wired")
		}
	}
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		ids, err := deps.IdentityLister.ListIdentities(ctx, s.EmailAccountID)
		if err != nil {
			return nil, internalProblem("could not load identities")
		}
		if ids == nil {
			ids = []any{}
		}
		prefs, err := deps.PrefLister.ListPrefs(ctx, s.EmailAccountID)
		if err != nil {
			return nil, internalProblem("could not load preferences")
		}
		if prefs == nil {
			prefs = map[string]any{}
		}
		folders, err := deps.FolderLister.ListSpecialFolders(ctx)
		if err != nil {
			return nil, internalProblem("could not load special folders")
		}
		if folders == nil {
			folders = map[string]any{}
		}
		return SessionMeOut{
			Email:          s.OwnerEmail,
			Identities:     ids,
			Prefs:          prefs,
			SpecialFolders: folders,
			Capabilities:   []string{CapabilityCore},
			CSRFToken:      s.CSRFToken,
			ExpiresAt:      s.ExpiresAt.UTC(),
		}, nil
	}
}

// ipString returns the canonical text form for ip or an empty string
// when ip is nil. Wrapping the conversion keeps the audit-row payload
// stable: net.IP.String on a nil IP returns "<nil>", which would show
// up in the audit table as literal "<nil>" instead of the empty value
// SOC dashboards expect.
func ipString(ip net.IP) string {
	if ip == nil {
		return ""
	}
	return ip.String()
}

func validClientIP(ip net.IP) bool {
	return ip != nil && ip.To16() != nil
}

func isAuthRejection(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "AUTHENTICATIONFAILED") ||
		strings.Contains(strings.ToLower(msg), "authentication failed")
}
