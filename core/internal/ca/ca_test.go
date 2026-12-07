package ca_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// fakeRepo is an in-memory implementation of ca.PKIRepo. Real-DB coverage
// lives in the repo package tests; this file focuses on CA semantics and
// stays postgres-free so it runs under `go test` on any workstation.
type fakeRepo struct {
	mu    sync.Mutex
	items map[models.PKIMaterialKind]*models.PKIMaterial
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{items: map[models.PKIMaterialKind]*models.PKIMaterial{}}
}

func (r *fakeRepo) Load(_ context.Context, kind models.PKIMaterialKind) (*models.PKIMaterial, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.items[kind]
	if !ok {
		return nil, ca.ErrPKIRepoNotFound
	}
	// Return a copy so tests that mutate the result do not corrupt the store.
	copied := *m
	copied.CertPEM = append([]byte(nil), m.CertPEM...)
	copied.PrivateKey = append([]byte(nil), m.PrivateKey...)
	return &copied, nil
}

func (r *fakeRepo) Save(_ context.Context, m *models.PKIMaterial) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	copied := *m
	copied.CertPEM = append([]byte(nil), m.CertPEM...)
	copied.PrivateKey = append([]byte(nil), m.PrivateKey...)
	r.items[m.Kind] = &copied
	return nil
}

// LoadOrInsert is the fake's equivalent of the advisory-locked upsert.
// The mutex matches the real repo's serialisation semantics so tests
// exercise the same concurrency contract.
func (r *fakeRepo) LoadOrInsert(_ context.Context, kind models.PKIMaterialKind, generate func() (*models.PKIMaterial, error)) (*models.PKIMaterial, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.items[kind]; ok {
		copied := *existing
		copied.CertPEM = append([]byte(nil), existing.CertPEM...)
		copied.PrivateKey = append([]byte(nil), existing.PrivateKey...)
		return &copied, nil
	}
	fresh, err := generate()
	if err != nil {
		return nil, err
	}
	copied := *fresh
	copied.CertPEM = append([]byte(nil), fresh.CertPEM...)
	copied.PrivateKey = append([]byte(nil), fresh.PrivateKey...)
	r.items[kind] = &copied
	return fresh, nil
}

func TestLoadOrGenerate_FirstCallGenerates(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	assert.NotEmpty(t, mgr.CertPEM())
	assert.NotEmpty(t, mgr.CertDER())
	assert.NotNil(t, mgr.Cert())
	assert.True(t, mgr.Cert().IsCA, "root cert must have IsCA=true")
	assert.Greater(t, time.Until(mgr.Cert().NotAfter), 9*365*24*time.Hour,
		"root cert lifetime must be close to 10 years")

	// And it must have been persisted.
	stored, err := r.Load(context.Background(), models.PKIKindCARoot)
	require.NoError(t, err)
	assert.Equal(t, mgr.CertPEM(), stored.CertPEM)
}

func TestLoadOrGenerate_SecondCallReloads(t *testing.T) {
	r := newFakeRepo()

	first, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	second, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	assert.Equal(t, first.CertDER(), second.CertDER(),
		"reloading must return the same CA, not generate a fresh one")
	assert.Equal(t, first.Fingerprint(), second.Fingerprint())
}

func TestFingerprint_FormatAndStability(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	fp := mgr.Fingerprint()
	assert.Regexp(t, `^sha256:[0-9a-f]{64}$`, fp)

	// Matches the real hash.
	want := sha256.Sum256(mgr.CertDER())
	assert.Equal(t, fmt.Sprintf("sha256:%x", want[:]), fp)
}

func TestSignCSR_HappyPath(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	csrDER := makeCSR(t, "node-123", []string{"agent-1.example.com"})
	certPEM, err := mgr.SignCSR(csrDER, ca.SignOpts{
		CommonName: "node-123",
		DNSNames:   []string{"agent-1.example.com"},
	})
	require.NoError(t, err)
	require.NotEmpty(t, certPEM)

	// Decode and verify the cert was signed by the CA.
	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block)
	leaf, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)

	assert.Equal(t, "node-123", leaf.Subject.CommonName)
	assert.Contains(t, leaf.DNSNames, "agent-1.example.com")
	assert.Equal(t, x509.KeyUsageDigitalSignature|x509.KeyUsageKeyEncipherment, leaf.KeyUsage)
	assert.Contains(t, leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth)

	pool := x509.NewCertPool()
	pool.AddCert(mgr.Cert())
	chains, err := leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	require.NoError(t, err)
	assert.NotEmpty(t, chains)
}

func TestSignCSR_ClientAuthOptAdded(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	csrDER := makeCSR(t, "client-a", nil)
	certPEM, err := mgr.SignCSR(csrDER, ca.SignOpts{CommonName: "client-a", IsClient: true})
	require.NoError(t, err)

	block, _ := pem.Decode(certPEM)
	leaf, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	assert.Contains(t, leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth)
	assert.Contains(t, leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth)
}

func TestSignCSR_RejectsMalformedDER(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	_, err = mgr.SignCSR([]byte("not-a-csr"), ca.SignOpts{CommonName: "x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "parse csr")
}

func TestSignCSR_RejectsBadSignature(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	// Build a CSR then flip a byte in the signature region so CheckSignature
	// rejects it but the DER still parses.
	csrDER := makeCSR(t, "cn", nil)
	tampered := append([]byte(nil), csrDER...)
	tampered[len(tampered)-1] ^= 0xff

	_, err = mgr.SignCSR(tampered, ca.SignOpts{CommonName: "cn"})
	require.Error(t, err)
	// Either the tamper breaks parsing or breaks signature verification —
	// both are acceptable refusals. Assert we did NOT produce a cert.
	assert.True(t,
		contains(err.Error(), "signature") || contains(err.Error(), "parse csr"),
		"unexpected error: %v", err)
}

func TestSignCSR_RejectsEmptyCommonName(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	csrDER := makeCSR(t, "cn", nil)
	_, err = mgr.SignCSR(csrDER, ca.SignOpts{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "CommonName")
}

func TestEnsurePanelCert_FirstCallGenerates(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	tlsCert, err := mgr.EnsurePanelCert(context.Background(), ca.PanelCertSANs{})
	require.NoError(t, err)
	require.NotNil(t, tlsCert)

	// Chain must be [leaf, CA] so the agent bootstrap can extract the CA.
	require.Len(t, tlsCert.Certificate, 2)
	assert.Equal(t, mgr.CertDER(), tlsCert.Certificate[1], "last cert in chain must be the CA")

	leaf, err := x509.ParseCertificate(tlsCert.Certificate[0])
	require.NoError(t, err)
	// Verifiable against the CA.
	pool := x509.NewCertPool()
	pool.AddCert(mgr.Cert())
	_, err = leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	require.NoError(t, err)

	// Leaf populated.
	require.NotNil(t, tlsCert.Leaf)
	assert.Equal(t, "phpanel-core", tlsCert.Leaf.Subject.CommonName)
}

func TestEnsurePanelCert_SecondCallReloads(t *testing.T) {
	r := newFakeRepo()
	mgr, err := ca.LoadOrGenerate(context.Background(), r)
	require.NoError(t, err)

	first, err := mgr.EnsurePanelCert(context.Background(), ca.PanelCertSANs{})
	require.NoError(t, err)

	second, err := mgr.EnsurePanelCert(context.Background(), ca.PanelCertSANs{})
	require.NoError(t, err)

	assert.Equal(t, first.Certificate[0], second.Certificate[0],
		"within validity window, EnsurePanelCert must return the stored cert")
}

// makeCSR returns a DER-encoded CSR for a freshly-generated ECDSA key,
// mirroring what agents produce via identity.CreateCSR.
func makeCSR(t *testing.T, cn string, dns []string) []byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.CertificateRequest{
		Subject:  pkix.Name{CommonName: cn},
		DNSNames: dns,
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, k)
	require.NoError(t, err)
	return der
}

func contains(s, substr string) bool {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
