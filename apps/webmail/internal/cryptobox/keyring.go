package cryptobox

import (
	"bytes"
	"fmt"
)

// Keyring holds the keys an online ENCRYPTION_KEY rotation needs: a primary
// used for all new encryption and an optional previous key kept valid for
// decryption only. Decrypt tries the primary then the previous, so data
// sealed under the old key stays readable without a stop-the-world
// re-encrypt; Encrypt always uses the primary so new data migrates forward.
// It mirrors phpanel/core/internal/crypto.Keyring and shares cryptobox's
// wire format, so columns rotate consistently through core's RotationPlan.
type Keyring struct {
	primary  string
	previous string
}

// NewKeyring builds a Keyring from hex-encoded keys. previous may be empty
// when no rotation is in progress. Both keys are validated as 32-byte hex,
// and previous must differ from primary so a misconfiguration leaving both
// equal is caught rather than silently providing no fallback.
func NewKeyring(primary, previous string) (*Keyring, error) {
	primaryKey, err := decodeKey(primary)
	if err != nil {
		return nil, fmt.Errorf("primary encryption key: %w", err)
	}
	if previous != "" {
		previousKey, err := decodeKey(previous)
		if err != nil {
			return nil, fmt.Errorf("previous encryption key: %w", err)
		}
		if bytes.Equal(previousKey, primaryKey) {
			return nil, fmt.Errorf("cryptobox: previous encryption key must differ from primary")
		}
	}
	return &Keyring{primary: primary, previous: previous}, nil
}

// Configured reports whether a primary key is set. Nil-safe.
func (k *Keyring) Configured() bool { return k != nil && k.primary != "" }

// Encrypt seals plaintext under the primary key.
func (k *Keyring) Encrypt(plaintext []byte) ([]byte, error) {
	return Encrypt(plaintext, k.primary)
}

// Decrypt opens ciphertext, trying the primary key then the previous key
// during a rotation window. If neither succeeds the primary's error is
// returned, since the previous key is a transient fallback. AES-GCM
// authenticates every open, so a wrong key always errors rather than
// returning garbage — the fallback cannot mask a primary-key success.
func (k *Keyring) Decrypt(ciphertext []byte) ([]byte, error) {
	plaintext, err := Decrypt(ciphertext, k.primary)
	if err == nil {
		return plaintext, nil
	}
	if k.previous != "" {
		if plaintext, prevErr := Decrypt(ciphertext, k.previous); prevErr == nil {
			return plaintext, nil
		}
	}
	return nil, err
}
