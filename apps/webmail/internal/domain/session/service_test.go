package session

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
)

// testEncKey is the deterministic 32-byte hex key used across these
// unit tests. It matches the shape of ENCRYPTION_KEY in config (64
// hex chars / 32 raw bytes) and is identical to the constant in the
// plan so any debug log diff is greppable.
const testEncKey = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
const rotatedTestEncKey = "201f1e1d1c1b1a191817161514131211100f0e0d0c0b0a090807060504030201"

// testEncKeyring wraps testEncKey for NewService, which now takes a keyring.
func testEncKeyring(t *testing.T) *cryptobox.Keyring {
	t.Helper()
	kr, err := cryptobox.NewKeyring(testEncKey, "")
	if err != nil {
		t.Fatal(err)
	}
	return kr
}

func testRotationKeyring(t *testing.T) *cryptobox.Keyring {
	t.Helper()
	kr, err := cryptobox.NewKeyring(rotatedTestEncKey, testEncKey)
	if err != nil {
		t.Fatal(err)
	}
	return kr
}

// stubRepo is an in-memory implementation of Store. It records every
// call so individual tests can assert behaviour (e.g. that the password
// was encrypted before reaching Create) without standing up Postgres.
type stubRepo struct {
	created []Session
	gets    []uuid.UUID
	got     map[uuid.UUID]Session
	touched []uuid.UUID
	deleted []uuid.UUID

	createErr error
	getErr    error
	touchErr  error
	deleteErr error
}

func (s *stubRepo) Create(_ context.Context, in CreateInput) (Session, error) {
	if s.createErr != nil {
		return Session{}, s.createErr
	}
	sess := Session{
		ID:              uuid.New(),
		EmailAccountID:  in.EmailAccountID,
		OwnerEmail:      in.OwnerEmail,
		CSRFToken:       in.CSRFToken,
		IMAPPasswordEnc: in.IMAPPasswordEnc,
		IP:              in.IP,
		UserAgent:       in.UserAgent,
		CreatedAt:       time.Now(),
		LastSeenAt:      time.Now(),
		ExpiresAt:       in.ExpiresAt,
	}
	s.created = append(s.created, sess)
	if s.got == nil {
		s.got = map[uuid.UUID]Session{}
	}
	s.got[sess.ID] = sess
	return sess, nil
}

func (s *stubRepo) Get(_ context.Context, id uuid.UUID) (Session, error) {
	s.gets = append(s.gets, id)
	if s.getErr != nil {
		return Session{}, s.getErr
	}
	v, ok := s.got[id]
	if !ok {
		return Session{}, ErrNotFound
	}
	return v, nil
}

func (s *stubRepo) Touch(_ context.Context, id uuid.UUID) error {
	if s.touchErr != nil {
		return s.touchErr
	}
	s.touched = append(s.touched, id)
	return nil
}

func (s *stubRepo) Delete(_ context.Context, id uuid.UUID) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	s.deleted = append(s.deleted, id)
	return nil
}

func (s *stubRepo) DeleteExpired(_ context.Context) (int64, error) { return 0, nil }

type stubLoginLimiter struct {
	deny         bool
	allowErr     error
	failureErr   error
	successErr   error
	allowCalls   int
	failureCalls int
	successCalls int
}

func (s *stubLoginLimiter) AllowLogin(_ context.Context, _ net.IP) (bool, error) {
	s.allowCalls++
	if s.allowErr != nil {
		return false, s.allowErr
	}
	return !s.deny, nil
}

func (s *stubLoginLimiter) RecordLoginFailure(_ context.Context, _ net.IP) error {
	s.failureCalls++
	return s.failureErr
}

func (s *stubLoginLimiter) RecordLoginSuccess(_ context.Context, _ net.IP) error {
	s.successCalls++
	return s.successErr
}

// TestService_LoginCreatesSession asserts the happy path: the service
// encrypts the IMAP password, mints a CSRF token, computes the expiry
// against the supplied default TTL, and hands the result to Create.
func TestService_LoginCreatesSession(t *testing.T) {
	repo := &stubRepo{}
	svc := NewService(repo, testEncKeyring(t), time.Hour)
	ctx := context.Background()

	before := time.Now().UTC()
	out, err := svc.Login(ctx, LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     " User@Example.COM ",
		IMAPPassword:   "hunter2",
		IP:             net.ParseIP("127.0.0.1"),
		UserAgent:      "go-test",
		Remember:       false,
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if out.SessionID == uuid.Nil {
		t.Fatal("login returned zero session id")
	}
	if out.CSRFToken == "" {
		t.Fatal("login returned empty csrf token")
	}
	if !out.ExpiresAt.After(before.Add(50*time.Minute)) || !out.ExpiresAt.Before(before.Add(70*time.Minute)) {
		t.Fatalf("expiry outside expected window: got %v (before=%v)", out.ExpiresAt, before)
	}
	if len(repo.created) != 1 {
		t.Fatalf("expected one Create call, got %d", len(repo.created))
	}
	persisted := repo.created[0]
	if len(persisted.IMAPPasswordEnc) == 0 {
		t.Fatal("password should be encrypted before persist")
	}
	if persisted.OwnerEmail != "user@example.com" {
		t.Fatalf("owner email: got %q", persisted.OwnerEmail)
	}
	if string(persisted.IMAPPasswordEnc) == "hunter2" {
		t.Fatal("persisted password is plaintext -- encryption was skipped")
	}
	plain, err := cryptobox.Decrypt(persisted.IMAPPasswordEnc, testEncKey)
	if err != nil {
		t.Fatalf("decrypt persisted password: %v", err)
	}
	if string(plain) != "hunter2" {
		t.Fatal("decrypted password mismatch")
	}
	if persisted.CSRFToken != out.CSRFToken {
		t.Fatal("csrf token returned does not match the one persisted")
	}
}

func TestService_LoginUsesSpecDefaultTTLWhenUnset(t *testing.T) {
	repo := &stubRepo{}
	svc := NewService(repo, testEncKeyring(t), 0)

	before := time.Now().UTC()
	out, err := svc.Login(context.Background(), LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		IMAPPassword:   "hunter2",
		IP:             net.ParseIP("127.0.0.1"),
		UserAgent:      "go-test",
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	got := out.ExpiresAt.Sub(before)
	want := 12 * time.Hour
	if got < want-time.Minute || got > want+time.Minute {
		t.Fatalf("expiry window: got %v, want about %v", got, want)
	}
}

// TestService_LoginRememberExtendsExpiry covers the 30-day Remember-me
// window: the service must ignore defaultTTL when Remember is true.
func TestService_LoginRememberExtendsExpiry(t *testing.T) {
	repo := &stubRepo{}
	svc := NewService(repo, testEncKeyring(t), time.Hour)

	before := time.Now().UTC()
	out, err := svc.Login(context.Background(), LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		IMAPPassword:   "hunter2",
		IP:             net.ParseIP("127.0.0.1"),
		UserAgent:      "go-test",
		Remember:       true,
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	want := 30 * 24 * time.Hour
	got := out.ExpiresAt.Sub(before)
	if got < want-time.Minute || got > want+time.Minute {
		t.Fatalf("expiry window: got %v, want about %v", got, want)
	}
}

func TestService_LoginRejectsInvalidIP(t *testing.T) {
	repo := &stubRepo{}
	svc := NewService(repo, testEncKeyring(t), time.Hour)
	_, err := svc.Login(context.Background(), LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		IMAPPassword:   "hunter2",
		IP:             net.IP{1, 2},
	})
	if !errors.Is(err, ErrInvalidIP) {
		t.Fatalf("error: got %v, want ErrInvalidIP", err)
	}
	if len(repo.created) != 0 {
		t.Fatalf("create calls: got %d, want 0", len(repo.created))
	}
}

func TestService_LoginHonorsCanceledContext(t *testing.T) {
	repo := &stubRepo{}
	limiter := &stubLoginLimiter{}
	svc := NewService(repo, testEncKeyring(t), time.Hour, WithLoginRateLimiter(limiter))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := svc.Login(ctx, LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		IMAPPassword:   "hunter2",
		IP:             net.ParseIP("127.0.0.1"),
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error: got %v, want context.Canceled", err)
	}
	if limiter.allowCalls != 0 || len(repo.created) != 0 {
		t.Fatalf("work after cancellation: allow=%d create=%d", limiter.allowCalls, len(repo.created))
	}
}

func TestService_LoginUsesRateLimiter(t *testing.T) {
	repo := &stubRepo{}
	limiter := &stubLoginLimiter{}
	svc := NewService(repo, testEncKeyring(t), time.Hour, WithLoginRateLimiter(limiter))

	if _, err := svc.Login(context.Background(), LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		IMAPPassword:   "hunter2",
		IP:             net.ParseIP("127.0.0.1"),
	}); err != nil {
		t.Fatalf("login: %v", err)
	}
	if limiter.allowCalls != 1 || limiter.successCalls != 1 {
		t.Fatalf("limiter calls: allow=%d success=%d", limiter.allowCalls, limiter.successCalls)
	}
}

func TestService_LoginRateLimitedDoesNotCreateSession(t *testing.T) {
	repo := &stubRepo{}
	limiter := &stubLoginLimiter{deny: true}
	svc := NewService(repo, testEncKeyring(t), time.Hour, WithLoginRateLimiter(limiter))

	_, err := svc.Login(context.Background(), LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		IMAPPassword:   "hunter2",
		IP:             net.ParseIP("127.0.0.1"),
	})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("error: got %v, want ErrRateLimited", err)
	}
	if limiter.successCalls != 0 || len(repo.created) != 0 {
		t.Fatalf("unexpected success/create calls: success=%d create=%d", limiter.successCalls, len(repo.created))
	}
}

func TestService_RecordLoginFailureUsesLimiter(t *testing.T) {
	limiter := &stubLoginLimiter{}
	svc := NewService(&stubRepo{}, testEncKeyring(t), time.Hour, WithLoginRateLimiter(limiter))

	if err := svc.RecordLoginFailure(context.Background(), net.ParseIP("127.0.0.1")); err != nil {
		t.Fatalf("record failure: %v", err)
	}
	if limiter.failureCalls != 1 {
		t.Fatalf("failure calls: got %d, want 1", limiter.failureCalls)
	}
}

// TestService_LoginRejectsEmptyPassword guards against a footgun: the
// service must refuse to encrypt and persist an empty string, which
// would otherwise round-trip as a valid IMAP credential.
func TestService_LoginRejectsEmptyPassword(t *testing.T) {
	svc := NewService(&stubRepo{}, testEncKeyring(t), time.Hour)
	if _, err := svc.Login(context.Background(), LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		IMAPPassword:   "",
	}); err == nil {
		t.Fatal("expected error on empty password")
	}
}

// TestService_RevealPassword exercises the decrypt path: after Login
// persists an encrypted blob, RevealPassword must hand back the
// original plaintext to the mail layer.
func TestService_RevealPassword(t *testing.T) {
	repo := &stubRepo{}
	svc := NewService(repo, testEncKeyring(t), time.Hour)
	ctx := context.Background()

	out, err := svc.Login(ctx, LoginInput{
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
		IMAPPassword:   "hunter2",
		IP:             net.ParseIP("127.0.0.1"),
		UserAgent:      "go-test",
	})
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	sess, pw, err := svc.RevealPassword(ctx, out.SessionID)
	if err != nil {
		t.Fatalf("reveal: %v", err)
	}
	if pw != "hunter2" {
		t.Fatal("revealed password mismatch")
	}
	if sess.ID != out.SessionID {
		t.Fatal("revealed session id mismatch")
	}
}

func TestService_RevealPasswordDecryptsPreviousKeyDuringRotation(t *testing.T) {
	id := uuid.New()
	legacy, err := cryptobox.Encrypt([]byte("legacy-password"), testEncKey)
	if err != nil {
		t.Fatal(err)
	}
	repo := &stubRepo{
		got: map[uuid.UUID]Session{
			id: {
				ID:              id,
				EmailAccountID:  uuid.New(),
				OwnerEmail:      "user@example.com",
				CSRFToken:       "csrf",
				IMAPPasswordEnc: legacy,
				IP:              net.ParseIP("127.0.0.1"),
				ExpiresAt:       time.Now().UTC().Add(time.Hour),
			},
		},
	}
	svc := NewService(repo, testRotationKeyring(t), time.Hour)

	_, pw, err := svc.RevealPassword(context.Background(), id)
	if err != nil {
		t.Fatalf("reveal previous-key password: %v", err)
	}
	if pw != "legacy-password" {
		t.Fatalf("password = %q, want legacy-password", pw)
	}

	var withPassword []byte
	err = svc.WithRevealedPassword(context.Background(), id, func(_ Session, pw []byte) error {
		withPassword = append([]byte(nil), pw...)
		return nil
	})
	if err != nil {
		t.Fatalf("with revealed previous-key password: %v", err)
	}
	if string(withPassword) != "legacy-password" {
		t.Fatalf("with revealed password = %q, want legacy-password", withPassword)
	}
}

func TestService_GetTouchesUnexpiredSession(t *testing.T) {
	repo := &stubRepo{}
	id := uuid.New()
	repo.got = map[uuid.UUID]Session{
		id: {
			ID:              id,
			EmailAccountID:  uuid.New(),
			OwnerEmail:      "user@example.com",
			CSRFToken:       "csrf",
			IMAPPasswordEnc: []byte{1},
			IP:              net.ParseIP("127.0.0.1"),
			ExpiresAt:       time.Now().UTC().Add(time.Hour),
		},
	}
	svc := NewService(repo, testEncKeyring(t), time.Hour)

	got, err := svc.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.ID != id {
		t.Fatal("session id mismatch")
	}
	if len(repo.touched) != 1 || repo.touched[0] != id {
		t.Fatalf("touch calls: %+v", repo.touched)
	}
}

func TestService_GetRejectsExpiredSession(t *testing.T) {
	repo := &stubRepo{}
	id := uuid.New()
	repo.got = map[uuid.UUID]Session{
		id: {
			ID:        id,
			ExpiresAt: time.Now().UTC().Add(-time.Second),
		},
	}
	svc := NewService(repo, testEncKeyring(t), time.Hour)

	_, err := svc.Get(context.Background(), id)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("error: got %v, want ErrNotFound", err)
	}
	if len(repo.touched) != 0 {
		t.Fatalf("expired session touched: %+v", repo.touched)
	}
}

func TestService_RevealPasswordHonorsCanceledContext(t *testing.T) {
	repo := &stubRepo{}
	svc := NewService(repo, testEncKeyring(t), time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err := svc.RevealPassword(ctx, uuid.New())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error: got %v, want context.Canceled", err)
	}
	if len(repo.gets) != 0 {
		t.Fatalf("get calls after cancellation: %d", len(repo.gets))
	}
}

// TestService_RevealPasswordMissing maps store ErrNotFound through to
// the caller so the http layer can render a 401.
func TestService_RevealPasswordMissing(t *testing.T) {
	svc := NewService(&stubRepo{}, testEncKeyring(t), time.Hour)
	if _, _, err := svc.RevealPassword(context.Background(), uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("error: got %v, want ErrNotFound", err)
	}
}

// TestService_Logout confirms the service delegates to Store.Delete.
func TestService_Logout(t *testing.T) {
	repo := &stubRepo{}
	svc := NewService(repo, testEncKeyring(t), time.Hour)
	id := uuid.New()
	if err := svc.Logout(context.Background(), id); err != nil {
		t.Fatalf("logout: %v", err)
	}
	if len(repo.deleted) != 1 || repo.deleted[0] != id {
		t.Fatalf("logout did not delete the right id: %+v", repo.deleted)
	}
}
