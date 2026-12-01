// EventStream token: AEAD-sealed claims that authorize a webmail SSE
// stream for one session + mailbox.
//
// Native EventSource cannot set custom headers, so authorizing
// `GET /api/events` needs something other than X-CSRF-Token. The
// design (see docs/superpowers/specs/2026-05-24-webmail-phase-3-push-design.md)
// is a short-lived opaque token minted via a normal authenticated RPC
// then handed back to EventSource through the URL query string. The
// token is AEAD-sealed with a key derived from ENCRYPTION_KEY so it
// never leaks the session id, CSRF cookie value, or mailbox id in
// plaintext, and the server can verify it without a token table —
// the AEAD tag is the only thing that needs to be trusted.
//
// Wire shape:
//
//   base64url( nonce(12) || ciphertext(claims_json) || tag(16) )
//
// The HKDF info ties the derived key to this specific purpose so a
// future use of ENCRYPTION_KEY for a different sealed token (Phase
// 4 calendar invites, Phase 6 S/MIME) cannot accidentally decrypt
// one of these.

package push

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"
)

// EventStreamTokenTTL is the maximum lifetime of one minted token.
// Native EventSource auto-reconnect may reuse the same token until
// expiry; after expiry the SPA mints a new one.
const EventStreamTokenTTL = 120 * time.Second

// hkdfInfo binds the derived key to this specific token purpose.
// Any future AEAD use of ENCRYPTION_KEY must pick a different info
// string so the two keyspaces stay disjoint.
var hkdfInfo = []byte("webmail.event-stream-token.v1")

// Errors callers can switch on.
var (
	// ErrTokenExpired is returned when claims.Exp is in the past.
	ErrTokenExpired = errors.New("push: event stream token expired")
	// ErrTokenInvalid is returned for tag mismatch, malformed
	// payload, decode error, or any other "this token is not from
	// us" condition. The caller MUST NOT distinguish between
	// reasons in the response — that would help an attacker.
	ErrTokenInvalid = errors.New("push: event stream token invalid")
)

// StreamClaims is the per-token authorization context. session_id,
// email_account_id, and mailbox_id together let the SSE handler
// reject a token that does not match the cookie-backed session OR
// the requested mailbox. jti exists so a future replay-defense
// table can deny re-used tokens without re-encoding the claims.
type StreamClaims struct {
	SessionID      uuid.UUID `json:"session_id"`
	EmailAccountID uuid.UUID `json:"email_account_id"`
	MailboxID      string    `json:"mailbox_id"`
	JTI            string    `json:"jti"`
	Exp            time.Time `json:"exp"`
}

// StreamTokenSealer mints + verifies event-stream tokens. Construct
// one per webmail process via NewStreamTokenSealer using the
// encoded ENCRYPTION_KEY; the AEAD is goroutine-safe so the same
// sealer can serve every concurrent SSE handler.
type StreamTokenSealer struct {
	aead aeadSealer
	now  func() time.Time // overridable for tests
}

// aeadSealer is the narrow surface StreamTokenSealer needs. The
// production type is *chacha20poly1305.Cipher's interface; tests
// could substitute a deterministic fake but in practice the unit
// tests use the real AEAD with an injected nonce source.
type aeadSealer interface {
	Seal(dst, nonce, plaintext, additionalData []byte) []byte
	Open(dst, nonce, ciphertext, additionalData []byte) ([]byte, error)
	NonceSize() int
}

// NewStreamTokenSealer derives the AEAD key from the encoded
// ENCRYPTION_KEY (the same 64-char hex value `webmail.env` holds for
// cryptobox + session encryption) and returns a sealer ready to
// mint tokens.
//
// The 32 raw bytes of ENCRYPTION_KEY become the HKDF input keying
// material; the salt is empty (an empty salt is HKDF-spec
// equivalent to a zero-byte salt of the hash output length) and the
// info string is hkdfInfo so this purpose has its own key.
func NewStreamTokenSealer(encryptionKeyHex string) (*StreamTokenSealer, error) {
	raw, err := decodeEncryptionKey(encryptionKeyHex)
	if err != nil {
		return nil, fmt.Errorf("push: derive stream-token key: %w", err)
	}
	derived := make([]byte, chacha20poly1305.KeySize)
	if _, err := io.ReadFull(hkdf.New(sha256New, raw, nil, hkdfInfo), derived); err != nil {
		return nil, fmt.Errorf("push: hkdf expand: %w", err)
	}
	aead, err := chacha20poly1305.New(derived)
	if err != nil {
		return nil, fmt.Errorf("push: build aead: %w", err)
	}
	return &StreamTokenSealer{aead: aead, now: time.Now}, nil
}

// Mint seals the given claims (with Exp stamped if zero). The
// returned token is base64url-encoded for safe URL transit.
//
// Mint generates a fresh random nonce per call; AEAD nonce reuse on
// the same key is catastrophic, so we use crypto/rand for every
// token instead of a counter. The nonce ships inline at the front
// of the token; decryption recovers it before calling Open.
func (s *StreamTokenSealer) Mint(claims StreamClaims) (string, error) {
	if claims.SessionID == uuid.Nil || claims.EmailAccountID == uuid.Nil {
		return "", errors.New("push: Mint requires non-zero session + account ids")
	}
	claims.MailboxID = strings.TrimSpace(claims.MailboxID)
	if claims.MailboxID == "" {
		return "", errors.New("push: Mint requires mailbox id")
	}
	if claims.JTI == "" {
		claims.JTI = uuid.NewString()
	}
	now := s.currentTime()
	if claims.Exp.IsZero() {
		claims.Exp = now.Add(EventStreamTokenTTL)
	} else {
		claims.Exp = claims.Exp.UTC()
		if !claims.Exp.After(now) {
			return "", errors.New("push: Mint requires future exp")
		}
		if claims.Exp.After(now.Add(EventStreamTokenTTL)) {
			return "", errors.New("push: Mint exp exceeds event stream token ttl")
		}
	}
	plaintext, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("push: marshal claims: %w", err)
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("push: random nonce: %w", err)
	}
	sealed := s.aead.Seal(nil, nonce, plaintext, nil)
	out := make([]byte, 0, len(nonce)+len(sealed))
	out = append(out, nonce...)
	out = append(out, sealed...)
	return base64.RawURLEncoding.EncodeToString(out), nil
}

// Verify decodes + opens a token. Returns ErrTokenExpired when the
// AEAD verified but the claims have expired, ErrTokenInvalid for
// every other failure (decode error, tag mismatch, JSON garbage,
// missing required fields, etc.). The caller MUST surface only one
// generic error code; distinguishing reasons is a side-channel.
func (s *StreamTokenSealer) Verify(token string) (StreamClaims, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return StreamClaims{}, ErrTokenInvalid
	}
	if len(raw) < s.aead.NonceSize() {
		return StreamClaims{}, ErrTokenInvalid
	}
	nonce, sealed := raw[:s.aead.NonceSize()], raw[s.aead.NonceSize():]
	plaintext, err := s.aead.Open(nil, nonce, sealed, nil)
	if err != nil {
		return StreamClaims{}, ErrTokenInvalid
	}
	var claims StreamClaims
	if err := json.Unmarshal(plaintext, &claims); err != nil {
		return StreamClaims{}, ErrTokenInvalid
	}
	if claims.SessionID == uuid.Nil || claims.EmailAccountID == uuid.Nil || claims.MailboxID == "" || claims.JTI == "" || claims.Exp.IsZero() {
		return StreamClaims{}, ErrTokenInvalid
	}
	if !s.currentTime().Before(claims.Exp) {
		return claims, ErrTokenExpired
	}
	return claims, nil
}

func (s *StreamTokenSealer) currentTime() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

// decodeEncryptionKey reuses the same encoding webmail.env uses for
// cryptobox + session keys: 32 raw bytes encoded as 64 hex chars.
func decodeEncryptionKey(s string) ([]byte, error) {
	raw, err := hex.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("hex decode: %w", err)
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("encryption key must decode to 32 bytes, got %d", len(raw))
	}
	return raw, nil
}
