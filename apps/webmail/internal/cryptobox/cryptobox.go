// Package cryptobox provides AES-256-GCM helpers that are byte-for-byte
// compatible with phpanel/core/internal/crypto. The wire format is:
//
//	<12-byte nonce> || ciphertext+tag
//
// Keys are 32-byte values supplied as hex strings. Do not change the wire
// format; it must match core so encryption-key rotation can update webmail
// columns through the panel's RotationPlan().
package cryptobox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

const (
	keyBytes   = 32
	nonceBytes = 12
)

// Encrypt seals plaintext with AES-256-GCM using the supplied hex key.
// The returned ciphertext is `nonce || sealed-body` so it can be persisted
// as a single BYTEA column and round-tripped through core/internal/crypto.
func Encrypt(plaintext []byte, hexKey string) ([]byte, error) {
	key, err := decodeKey(hexKey)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("cryptobox: new cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("cryptobox: new gcm: %w", err)
	}
	nonce := make([]byte, nonceBytes)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("cryptobox: nonce: %w", err)
	}
	out := make([]byte, 0, nonceBytes+len(plaintext)+gcm.Overhead())
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, plaintext, nil)
	return out, nil
}

// Decrypt opens a ciphertext produced by Encrypt (or by core's Encrypt).
// The wire format must be `nonce || sealed-body`; anything shorter than
// the nonce is rejected immediately rather than passed to the GCM open.
func Decrypt(ciphertext []byte, hexKey string) ([]byte, error) {
	if len(ciphertext) < nonceBytes {
		return nil, errors.New("cryptobox: ciphertext too short")
	}
	key, err := decodeKey(hexKey)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("cryptobox: new cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("cryptobox: new gcm: %w", err)
	}
	nonce := ciphertext[:nonceBytes]
	body := ciphertext[nonceBytes:]
	return gcm.Open(nil, nonce, body, nil)
}

func decodeKey(hexKey string) ([]byte, error) {
	raw, err := hex.DecodeString(hexKey)
	if err != nil {
		return nil, fmt.Errorf("cryptobox: hex key: %w", err)
	}
	if len(raw) != keyBytes {
		return nil, fmt.Errorf("cryptobox: key length %d, want %d", len(raw), keyBytes)
	}
	return raw, nil
}
