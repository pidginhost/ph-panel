package crypto

import (
	"encoding/hex"
	"testing"
)

func testKey() string {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	return hex.EncodeToString(key)
}

func TestEncryptDecrypt(t *testing.T) {
	key := testKey()
	plaintext := []byte("secret password 123")

	encrypted, err := Encrypt(plaintext, key)
	if err != nil {
		t.Fatal(err)
	}

	decrypted, err := Decrypt(encrypted, key)
	if err != nil {
		t.Fatal(err)
	}

	if string(decrypted) != string(plaintext) {
		t.Errorf("got %q, want %q", decrypted, plaintext)
	}
}

func TestDifferentNonces(t *testing.T) {
	key := testKey()
	plaintext := []byte("same input")

	enc1, _ := Encrypt(plaintext, key)
	enc2, _ := Encrypt(plaintext, key)

	if string(enc1) == string(enc2) {
		t.Error("two encryptions of the same plaintext should differ (random nonce)")
	}
}

func TestWrongKey(t *testing.T) {
	key1 := testKey()
	key2 := hex.EncodeToString(make([]byte, 32))

	encrypted, _ := Encrypt([]byte("data"), key1)
	_, err := Decrypt(encrypted, key2)
	if err == nil {
		t.Error("expected error with wrong key")
	}
}

func TestInvalidKeyLength(t *testing.T) {
	_, err := Encrypt([]byte("x"), "tooshort")
	if err == nil {
		t.Error("expected error for short key")
	}
}
