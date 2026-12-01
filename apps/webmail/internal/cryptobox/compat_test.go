//go:build compat

// Compat tests prove that this module's cryptobox is wire-compatible with
// phpanel/core/internal/crypto. They are hidden behind a build tag so normal
// `go test ./...` runs do not depend on `go run` succeeding on the core
// module path.
package cryptobox

import (
	"bytes"
	"encoding/hex"
	"os/exec"
	"strings"
	"testing"
)

// TestCoreCompat checks the fixed core vector from the plan and both runtime
// directions: core encrypts for webmail, and webmail encrypts for rotation.
func TestCoreCompat(t *testing.T) {
	t.Run("fixed core vector decrypts in webmail", func(t *testing.T) {
		const hexKey = "0000000000000000000000000000000000000000000000000000000000000001"
		const hexCipher = "000102030405060708090a0bc64531fd678c74f8c41eabeb52d0e41a64019e6dc8eeb7a619e925c057"
		raw, err := hex.DecodeString(hexCipher)
		if err != nil {
			t.Fatalf("decode fixed vector: %v", err)
		}
		got, err := Decrypt(raw, hexKey)
		if err != nil {
			t.Fatalf("decrypt fixed vector: %v", err)
		}
		if !bytes.Equal(got, []byte("compat-string")) {
			t.Fatalf("compat mismatch: got %q want %q", got, "compat-string")
		}
	})

	t.Run("core ciphertext decrypts in webmail", func(t *testing.T) {
		const hexKey = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
		const plaintext = "core-compat-string"
		gotHex := runCoreEncryptTool(t,
			"--key", hexKey,
			"--plaintext", plaintext,
		)
		raw, err := hex.DecodeString(gotHex)
		if err != nil {
			t.Fatalf("decode ciphertext hex %q: %v", gotHex, err)
		}
		got, err := Decrypt(raw, hexKey)
		if err != nil {
			t.Fatalf("cryptobox decrypt: %v", err)
		}
		if !bytes.Equal(got, []byte(plaintext)) {
			t.Fatalf("compat mismatch: got %q want %q", got, plaintext)
		}
	})

	t.Run("webmail ciphertext decrypts in core", func(t *testing.T) {
		const hexKey = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
		const plaintext = "webmail-compat-string"
		enc, err := Encrypt([]byte(plaintext), hexKey)
		if err != nil {
			t.Fatalf("cryptobox encrypt: %v", err)
		}
		gotHex := runCoreEncryptTool(t,
			"--key", hexKey,
			"--ciphertext-hex", hex.EncodeToString(enc),
		)
		got, err := hex.DecodeString(gotHex)
		if err != nil {
			t.Fatalf("decode plaintext hex %q: %v", gotHex, err)
		}
		if !bytes.Equal(got, []byte(plaintext)) {
			t.Fatalf("core decrypt mismatch: got %q want %q", got, plaintext)
		}
	})
}

func runCoreEncryptTool(t *testing.T, args ...string) string {
	t.Helper()
	// #nosec G204 -- compat test invokes go against a repo-local package with constant test arguments.
	cmd := exec.Command("go", append([]string{"run", "./internal/crypto/cmd/encrypt-tool"}, args...)...)
	cmd.Dir = "../../../../core"
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("encrypt-tool: %v\nstderr: %s", err, stderr.String())
	}
	hexOut := strings.TrimSpace(stdout.String())
	if hexOut == "" {
		t.Fatalf("encrypt-tool produced no output; stderr: %s", stderr.String())
	}
	return hexOut
}
