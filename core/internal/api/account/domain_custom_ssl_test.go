package account

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

// generateRSACert builds a self-signed RSA leaf for one DNS name.
// Uses 2048-bit keys (smallest size most browsers accept) so the
// test stays fast; nothing here checks key strength.
func generateRSACert(t *testing.T, host string) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		DNSNames:     []string{host},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER := x509.MarshalPKCS1PrivateKey(key)
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM
}

func TestParseLeafCertAndCoverage(t *testing.T) {
	certPEM, _ := generateRSACert(t, "example.com")
	leaf, err := parseLeafCert(certPEM)
	if err != nil {
		t.Fatalf("parseLeafCert: %v", err)
	}
	if !certCoversName(leaf, "example.com") {
		t.Error("expected cert to cover example.com")
	}
	if certCoversName(leaf, "other.org") {
		t.Error("expected cert NOT to cover other.org")
	}
}

func TestKeyMatchesCertRSA(t *testing.T) {
	certPEM, keyPEM := generateRSACert(t, "example.com")
	leaf, err := parseLeafCert(certPEM)
	if err != nil {
		t.Fatalf("parseLeafCert: %v", err)
	}
	if err := keyMatchesCert(keyPEM, leaf); err != nil {
		t.Errorf("keyMatchesCert (matched pair): %v", err)
	}

	_, otherKey := generateRSACert(t, "other.com")
	if err := keyMatchesCert(otherKey, leaf); err == nil {
		t.Error("expected mismatched key to fail")
	}
}

func TestKeyMatchesCertECDSA(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "ec.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		DNSNames:     []string{"ec.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, _ := x509.MarshalECPrivateKey(key)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	leaf, err := parseLeafCert(certPEM)
	if err != nil {
		t.Fatalf("parseLeafCert: %v", err)
	}
	if err := keyMatchesCert(keyPEM, leaf); err != nil {
		t.Errorf("keyMatchesCert (ecdsa): %v", err)
	}
}
