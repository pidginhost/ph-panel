// Package openpgp owns the per-mailbox OpenPGP private-key bundle +
// recipient-pubkey trust ring stores. The panel never sees the
// plaintext private key: the SPA wraps it with an Argon2id-derived
// AES-256-GCM key in the browser and the panel persists only the
// resulting ciphertext + nonce + KDF parameters.

package openpgp

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Key is one webmail_user_openpgp_key row. PrivateKeyCiphertext is
// the AES-256-GCM result of wrapping the OpenPGP private key with
// an Argon2id-derived key in the browser; the panel stores it
// opaquely and never decrypts.
type Key struct {
	ID                   uuid.UUID
	EmailAccountID       uuid.UUID
	KeyID                string
	FingerprintHex       string
	PubkeyArmored        string
	PrivateKeyCiphertext []byte
	PrivateKeyNonce      []byte
	KDFName              string
	KDFParams            map[string]any
	CreatedAt            time.Time
	RevokedAt            *time.Time
}

// KeyWire is the SPA-facing shape. PrivateKeyCiphertext + Nonce ride
// as base64; KDFParams as a nested JSON object.
type KeyWire struct {
	ID                   uuid.UUID      `json:"id"`
	KeyID                string         `json:"key_id"`
	FingerprintHex       string         `json:"fingerprint_hex"`
	PubkeyArmored        string         `json:"pubkey_armored"`
	PrivateKeyCiphertext string         `json:"private_key_ciphertext"`
	PrivateKeyNonce      string         `json:"private_key_nonce"`
	KDFName              string         `json:"kdf_name"`
	KDFParams            map[string]any `json:"kdf_params"`
	CreatedAt            time.Time      `json:"created_at"`
	RevokedAt            *time.Time     `json:"revoked_at,omitempty"`
}

// RingEntry is one webmail_user_openpgp_pubkey_ring row. Recipient
// emails are stored lowercase; the migration's CHECK constraint
// rejects mixed case at the SQL boundary.
type RingEntry struct {
	ID                  uuid.UUID
	EmailAccountID      uuid.UUID
	RecipientEmailLower string
	FingerprintHex      string
	KeyID               string
	PubkeyArmored       string
	TrustState          TrustState
	CreatedAt           time.Time
	RevokedAt           *time.Time
}

// RingEntryWire is the SPA shape for trust-ring rows.
type RingEntryWire struct {
	ID             uuid.UUID  `json:"id"`
	RecipientEmail string     `json:"recipient_email"`
	FingerprintHex string     `json:"fingerprint_hex"`
	KeyID          string     `json:"key_id"`
	PubkeyArmored  string     `json:"pubkey_armored"`
	TrustState     TrustState `json:"trust_state"`
	CreatedAt      time.Time  `json:"created_at"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
}

// TrustState matches the webmail_user_openpgp_pubkey_ring CHECK.
type TrustState string

const (
	TrustTrusted   TrustState = "trusted"
	TrustUntrusted TrustState = "untrusted"
	TrustRevoked   TrustState = "revoked"
)

// IsValid reports whether t is one of the allowlist values.
func (t TrustState) IsValid() bool {
	return t == TrustTrusted || t == TrustUntrusted || t == TrustRevoked
}

// Sentinel errors. Callers test with errors.Is.
var (
	ErrNotFound           = errors.New("openpgp: not found")
	ErrAlreadyExists      = errors.New("openpgp: key with this fingerprint already exists")
	ErrInvalidFingerprint = errors.New("openpgp: fingerprint must be 40-64 lowercase hex characters")
	ErrInvalidKeyID       = errors.New("openpgp: key_id must be 8-16 hex characters")
	ErrInvalidNonce       = errors.New("openpgp: private_key_nonce must be 12 bytes")
	ErrInvalidPubkey      = errors.New("openpgp: pubkey_armored exceeds 64 KiB or is empty")
	ErrInvalidCiphertext  = errors.New("openpgp: private_key_ciphertext exceeds 512 KiB or is empty")
	ErrInvalidKDFName     = errors.New("openpgp: kdf_name must be 'argon2id'")
	ErrInvalidKDFParams   = errors.New("openpgp: kdf_params violate Argon2id minimum parameters")
	ErrInvalidEmail       = errors.New("openpgp: recipient_email must be a 3..320 byte mailbox address")
	ErrInvalidTrustState  = errors.New("openpgp: trust_state must be 'trusted', 'untrusted', or 'revoked'")
	ErrInvalidAccountID   = errors.New("openpgp: invalid account id")
	ErrInvalidKeyRowID    = errors.New("openpgp: invalid key row id")
)
