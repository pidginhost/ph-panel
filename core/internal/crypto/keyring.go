package crypto

import (
	"bytes"
	"encoding/hex"
	"fmt"
)

// Keyring holds the encryption keys an online ENCRYPTION_KEY rotation needs:
// a primary used for all new encryption, and an optional previous key kept
// valid for decryption only. Decrypt tries the primary first, then the
// previous, so data written under the old key stays readable without a
// stop-the-world re-encrypt. Encrypt always uses the primary, so freshly
// written data migrates to the new key as it is rewritten.
type Keyring struct {
	primary  string
	previous string
}

// NewKeyring builds a Keyring from hex-encoded keys. An empty primary is
// allowed and yields an unconfigured keyring whose Encrypt/Decrypt fail
// lazily, matching the historical behaviour of a panel started with no
// ENCRYPTION_KEY. Any non-empty key must be valid 32-byte hex, and previous
// (the rotation fallback) must differ from primary so a misconfiguration
// leaving both equal is caught rather than silently providing no fallback.
func NewKeyring(primary, previous string) (*Keyring, error) {
	var primaryKey []byte
	if primary != "" {
		key, err := decodeHexKey(primary)
		if err != nil {
			return nil, fmt.Errorf("primary encryption key: %w", err)
		}
		primaryKey = key
	}
	if previous != "" {
		previousKey, err := decodeHexKey(previous)
		if err != nil {
			return nil, fmt.Errorf("previous encryption key: %w", err)
		}
		if primary != "" && bytes.Equal(previousKey, primaryKey) {
			return nil, fmt.Errorf("previous encryption key must differ from primary")
		}
	}
	return &Keyring{primary: primary, previous: previous}, nil
}

// Configured reports whether a primary key is set. It is nil-safe so call
// sites that skip encryption when ENCRYPTION_KEY is unset can guard on it
// without a separate flag.
func (k *Keyring) Configured() bool {
	return k != nil && k.primary != ""
}

// Encrypt encrypts plaintext under the primary key.
func (k *Keyring) Encrypt(plaintext []byte) ([]byte, error) {
	return Encrypt(plaintext, k.primary)
}

// Decrypt decrypts ciphertext, trying the primary key first then falling
// back to the previous key during a rotation window. If neither succeeds the
// primary's error is returned, since the previous key is a transient
// fallback and its failure is not the meaningful one to surface. AES-GCM
// authenticates every decrypt, so a wrong key always errors rather than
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

func decodeHexKey(hexKey string) ([]byte, error) {
	key, err := hex.DecodeString(hexKey)
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("must be 32 bytes hex-encoded")
	}
	return key, nil
}
