package cryptobox

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func testKey(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	return hex.EncodeToString(key)
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	key := testKey(t)
	plain := []byte("hunter2-imap-password")
	enc, err := Encrypt(plain, key)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	got, err := Decrypt(enc, key)
	if err != nil {
		t.Fatalf("decrypt: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("round-trip mismatch: %q", got)
	}
}

func TestDecryptWrongKey(t *testing.T) {
	enc, err := Encrypt([]byte("secret"), testKey(t))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	other := make([]byte, 32)
	for i := range other {
		other[i] = 0xFF
	}
	if _, err := Decrypt(enc, hex.EncodeToString(other)); err == nil {
		t.Fatal("decrypt with wrong key should error")
	}
}

func TestInvalidKeyLength(t *testing.T) {
	if _, err := Encrypt([]byte("x"), "deadbeef"); err == nil {
		t.Fatal("encrypt with short key should error")
	}
}
