package mailclient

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
	"strings"
	"testing"
	"time"
)

func writeTestCA(t *testing.T) string {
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
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadRootCAsEmptyReturnsNil(t *testing.T) {
	pool, err := loadRootCAs("")
	if err != nil {
		t.Fatalf("empty path: %v", err)
	}
	if pool != nil {
		t.Fatal("empty path should yield a nil pool (system roots)")
	}
}

func TestLoadRootCAsValidPEM(t *testing.T) {
	pool, err := loadRootCAs(writeTestCA(t))
	if err != nil {
		t.Fatalf("valid CA: %v", err)
	}
	if pool == nil {
		t.Fatal("valid CA should yield a non-nil pool")
	}
}

func TestLoadRootCAsMissingFile(t *testing.T) {
	if _, err := loadRootCAs("/nonexistent/ca.pem"); err == nil {
		t.Fatal("missing file must error")
	}
}

func TestLoadRootCAsGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(path, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRootCAs(path); err == nil {
		t.Fatal("garbage PEM must error")
	}
}

func TestDialInvalidRootCAFailsBeforeConnecting(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "empty", path: empty, want: "no certificates parsed"},
		{name: "missing", path: filepath.Join(t.TempDir(), "missing.pem"), want: "read root CA"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Dial(t.Context(), Config{
				IMAPHost:   "unreachable.invalid",
				IMAPPort:   "993",
				SMTPHost:   "unreachable.invalid",
				SMTPPort:   "587",
				Username:   "alice@example.org",
				Password:   "secret",
				RootCAFile: tt.path,
			})
			if err == nil {
				t.Fatal("invalid root CA must fail at construction")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Dial error = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestIMAPTLSVerifiesByDefault is the fail-closed regression: without an
// explicit InsecureTLS opt-in the dialer must verify the server certificate
// (against the configured CA pool when present, system roots otherwise).
func TestIMAPTLSVerifiesByDefault(t *testing.T) {
	pool, err := loadRootCAs(writeTestCA(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{IMAPHost: "mail.example.com", rootCAs: pool}
	tc := cfg.imapTLS()
	if tc.InsecureSkipVerify {
		t.Fatal("default must verify the certificate")
	}
	if tc.ServerName != "mail.example.com" {
		t.Fatalf("ServerName = %q, want mail.example.com", tc.ServerName)
	}
	if tc.RootCAs != pool {
		t.Fatal("RootCAs not wired into imapTLS")
	}
}

func TestSMTPTLSVerifiesByDefault(t *testing.T) {
	pool, err := loadRootCAs(writeTestCA(t))
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{SMTPHost: "mail.example.com", rootCAs: pool}
	tc := cfg.smtpTLS()
	if tc.InsecureSkipVerify {
		t.Fatal("default must verify the certificate")
	}
	if tc.ServerName != "mail.example.com" {
		t.Fatalf("ServerName = %q, want mail.example.com", tc.ServerName)
	}
	if tc.RootCAs != pool {
		t.Fatal("RootCAs not wired into smtpTLS")
	}
}

func TestTLSInsecureIsExplicitOptIn(t *testing.T) {
	cfg := Config{IMAPHost: "h", SMTPHost: "h", InsecureTLS: true}
	if !cfg.imapTLS().InsecureSkipVerify {
		t.Fatal("explicit InsecureTLS must skip IMAP verification")
	}
	if !cfg.smtpTLS().InsecureSkipVerify {
		t.Fatal("explicit InsecureTLS must skip SMTP verification")
	}
}
