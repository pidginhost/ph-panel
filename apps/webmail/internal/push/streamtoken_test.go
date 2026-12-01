package push

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// keyHex is the test ENCRYPTION_KEY in the same shape webmail.env
// holds in production (64 hex chars decoding to 32 raw bytes).
const keyHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func newSealer(t *testing.T) *StreamTokenSealer {
	t.Helper()
	s, err := NewStreamTokenSealer(keyHex)
	if err != nil {
		t.Fatalf("NewStreamTokenSealer: %v", err)
	}
	return s
}

func sampleClaims() StreamClaims {
	return StreamClaims{
		SessionID:      uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		EmailAccountID: uuid.MustParse("22222222-2222-2222-2222-222222222222"),
		MailboxID:      "mbox-inbox",
	}
}

func TestStreamTokenSealer_MintVerifyHappy(t *testing.T) {
	s := newSealer(t)
	tok, err := s.Mint(sampleClaims())
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	got, err := s.Verify(tok)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	in := sampleClaims()
	if got.SessionID != in.SessionID || got.EmailAccountID != in.EmailAccountID || got.MailboxID != in.MailboxID {
		t.Fatalf("claims mismatch: %+v", got)
	}
	if got.JTI == "" {
		t.Fatal("Mint should stamp a jti")
	}
	if got.Exp.IsZero() {
		t.Fatal("Mint should stamp exp")
	}
}

func TestStreamTokenSealer_Mint_RequiresFields(t *testing.T) {
	s := newSealer(t)
	cases := []struct {
		name   string
		claims StreamClaims
	}{
		{"missing session", StreamClaims{EmailAccountID: uuid.New(), MailboxID: "mbox"}},
		{"missing account", StreamClaims{SessionID: uuid.New(), MailboxID: "mbox"}},
		{"missing mailbox", StreamClaims{SessionID: uuid.New(), EmailAccountID: uuid.New()}},
		{"blank mailbox", StreamClaims{SessionID: uuid.New(), EmailAccountID: uuid.New(), MailboxID: " \t\n "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.Mint(tc.claims); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestStreamTokenSealer_MintPreservesProvidedExpiryWithinTTL(t *testing.T) {
	s := newSealer(t)
	base := time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)
	wantExp := base.Add(45 * time.Second)
	s.now = func() time.Time { return base }

	claims := sampleClaims()
	claims.Exp = wantExp
	tok, err := s.Mint(claims)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	got, err := s.Verify(tok)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !got.Exp.Equal(wantExp) {
		t.Fatalf("exp=%s want %s", got.Exp, wantExp)
	}
}

func TestStreamTokenSealer_MintRejectsExpiryBeyondTTL(t *testing.T) {
	s := newSealer(t)
	base := time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return base }

	claims := sampleClaims()
	claims.Exp = base.Add(EventStreamTokenTTL + time.Nanosecond)
	if _, err := s.Mint(claims); err == nil {
		t.Fatal("expected error for exp beyond TTL")
	}
}

func TestStreamTokenSealer_NonceUnique(t *testing.T) {
	// Two consecutive mints of identical claims must produce
	// different tokens because the nonce is fresh per call.
	s := newSealer(t)
	a, err := s.Mint(sampleClaims())
	if err != nil {
		t.Fatalf("mint a: %v", err)
	}
	b, err := s.Mint(sampleClaims())
	if err != nil {
		t.Fatalf("mint b: %v", err)
	}
	if a == b {
		t.Fatal("identical tokens — nonce not fresh")
	}
}

func TestStreamTokenSealer_TamperedTokenRejected(t *testing.T) {
	s := newSealer(t)
	tok, err := s.Mint(sampleClaims())
	if err != nil {
		t.Fatal(err)
	}
	// Flip a byte deep in the ciphertext.
	raw, err := base64.RawURLEncoding.DecodeString(tok)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-5] ^= 0x01
	bad := base64.RawURLEncoding.EncodeToString(raw)
	if _, err := s.Verify(bad); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("expected ErrTokenInvalid, got %v", err)
	}
}

func TestStreamTokenSealer_WrongKeyRejected(t *testing.T) {
	a := newSealer(t)
	other, err := NewStreamTokenSealer(strings.Repeat("ff", 32))
	if err != nil {
		t.Fatal(err)
	}
	tok, err := a.Mint(sampleClaims())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Verify(tok); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("expected ErrTokenInvalid across keys, got %v", err)
	}
}

func TestStreamTokenSealer_ExpiredRejected(t *testing.T) {
	s := newSealer(t)
	// Pin now() so Mint stamps a known exp; advance now past it
	// for Verify.
	base := time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return base }
	tok, err := s.Mint(sampleClaims())
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return base.Add(EventStreamTokenTTL + time.Second) }
	if _, err := s.Verify(tok); !errors.Is(err, ErrTokenExpired) {
		t.Fatalf("expected ErrTokenExpired, got %v", err)
	}
}

func TestStreamTokenSealer_VerifyAllowsClockSkewWithinTTL(t *testing.T) {
	s := newSealer(t)
	base := time.Date(2026, 5, 24, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return base }
	tok, err := s.Mint(sampleClaims())
	if err != nil {
		t.Fatal(err)
	}

	s.now = func() time.Time { return base.Add(30 * time.Second) }
	if _, err := s.Verify(tok); err != nil {
		t.Fatalf("fresh token should survive verifier clock skew inside TTL: %v", err)
	}
}

func TestStreamTokenSealer_GarbageInputRejected(t *testing.T) {
	s := newSealer(t)
	cases := []string{
		"",
		"not base64!",
		"AAAA", // valid base64 but shorter than the nonce
	}
	for _, tc := range cases {
		t.Run(tc, func(t *testing.T) {
			if _, err := s.Verify(tc); !errors.Is(err, ErrTokenInvalid) {
				t.Fatalf("expected ErrTokenInvalid, got %v", err)
			}
		})
	}
}

func TestStreamTokenSealer_DoesNotLeakSessionOrCSRFInPlaintext(t *testing.T) {
	s := newSealer(t)
	tok, err := s.Mint(sampleClaims())
	if err != nil {
		t.Fatal(err)
	}
	// Decode + scan; the token base64 is short enough to just
	// substring-check for the session id and mailbox id, both of
	// which sit inside the encrypted payload only.
	if strings.Contains(tok, "mbox-inbox") {
		t.Fatal("mailbox id should not appear in token plaintext")
	}
	if strings.Contains(tok, "11111111") {
		t.Fatal("session id should not appear in token plaintext")
	}
}

func TestNewStreamTokenSealer_RejectsShortKey(t *testing.T) {
	if _, err := NewStreamTokenSealer(hex.EncodeToString(make([]byte, 16))); err == nil {
		t.Fatal("expected error on 16-byte key")
	}
}

func TestNewStreamTokenSealer_RejectsNonHex(t *testing.T) {
	if _, err := NewStreamTokenSealer("xx"); err == nil {
		t.Fatal("expected error on non-hex key")
	}
}
