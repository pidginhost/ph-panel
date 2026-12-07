package carddav

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
)

func writeAgentRootCA(t *testing.T) string {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(path, cert, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNewAgentBackend_RejectsEmptyEndpoint(t *testing.T) {
	if _, err := NewAgentBackend("", "/dav/contacts"); err == nil {
		t.Fatal("expected error for empty agent endpoint")
	}
}

func TestNewAgentBackend_NormalisesEndpointAndPrefix(t *testing.T) {
	ab, err := NewAgentBackend(" HTTPS://agent.test:8843/// ", "dav/contacts/")
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	if ab.endpoint != "https://agent.test:8843" {
		t.Fatalf("endpoint: %q", ab.endpoint)
	}
	if ab.prefix != "/dav/contacts" {
		t.Fatalf("prefix: %q", ab.prefix)
	}
}

func TestNewAgentBackend_NonPositiveTimeoutKeepsDefault(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		ab, err := NewAgentBackend("https://agent.test:8843", "/dav/contacts", WithAgentRequestTimeout(d))
		if err != nil {
			t.Fatalf("new with timeout %s: %v", d, err)
		}
		if ab.httpClient.Timeout != 30*time.Second {
			t.Fatalf("timeout with %s = %s want 30s", d, ab.httpClient.Timeout)
		}
	}
}

func TestNewAgentBackend_InvalidRootCAFailsClosed(t *testing.T) {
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
			_, err := NewAgentBackend("https://agent.test:8843", "/dav/contacts", WithAgentRootCAFile(tt.path))
			if err == nil {
				t.Fatal("invalid root CA must fail at construction")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("NewAgentBackend error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestNewAgentBackend_RootCAIsUsed(t *testing.T) {
	backend, err := NewAgentBackend("https://agent.test:8843", "/dav/contacts", WithAgentRootCAFile(writeAgentRootCA(t)))
	if err != nil {
		t.Fatalf("NewAgentBackend: %v", err)
	}
	transport, ok := backend.httpClient.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil || transport.TLSClientConfig.RootCAs == nil {
		t.Fatal("configured root CA is not wired into the HTTP transport")
	}
}

func TestNewAgentBackend_RejectsUnsafeEndpoint(t *testing.T) {
	tests := []struct {
		name     string
		endpoint string
		want     string
	}{
		{
			name:     "relative",
			endpoint: "agent.test:8843",
			want:     "absolute http(s) URL",
		},
		{
			name:     "unsupported scheme",
			endpoint: "ftp://agent.test:8843",
			want:     "http or https",
		},
		{
			name:     "userinfo",
			endpoint: "https://alice:s3cret@agent.test:8843",
			want:     "userinfo",
		},
		{
			name:     "path",
			endpoint: "https://agent.test:8843/base",
			want:     "path, query, or fragment",
		},
		{
			name:     "query",
			endpoint: "https://agent.test:8843?token=s3cret",
			want:     "path, query, or fragment",
		},
		{
			name:     "fragment",
			endpoint: "https://agent.test:8843#s3cret",
			want:     "path, query, or fragment",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewAgentBackend(tt.endpoint, "/dav/contacts")
			if err == nil {
				t.Fatal("expected endpoint rejection")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v want containing %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("endpoint rejection leaked secret: %v", err)
			}
		})
	}
}

func TestAgentBackend_CurrentUserPrincipal(t *testing.T) {
	ab, err := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	got, err := ab.CurrentUserPrincipal(ctx)
	if err != nil {
		t.Fatalf("current-user-principal: %v", err)
	}
	want := "/dav/contacts/a_" + acc.String() + "/"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestAgentBackend_CurrentUserPrincipal_NoAuth(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	_, err := ab.CurrentUserPrincipal(context.Background())
	if err != errAuthMissing {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_AddressBookHomeSetPath(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	acc := uuid.New()
	ctx := caldav.ContextWithAccount(context.Background(), acc, "alice@example.org")
	got, err := ab.AddressBookHomeSetPath(ctx)
	if err != nil {
		t.Fatalf("home-set: %v", err)
	}
	want := "/dav/contacts/a_" + acc.String() + "/addressbooks/"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestAgentBackend_AddressBookHomeSetPath_NoAuth(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	_, err := ab.AddressBookHomeSetPath(context.Background())
	if err != errAuthMissing {
		t.Fatalf("err = %v want errAuthMissing", err)
	}
}

func TestAgentBackend_AgentMailboxRoot_LogicalForm(t *testing.T) {
	ab, _ := NewAgentBackend("https://agent.test:8843", "/dav/contacts")
	// The agent mailbox root must be the *logical* path -- the raw
	// mailbox segment, not its percent-encoded form. wcarddav.Client
	// re-escapes during request marshalling, so pre-encoding would
	// produce a double-encoded "alice%2540example.org" wire URL.
	got := ab.agentMailboxRoot("alice+tag@example.org")
	want := "/dav/contacts/alice+tag@example.org/"
	if got != want {
		t.Fatalf("agent mailbox root = %q want %q", got, want)
	}
}

// Object-level verb coverage (CreateAddressBook, DeleteAddressBook,
// GetAddressObject, PutAddressObject, DeleteAddressObject) lives in
// agent_backend_objects_test.go; query/list coverage lives in
// agent_backend_query_test.go.

// TestNewAgentBackend_TLSServerNameOverride pins that the agent DAV
// cert is verified against the FQDN override when the backend dials an
// IP endpoint and the managed cert carries only DNS SANs.
func TestNewAgentBackend_TLSServerNameOverride(t *testing.T) {
	backend, err := NewAgentBackend("https://192.0.2.30:8843", "/dav/contacts", WithAgentTLSServerName("dav.example.com"))
	if err != nil {
		t.Fatalf("NewAgentBackend: %v", err)
	}
	transport, ok := backend.httpClient.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig == nil {
		t.Fatal("no TLS client config")
	}
	if got := transport.TLSClientConfig.ServerName; got != "dav.example.com" {
		t.Errorf("ServerName = %q, want the FQDN override", got)
	}
}
