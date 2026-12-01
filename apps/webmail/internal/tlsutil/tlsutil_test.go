package tlsutil

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadRootCAsEmptyIsSystemRoots(t *testing.T) {
	pool, err := LoadRootCAs("")
	if err != nil {
		t.Fatalf("empty: %v", err)
	}
	if pool != nil {
		t.Fatal("empty path should yield a nil pool (system roots)")
	}
}

func TestLoadRootCAsValid(t *testing.T) {
	pool, err := LoadRootCAs(writeCA(t))
	if err != nil {
		t.Fatalf("valid: %v", err)
	}
	if pool == nil {
		t.Fatal("valid CA should yield a non-nil pool")
	}
}

func TestLoadRootCAsMissingFails(t *testing.T) {
	if _, err := LoadRootCAs("/nonexistent/ca.pem"); err == nil {
		t.Fatal("missing file must fail closed")
	}
}

func TestLoadRootCAsEmptyFileFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRootCAs(path); err == nil {
		t.Fatal("empty PEM bundle must fail closed")
	}
}

func TestLoadRootCAsGarbageFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(path, []byte("not a cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRootCAs(path); err == nil {
		t.Fatal("garbage PEM must fail closed")
	}
}
