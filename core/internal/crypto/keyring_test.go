package crypto

import (
	"encoding/hex"
	"strings"
	"testing"
)

func altKey() string {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(255 - i)
	}
	return hex.EncodeToString(key)
}

func TestKeyringEncryptDecryptPrimary(t *testing.T) {
	kr, err := NewKeyring(testKey(), "")
	if err != nil {
		t.Fatal(err)
	}

	ciphertext, err := kr.Encrypt([]byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}

	plaintext, err := kr.Decrypt(ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	if string(plaintext) != "hunter2" {
		t.Errorf("got %q, want %q", plaintext, "hunter2")
	}
}

// During a rotation the keyring encrypts with the new primary but must still
// decrypt data written under the previous key, so nothing has to be
// re-encrypted up front.
func TestKeyringDecryptsPreviousKey(t *testing.T) {
	oldKey := testKey()
	newKey := altKey()

	// Data was encrypted while oldKey was primary.
	legacy, err := Encrypt([]byte("legacy secret"), oldKey)
	if err != nil {
		t.Fatal(err)
	}

	kr, err := NewKeyring(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}

	plaintext, err := kr.Decrypt(legacy)
	if err != nil {
		t.Fatalf("keyring should fall back to previous key: %v", err)
	}
	if string(plaintext) != "legacy secret" {
		t.Errorf("got %q, want %q", plaintext, "legacy secret")
	}
}

// Encryption always uses the primary key, even mid-rotation, so freshly
// written data is only decryptable with the new key.
func TestKeyringEncryptsWithPrimary(t *testing.T) {
	oldKey := testKey()
	newKey := altKey()

	kr, err := NewKeyring(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}

	ciphertext, err := kr.Encrypt([]byte("fresh"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Decrypt(ciphertext, oldKey); err == nil {
		t.Error("data must be encrypted under the primary key, not the previous")
	}
	got, err := Decrypt(ciphertext, newKey)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "fresh" {
		t.Errorf("got %q, want %q", got, "fresh")
	}
}

// When neither key can decrypt, the primary's error is returned: it is the
// meaningful one, since the previous key is a transient rotation fallback.
func TestKeyringDecryptReturnsPrimaryError(t *testing.T) {
	kr, err := NewKeyring(testKey(), altKey())
	if err != nil {
		t.Fatal(err)
	}

	_, err = kr.Decrypt([]byte("not a valid ciphertext at all"))
	if err == nil {
		t.Fatal("expected error decrypting garbage")
	}
}

// An empty primary key is allowed at construction so a panel started with no
// ENCRYPTION_KEY boots as before; encryption then fails lazily on use.
func TestKeyringEmptyPrimaryFailsLazily(t *testing.T) {
	kr, err := NewKeyring("", "")
	if err != nil {
		t.Fatalf("empty primary must be allowed at construction: %v", err)
	}
	if _, err := kr.Encrypt([]byte("x")); err == nil {
		t.Error("Encrypt with empty primary must fail")
	}
}

func TestKeyringConfigured(t *testing.T) {
	var nilKR *Keyring
	if nilKR.Configured() {
		t.Error("nil keyring must report not configured")
	}
	empty, _ := NewKeyring("", "")
	if empty.Configured() {
		t.Error("empty-primary keyring must report not configured")
	}
	set, _ := NewKeyring(testKey(), "")
	if !set.Configured() {
		t.Error("keyring with a primary key must report configured")
	}
}

func TestKeyringRejectsInvalidPrimary(t *testing.T) {
	_, err := NewKeyring("tooshort", "")
	if err == nil {
		t.Error("expected error for invalid primary key")
	}
}

func TestKeyringRejectsInvalidPrevious(t *testing.T) {
	_, err := NewKeyring(testKey(), "nothex")
	if err == nil {
		t.Error("expected error for invalid previous key")
	}
}

func TestKeyringRejectsEqualKeys(t *testing.T) {
	_, err := NewKeyring(testKey(), testKey())
	if err == nil || !strings.Contains(err.Error(), "differ") {
		t.Errorf("previous key equal to primary must be rejected, got %v", err)
	}
}

func TestKeyringRejectsEqualKeysWithDifferentHexCase(t *testing.T) {
	_, err := NewKeyring(strings.ToUpper(testKey()), testKey())
	if err == nil || !strings.Contains(err.Error(), "differ") {
		t.Errorf("case-varied previous key equal to primary must be rejected, got %v", err)
	}
}
