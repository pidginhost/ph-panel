package desktop

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"

	"github.com/zalando/go-keyring"
)

const (
	keyringService = "phpanel-file-manager"
	keyringUser    = "encryption-key"
)

// getOrCreateEncryptionKey retrieves the encryption key from the OS keychain,
// or generates and stores a new one if none exists.
// - macOS: uses Keychain
// - Windows: uses Credential Manager
// - Linux: uses Secret Service (GNOME Keyring / KWallet)
func getOrCreateEncryptionKey() ([]byte, error) {
	// Try to retrieve existing key
	encoded, err := keyring.Get(keyringService, keyringUser)
	if err == nil {
		return base64.StdEncoding.DecodeString(encoded)
	}

	// Generate new 32-byte key (AES-256)
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("generate encryption key: %w", err)
	}

	// Store in OS keychain
	encoded = base64.StdEncoding.EncodeToString(key)
	if err := keyring.Set(keyringService, keyringUser, encoded); err != nil {
		return nil, fmt.Errorf("store encryption key in keychain: %w", err)
	}

	return key, nil
}

// encrypt encrypts plaintext using AES-256-GCM.
func encrypt(plaintext, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}

	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}

// decrypt decrypts AES-256-GCM ciphertext.
func decrypt(ciphertext, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	nonceSize := gcm.NonceSize()
	if len(ciphertext) < nonceSize {
		return nil, fmt.Errorf("ciphertext too short")
	}

	nonce, ciphertext := ciphertext[:nonceSize], ciphertext[nonceSize:]
	return gcm.Open(nil, nonce, ciphertext, nil)
}
