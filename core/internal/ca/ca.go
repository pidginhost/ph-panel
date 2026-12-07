// Package ca is the panel's certificate authority. It owns the lifecycle
// of the singleton root CA (generate on first use, load thereafter) and
// signs CSRs presented by the bootstrap flow. It also issues the panel's
// own leaf cert — the one the panel uses as both a gRPC server cert (for
// the ControlService agents dial) and a gRPC client cert (for outbound
// ApplyChange / SyncState calls).
//
// All key material is stored in the pki_material table via repo.PKIRepo,
// with private keys encrypted at rest by AES-256-GCM. No key ever leaves
// this package unencrypted; callers receive *tls.Certificate handles.
//
// Lifetimes are fixed for now:
//   - root CA:   10 years, generated once, never auto-rotated
//   - leaf cert:  1 year, rotated by re-issuing (the Ensure* helpers
//     regenerate when the stored cert is within its final
//     quarter, so a long-running panel picks up new certs
//     without an operator step)
package ca

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// PKIRepo is the narrow surface the ca package needs from repo.PKIRepo.
// Declared here (not in repo) so the ca package does not gain a cyclic
// import risk and tests can plug in an in-memory fake.
//
// LoadOrInsert must serialise concurrent callers so two processes booting
// against a fresh database cannot both generate-and-save a CA, one of
// which silently ends up the loser and signs certs the persisted CA
// cannot verify. The real repo uses pg_advisory_xact_lock; fakes need a
// mutex.
type PKIRepo interface {
	Load(ctx context.Context, kind models.PKIMaterialKind) (*models.PKIMaterial, error)
	Save(ctx context.Context, m *models.PKIMaterial) error
	LoadOrInsert(ctx context.Context, kind models.PKIMaterialKind, generate func() (*models.PKIMaterial, error)) (*models.PKIMaterial, error)
}

// ErrPKIRepoNotFound is the sentinel returned (via errors.Is) by the
// underlying repo when the requested row is missing. Re-exported here for
// callers of LoadOrGenerate that want to distinguish first-run state from
// real errors; identical to repo.ErrPKINotFound.
var ErrPKIRepoNotFound = repo.ErrPKINotFound

// Manager loads or generates the root CA and signs CSRs. Safe for
// concurrent use after construction.
type Manager struct {
	repo PKIRepo

	cert    *x509.Certificate
	certDER []byte
	certPEM []byte
	key     *ecdsa.PrivateKey
}

// SignOpts controls the output of SignCSR. NotAfter defaults to one year
// from now; other fields default to what the agent bootstrap flow needs.
type SignOpts struct {
	// CommonName is stamped into the issued cert's Subject.CommonName.
	// For agent certs this is the node UUID, so the panel's mTLS interceptor
	// can extract the node ID from the client cert on every request.
	CommonName string

	// DNSNames populates the SAN DNS names. Agent certs include the agent's
	// hostname so the panel's TLS verification (ServerName == hostname) works.
	DNSNames []string

	// NotAfter is the cert expiry. Zero means "1 year from now".
	NotAfter time.Time

	// IsClient controls ExtKeyUsage. Agent certs are server-side from the
	// panel's perspective (panel dials the agent), but the agent also dials
	// the panel's ControlService — so both clientAuth and serverAuth are set
	// when IsClient is true AND the default server usage stays on.
	IsClient bool
}

// LoadOrGenerate retrieves the root CA from the PKI repo. If no row exists,
// it generates a fresh ECDSA-P256 root cert with a 10-year validity and
// persists it under an advisory lock so two processes booting a fresh
// database end up sharing one CA rather than racing each other to save.
// Safe to call repeatedly; later calls are pure reads.
func LoadOrGenerate(ctx context.Context, r PKIRepo) (*Manager, error) {
	if r == nil {
		return nil, errors.New("ca: repo is required")
	}
	pki, err := r.LoadOrInsert(ctx, models.PKIKindCARoot, generateRootMaterial)
	if err != nil {
		return nil, fmt.Errorf("ca: load-or-insert root: %w", err)
	}
	return managerFromStored(r, pki)
}

// generateRootMaterial produces a fresh self-signed root; only called
// by LoadOrInsert when no row exists. The advisory lock on the caller
// side means this runs at most once per database.
func generateRootMaterial() (*models.PKIMaterial, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("ca: generate root key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "PHPanel Root CA"},
		NotBefore:             now.Add(-5 * time.Minute), // clock skew tolerance
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("ca: create root cert: %w", err)
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return nil, fmt.Errorf("ca: parse root cert: %w", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("ca: marshal root key: %w", err)
	}
	return &models.PKIMaterial{
		Kind:       models.PKIKindCARoot,
		CertPEM:    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}),
		PrivateKey: keyDER,
		NotBefore:  cert.NotBefore,
		NotAfter:   cert.NotAfter,
	}, nil
}

func managerFromStored(r PKIRepo, pki *models.PKIMaterial) (*Manager, error) {
	block, _ := pem.Decode(pki.CertPEM)
	if block == nil {
		return nil, errors.New("ca: stored root cert is not valid PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("ca: parse stored root: %w", err)
	}
	anyKey, err := x509.ParsePKCS8PrivateKey(pki.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("ca: parse stored root key: %w", err)
	}
	key, ok := anyKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("ca: stored root key is %T, want *ecdsa.PrivateKey", anyKey)
	}
	return &Manager{repo: r, cert: cert, certDER: block.Bytes, certPEM: pki.CertPEM, key: key}, nil
}

// CertPEM returns the root CA cert in PEM form. The returned slice is a
// shared reference — callers must not mutate it.
func (m *Manager) CertPEM() []byte { return m.certPEM }

// CertDER returns the raw DER bytes of the CA cert. Used by bootstrap
// dials that must surface the CA in their tls.Certificate chain.
func (m *Manager) CertDER() []byte { return m.certDER }

// Cert returns the parsed CA cert. Used by the server-side mTLS setup
// that needs an *x509.CertPool of trusted roots.
func (m *Manager) Cert() *x509.Certificate { return m.cert }

// Fingerprint returns the SHA-256 fingerprint of the CA cert DER, formatted
// as "sha256:<hex>". This is the exact string the admin pastes into an
// agent's `bootstrap.core_ca_fingerprint` config key.
func (m *Manager) Fingerprint() string {
	return CertFingerprint(m.certDER)
}

// SignCSR verifies the CSR's self-signature, then produces a signed cert
// for the caller's public key using the supplied options. Returns the
// signed cert as PEM.
func (m *Manager) SignCSR(csrDER []byte, opts SignOpts) ([]byte, error) {
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, fmt.Errorf("ca: parse csr: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("ca: csr signature invalid: %w", err)
	}
	if opts.CommonName == "" {
		return nil, errors.New("ca: CommonName is required")
	}

	notAfter := opts.NotAfter
	if notAfter.IsZero() {
		notAfter = time.Now().UTC().AddDate(1, 0, 0)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	eku := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	if opts.IsClient {
		eku = append(eku, x509.ExtKeyUsageClientAuth)
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: opts.CommonName},
		DNSNames:     opts.DNSNames,
		NotBefore:    time.Now().UTC().Add(-5 * time.Minute),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  eku,
	}
	certDER, err := x509.CreateCertificate(rand.Reader, template, m.cert, csr.PublicKey, m.key)
	if err != nil {
		return nil, fmt.Errorf("ca: create cert: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), nil
}

func randomSerial() (*big.Int, error) {
	// 128 bits of randomness is RFC-5280-compliant and avoids the
	// birthday-collision risk of smaller serials.
	maxSerial := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, maxSerial)
	if err != nil {
		return nil, fmt.Errorf("ca: random serial: %w", err)
	}
	return serial, nil
}
