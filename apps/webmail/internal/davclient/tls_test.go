package davclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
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
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestNewClientBadRootCAFailsClosed ensures a misconfigured CA bundle errors at
// construction rather than silently falling back to unverified TLS.
func TestNewClientBadRootCAFailsClosed(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewClient(Config{AgentBaseURL: "https://agent.example:8843", RootCAFile: bad}); err == nil {
		t.Fatal("bad root CA must fail closed")
	}
}

func TestNewClientMissingRootCAFailsClosed(t *testing.T) {
	if _, err := NewClient(Config{AgentBaseURL: "https://agent.example:8843", RootCAFile: "/nonexistent/ca.pem"}); err == nil {
		t.Fatal("missing root CA must fail closed")
	}
}

func TestNewClientEmptyRootCAFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := NewClient(Config{AgentBaseURL: "https://agent.example:8843", RootCAFile: path})
	if err == nil {
		t.Fatal("empty root CA must fail at construction")
	}
	if !strings.Contains(err.Error(), "no certificates parsed") {
		t.Fatalf("NewClient error = %v, want root CA parse failure", err)
	}
}

func TestNewClientValidRootCA(t *testing.T) {
	c, err := NewClient(Config{AgentBaseURL: "https://agent.example:8843", RootCAFile: writeTestCA(t)})
	if err != nil {
		t.Fatalf("valid CA: %v", err)
	}
	if c == nil {
		t.Fatal("client is nil")
	}
	transport, ok := c.http.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil || transport.TLSClientConfig.RootCAs == nil {
		t.Fatal("configured root CA is not wired into the HTTP transport")
	}
}

func TestNewClientNoRootCAUsesSystemRoots(t *testing.T) {
	if _, err := NewClient(Config{AgentBaseURL: "https://agent.example:8843"}); err != nil {
		t.Fatalf("empty RootCAFile should succeed (system roots): %v", err)
	}
}

// TestNewClientTLSServerNameOverride pins that the DAV client verifies
// the agent cert against TLSServerName (the host FQDN) when the client
// dials an IP base URL. The managed cert has no IP SAN, so without the
// override an IP-dialed bare-VM would need InsecureTLS or a custom CA.
func TestNewClientTLSServerNameOverride(t *testing.T) {
	c, err := NewClient(Config{
		AgentBaseURL:  "https://192.0.2.20:8843",
		TLSServerName: "dav.example.com",
	})
	if err != nil {
		t.Fatalf("valid config: %v", err)
	}
	transport, ok := c.http.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil {
		t.Fatal("no TLS client config")
	}
	if got := transport.TLSClientConfig.ServerName; got != "dav.example.com" {
		t.Errorf("ServerName = %q, want the FQDN override", got)
	}
}
