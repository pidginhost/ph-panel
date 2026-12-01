package cryptobox

import (
	"encoding/hex"
	"strings"
	"testing"
)

func keyA() string {
	b := make([]byte, keyBytes)
	for i := range b {
		b[i] = byte(i)
	}
	return hex.EncodeToString(b)
}

func keyB() string {
	b := make([]byte, keyBytes)
	for i := range b {
		b[i] = byte(255 - i)
	}
	return hex.EncodeToString(b)
}

func TestKeyringEncryptDecryptPrimary(t *testing.T) {
	kr, err := NewKeyring(keyA(), "")
	if err != nil {
		t.Fatal(err)
	}
	ct, err := kr.Encrypt([]byte("imap-pw"))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := kr.Decrypt(ct)
	if err != nil {
		t.Fatal(err)
	}
	if string(pt) != "imap-pw" {
		t.Errorf("got %q, want imap-pw", pt)
	}
}

// During rotation the keyring decrypts data sealed under the previous key
// while encrypting new data with the primary.
func TestKeyringDecryptsPreviousKey(t *testing.T) {
	legacy, err := Encrypt([]byte("legacy"), keyA())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := NewKeyring(keyB(), keyA())
	if err != nil {
		t.Fatal(err)
	}
	pt, err := kr.Decrypt(legacy)
	if err != nil {
		t.Fatalf("keyring must fall back to previous key: %v", err)
	}
	if string(pt) != "legacy" {
		t.Errorf("got %q, want legacy", pt)
	}
}

func TestKeyringEncryptsWithPrimary(t *testing.T) {
	kr, err := NewKeyring(keyB(), keyA())
	if err != nil {
		t.Fatal(err)
	}
	ct, err := kr.Encrypt([]byte("fresh"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decrypt(ct, keyA()); err == nil {
		t.Error("must encrypt under primary, not previous")
	}
	if _, err := Decrypt(ct, keyB()); err != nil {
		t.Errorf("primary must decrypt fresh data: %v", err)
	}
}

func TestKeyringRejectsEqualKeys(t *testing.T) {
	_, err := NewKeyring(keyA(), keyA())
	if err == nil || !strings.Contains(err.Error(), "differ") {
		t.Errorf("equal previous must be rejected, got %v", err)
	}
}

func TestKeyringRejectsEqualKeysWithDifferentHexCase(t *testing.T) {
	_, err := NewKeyring(strings.ToUpper(keyA()), keyA())
	if err == nil || !strings.Contains(err.Error(), "differ") {
		t.Errorf("case-varied equal previous must be rejected, got %v", err)
	}
}

func TestKeyringRejectsInvalidPrevious(t *testing.T) {
	if _, err := NewKeyring(keyA(), "nothex"); err == nil {
		t.Error("invalid previous key must be rejected")
	}
}

func TestKeyringRejectsInvalidPrimary(t *testing.T) {
	if _, err := NewKeyring("short", ""); err == nil {
		t.Error("invalid primary key must be rejected")
	}
}

func TestKeyringConfigured(t *testing.T) {
	var nilKR *Keyring
	if nilKR.Configured() {
		t.Error("nil keyring must report not configured")
	}
	kr, _ := NewKeyring(keyA(), "")
	if !kr.Configured() {
		t.Error("keyring with primary must report configured")
	}
}
