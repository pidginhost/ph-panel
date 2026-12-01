package control

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

// fingerprintLeafPEM is pure — exercise it with a freshly minted
// self-signed leaf so the test does not depend on the real CA.

func TestFingerprintLeafPEM_HappyPath(t *testing.T) {
	pemBytes, _ := mintSelfSignedCertPEM(t, "test-cn")

	fp, err := fingerprintLeafPEM(pemBytes)
	if err != nil {
		t.Fatalf("fingerprintLeafPEM: %v", err)
	}
	if !strings.HasPrefix(fp, "sha256:") {
		t.Errorf("fingerprint should start with sha256: prefix, got %q", fp)
	}
	// sha256 hex is 64 chars; prefix is "sha256:" (7 chars).
	if len(fp) != 7+64 {
		t.Errorf("fingerprint wrong length: got %d, want %d", len(fp), 7+64)
	}
}

func TestFingerprintLeafPEM_EmptyInputErrors(t *testing.T) {
	_, err := fingerprintLeafPEM(nil)
	if err == nil {
		t.Error("empty input must error")
	}
	_, err = fingerprintLeafPEM([]byte("not a PEM block"))
	if err == nil {
		t.Error("garbage input must error")
	}
}

func TestFingerprintLeafPEM_WrongBlockTypeErrors(t *testing.T) {
	// A PEM block that isn't CERTIFICATE must be rejected — we do not
	// silently hash anything that happens to be PEM-wrapped.
	raw := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("nope")})
	_, err := fingerprintLeafPEM(raw)
	if err == nil {
		t.Error("non-CERTIFICATE block must error")
	}
}

func TestFingerprintLeafPEM_StableAcrossEncodings(t *testing.T) {
	// PEM re-encoding with whitespace differences must produce the same
	// fingerprint, because the fingerprint is over the DER bytes.
	pemBytes, derBytes := mintSelfSignedCertPEM(t, "stable-test")
	fp1, err := fingerprintLeafPEM(pemBytes)
	if err != nil {
		t.Fatal(err)
	}

	// Re-wrap the same DER with different line-folding.
	reEncoded := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	fp2, err := fingerprintLeafPEM(reEncoded)
	if err != nil {
		t.Fatal(err)
	}
	if fp1 != fp2 {
		t.Errorf("fingerprint depends on PEM encoding: %q vs %q", fp1, fp2)
	}
}

// mintSelfSignedCertPEM is an in-test helper — no real CA, no test
// fixture files. Used to give fingerprintLeafPEM something valid to
// chew on without coupling the test to the CA manager.
func mintSelfSignedCertPEM(t *testing.T, cn string) (pemBytes, derBytes []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
	}
	derBytes, err = x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	pemBytes = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	return pemBytes, derBytes
}
