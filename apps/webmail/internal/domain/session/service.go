package session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
)

const (
	defaultSessionTTL = 12 * time.Hour
	rememberTTL       = 30 * 24 * time.Hour
	csrfTokenBytes    = 32
)

// ErrRateLimited is returned when the configured login limiter blocks an IP.
var ErrRateLimited = errors.New("session: login rate limited")

// Store is the persistence surface Service needs.
type Store interface {
	Create(ctx context.Context, in CreateInput) (Session, error)
	Get(ctx context.Context, id uuid.UUID) (Session, error)
	Touch(ctx context.Context, id uuid.UUID) error
	Delete(ctx context.Context, id uuid.UUID) error
	DeleteExpired(ctx context.Context) (int64, error)
}

// LoginRateLimiter lets the HTTP login path keep the existing per-IP lockout
// while this package stays independent of a concrete limiter implementation.
type LoginRateLimiter interface {
	AllowLogin(ctx context.Context, ip net.IP) (bool, error)
	RecordLoginFailure(ctx context.Context, ip net.IP) error
	RecordLoginSuccess(ctx context.Context, ip net.IP) error
}

// Option customizes Service construction.
type Option func(*Service)

// WithLoginRateLimiter wires the per-IP login lockout hook.
func WithLoginRateLimiter(limiter LoginRateLimiter) Option {
	return func(s *Service) {
		s.loginLimiter = limiter
	}
}

// Service owns the rules around session lifecycle: it encrypts the
// IMAP password with cryptobox, mints the CSRF token, computes the
// expiry from the configured TTL (or the 30-day Remember-me window),
// and never lets a caller persist plaintext credentials.
type Service struct {
	store        Store
	keyring      *cryptobox.Keyring
	defaultTTL   time.Duration
	loginLimiter LoginRateLimiter
	now          func() time.Time
}

// NewService binds a Store, the encryption keyring (built from the global
// ENCRYPTION_KEY plus an optional previous key during rotation), and the
// default TTL for non-Remember-me sessions. The keyring encrypts new
// imap_password_enc rows with the primary key and decrypts older rows with
// the previous key, so webmail rotates in lockstep with the panel.
func NewService(store Store, keyring *cryptobox.Keyring, defaultTTL time.Duration, opts ...Option) *Service {
	if defaultTTL <= 0 {
		defaultTTL = defaultSessionTTL
	}
	svc := &Service{
		store:      store,
		keyring:    keyring,
		defaultTTL: defaultTTL,
		now:        time.Now,
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

// LoginInput is the plaintext-credentials shape the http layer hands to
// Login. The plaintext lives only on this struct and the cryptobox call
// that consumes it; it must never be persisted or logged.
type LoginInput struct {
	EmailAccountID uuid.UUID
	AuthVersion    uuid.UUID
	OwnerEmail     string
	IMAPPassword   string
	IP             net.IP
	UserAgent      string
	Remember       bool
}

// LoginOutput is what the http layer returns to the browser: a session
// id (set as an HttpOnly cookie) and a CSRF token (returned in JSON for
// the SPA to echo back on state-changing requests).
type LoginOutput struct {
	SessionID uuid.UUID
	CSRFToken string
	ExpiresAt time.Time
}

// Login encrypts the password, mints a CSRF token, computes the
// expiry, and persists a new session. It does not authenticate against
// IMAP; the caller must have already verified credentials with the
// mail server before invoking Login. AuthVersion must come from the
// mailbox lookup before that authentication attempt.
func (s *Service) Login(ctx context.Context, in LoginInput) (LoginOutput, error) {
	if err := ctx.Err(); err != nil {
		return LoginOutput{}, err
	}
	if in.IMAPPassword == "" {
		return LoginOutput{}, errors.New("session: empty password")
	}
	if _, ok := formatIP(in.IP); !ok {
		return LoginOutput{}, ErrInvalidIP
	}
	if err := s.CheckLoginAllowed(ctx, in.IP); err != nil {
		return LoginOutput{}, err
	}
	if err := s.RecordLoginSuccess(ctx, in.IP); err != nil {
		return LoginOutput{}, err
	}
	csrf, err := randomToken(csrfTokenBytes)
	if err != nil {
		return LoginOutput{}, fmt.Errorf("session: generate csrf token: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return LoginOutput{}, err
	}
	enc, err := s.keyring.Encrypt([]byte(in.IMAPPassword))
	if err != nil {
		return LoginOutput{}, fmt.Errorf("session: encrypt password: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return LoginOutput{}, err
	}
	ttl := s.defaultTTL
	if in.Remember {
		ttl = rememberTTL
	}
	expires := s.now().UTC().Add(ttl)
	sess, err := s.store.Create(ctx, CreateInput{
		EmailAccountID:  in.EmailAccountID,
		AuthVersion:     in.AuthVersion,
		OwnerEmail:      normalizeOwnerEmail(in.OwnerEmail),
		CSRFToken:       csrf,
		IMAPPasswordEnc: enc,
		IP:              in.IP,
		UserAgent:       in.UserAgent,
		ExpiresAt:       expires,
	})
	if err != nil {
		return LoginOutput{}, fmt.Errorf("session: create: %w", err)
	}
	return LoginOutput{SessionID: sess.ID, CSRFToken: csrf, ExpiresAt: expires}, nil
}

func normalizeOwnerEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// Get loads an unexpired session and records request activity.
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Session, error) {
	return s.load(ctx, id, true)
}

// RevealPassword fetches a session and decrypts its IMAP password so
// the mail layer can open an IMAP/SMTP connection on the user's behalf.
// The plaintext is returned by value; the caller must zero or scope it
// to the request, never persist or log it.
func (s *Service) RevealPassword(ctx context.Context, id uuid.UUID) (Session, string, error) {
	sess, err := s.load(ctx, id, false)
	if err != nil {
		return Session{}, "", err
	}
	if err := ctx.Err(); err != nil {
		return Session{}, "", err
	}
	pw, err := s.keyring.Decrypt(sess.IMAPPasswordEnc)
	if err != nil {
		return Session{}, "", fmt.Errorf("session: decrypt password: %w", err)
	}
	return sess, string(pw), nil
}

// WithRevealedPassword decrypts the session's IMAP password into a
// fresh []byte, hands it to fn, then zeroes the slice on return
// regardless of fn's outcome. Used by code paths (Phase 6 DAV proxy)
// that need the plaintext transiently and want best-effort memory
// hygiene that the string-returning RevealPassword cannot offer (Go
// strings are immutable).
func (s *Service) WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(Session, []byte) error) error {
	sess, err := s.load(ctx, id, false)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pw, err := s.keyring.Decrypt(sess.IMAPPasswordEnc)
	if err != nil {
		return fmt.Errorf("session: decrypt password: %w", err)
	}
	defer func() {
		for i := range pw {
			pw[i] = 0
		}
	}()
	return fn(sess, pw)
}

// Logout deletes the session row. Idempotent: missing rows are not an
// error so a double-click on the logout button is safe.
func (s *Service) Logout(ctx context.Context, id uuid.UUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.store.Delete(ctx, id); err != nil {
		return fmt.Errorf("session: delete: %w", err)
	}
	return nil
}

func (s *Service) CheckLoginAllowed(ctx context.Context, ip net.IP) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := formatIP(ip); !ok {
		return ErrInvalidIP
	}
	if s.loginLimiter == nil {
		return nil
	}
	allowed, err := s.loginLimiter.AllowLogin(ctx, ip)
	if err != nil {
		return fmt.Errorf("session: check login rate limit: %w", err)
	}
	if !allowed {
		return ErrRateLimited
	}
	return nil
}

func (s *Service) RecordLoginFailure(ctx context.Context, ip net.IP) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := formatIP(ip); !ok {
		return ErrInvalidIP
	}
	if s.loginLimiter == nil {
		return nil
	}
	if err := s.loginLimiter.RecordLoginFailure(ctx, ip); err != nil {
		return fmt.Errorf("session: record login failure: %w", err)
	}
	return nil
}

func (s *Service) RecordLoginSuccess(ctx context.Context, ip net.IP) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := formatIP(ip); !ok {
		return ErrInvalidIP
	}
	if s.loginLimiter == nil {
		return nil
	}
	if err := s.loginLimiter.RecordLoginSuccess(ctx, ip); err != nil {
		return fmt.Errorf("session: record login success: %w", err)
	}
	return nil
}

func (s *Service) load(ctx context.Context, id uuid.UUID, touch bool) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	sess, err := s.store.Get(ctx, id)
	if err != nil {
		return Session{}, fmt.Errorf("session: get: %w", err)
	}
	if !sess.ExpiresAt.After(s.now().UTC()) {
		return Session{}, ErrNotFound
	}
	if !touch {
		return sess, nil
	}
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if err := s.store.Touch(ctx, id); err != nil {
		return Session{}, fmt.Errorf("session: touch: %w", err)
	}
	return sess, nil
}

// randomToken returns a url-safe base64 token over n bytes of random
// entropy. We use base64.RawURLEncoding (no padding) so the token
// survives a round-trip in URLs and form fields without escaping.
func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
