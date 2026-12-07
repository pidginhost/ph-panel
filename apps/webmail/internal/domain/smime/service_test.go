package smime

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"software.sslmate.com/src/go-pkcs12"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
)

const testEncryptionKey = "1111111111111111111111111111111111111111111111111111111111111111"
const rotatedTestEncryptionKey = "2222222222222222222222222222222222222222222222222222222222222222"

// testEncKeyring wraps testEncryptionKey for the seal/open/Service/Signer
// APIs, which now take a *cryptobox.Keyring.
func mustSmimeKeyring() *cryptobox.Keyring {
	kr, err := cryptobox.NewKeyring(testEncryptionKey, "")
	if err != nil {
		panic(err)
	}
	return kr
}

var testEncKeyring = mustSmimeKeyring()

func mustSmimeRotationKeyring() *cryptobox.Keyring {
	kr, err := cryptobox.NewKeyring(rotatedTestEncryptionKey, testEncryptionKey)
	if err != nil {
		panic(err)
	}
	return kr
}

var oidEmailAddress = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 1}

type fakeCertStore struct {
	created   []Cert
	createErr error
	listRows  []Cert
	revokeRow Cert
	revokeErr error
}

func (s *fakeCertStore) Create(_ context.Context, in Cert) (Cert, error) {
	if s.createErr != nil {
		return Cert{}, s.createErr
	}
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	}
	s.created = append(s.created, in)
	return in, nil
}

func (s *fakeCertStore) List(context.Context, uuid.UUID) ([]Cert, error) {
	return append([]Cert(nil), s.listRows...), nil
}

func (s *fakeCertStore) Get(context.Context, uuid.UUID, uuid.UUID) (Cert, error) {
	return Cert{}, ErrNotFound
}

func (s *fakeCertStore) Revoke(context.Context, uuid.UUID, uuid.UUID) (Cert, error) {
	if s.revokeErr != nil {
		return Cert{}, s.revokeErr
	}
	return s.revokeRow, nil
}

type fakeIdentityLookup map[string]uuid.UUID

func (l fakeIdentityLookup) LookupByEmail(_ context.Context, _ uuid.UUID, email string) (uuid.UUID, bool, error) {
	id, ok := l[strings.ToLower(strings.TrimSpace(email))]
	return id, ok, nil
}

type fakeAuditSink struct {
	events []AuditEvent
}

func (s *fakeAuditSink) Record(_ context.Context, ev AuditEvent) {
	s.events = append(s.events, ev)
}

func newTestService(t *testing.T, store *fakeCertStore, ids fakeIdentityLookup, audit *fakeAuditSink) *Service {
	t.Helper()
	svc, err := NewService(store, testEncKeyring, ids, audit)
	if err != nil {
		t.Fatal(err)
	}
	svc.now = func() time.Time { return time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC) }
	return svc
}

func TestNewServiceRequiresIdentityLookup(t *testing.T) {
	_, err := NewService(&fakeCertStore{}, testEncKeyring, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "identity lookup") {
		t.Fatalf("expected identity lookup wiring error, got %v", err)
	}
}

func TestUploadStoresSealedKeyMaterialBundle(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	accountID := uuid.New()
	identityID := uuid.New()
	passphrase := "correct horse"
	caKey := mustRSAKey(t, 2048)
	ca := mustCert(t, certSpec{
		Key:       caKey,
		Email:     "ca@example.test",
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.Add(365 * 24 * time.Hour),
		KeyUsage:  x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		IsCA:      true,
	})
	leafKey := mustRSAKey(t, 2048)
	leaf := mustCert(t, certSpec{
		Key:        leafKey,
		Email:      "user@example.com",
		NotBefore:  now.Add(-time.Hour),
		NotAfter:   now.Add(90 * 24 * time.Hour),
		KeyUsage:   x509.KeyUsageDigitalSignature,
		SignerKey:  caKey,
		SignerCert: ca,
	})
	p12 := mustPKCS12(t, leafKey, leaf, []*x509.Certificate{ca}, passphrase)
	store := &fakeCertStore{}
	audit := &fakeAuditSink{}
	svc := newTestService(t, store, fakeIdentityLookup{"user@example.com": identityID}, audit)

	got, err := svc.Upload(context.Background(), UploadInput{
		EmailAccountID: accountID,
		PKCS12Blob:     p12,
		Passphrase:     passphrase,
	})
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if got.ID == uuid.Nil {
		t.Fatal("uploaded cert ID was not set")
	}
	if len(store.created) != 1 {
		t.Fatalf("create calls: %d", len(store.created))
	}
	inserted := store.created[0]
	if inserted.IdentityID == nil || *inserted.IdentityID != identityID {
		t.Fatalf("identity id not stamped: %v", inserted.IdentityID)
	}
	if len(inserted.KeyMaterialCiphertext) == 0 {
		t.Fatal("key material ciphertext is empty")
	}
	bundle, err := openKeyMaterial(inserted.KeyMaterialCiphertext, testEncKeyring)
	if err != nil {
		t.Fatalf("open key material: %v", err)
	}
	if bundle.Version != keyMaterialVersion {
		t.Fatalf("bundle version: got %d", bundle.Version)
	}
	parsedKey, err := x509.ParsePKCS8PrivateKey(bundle.PrivateKeyPKCS8)
	if err != nil {
		t.Fatalf("parse stored private key: %v", err)
	}
	storedRSA, ok := parsedKey.(*rsa.PrivateKey)
	if !ok {
		t.Fatalf("stored private key type = %T, want *rsa.PrivateKey", parsedKey)
	}
	if storedRSA.N.Cmp(leafKey.N) != 0 {
		t.Fatal("stored private key does not match uploaded key")
	}
	if !bytes.Equal(bundle.LeafCertDER, leaf.Raw) {
		t.Fatal("sealed bundle did not preserve the leaf certificate")
	}
	if len(bundle.ChainCertDER) != 1 || !bytes.Equal(bundle.ChainCertDER[0], ca.Raw) {
		t.Fatalf("sealed chain not preserved: len=%d", len(bundle.ChainCertDER))
	}
	if len(audit.events) == 0 {
		t.Fatal("upload did not record audit event")
	}
	last := audit.events[len(audit.events)-1]
	if last.Outcome != "ok" || last.IdentityID == nil || *last.IdentityID != identityID || last.FingerprintSHA256Hex != hex.EncodeToString(inserted.FingerprintSHA256) {
		t.Fatalf("upload audit event = %+v", last)
	}
}

func TestUploadRejectsPrivateKeyLeafMismatch(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	accountID := uuid.New()
	passphrase := "secret"
	privateKey := mustRSAKey(t, 2048)
	certKey := mustRSAKey(t, 2048)
	cert := mustCert(t, certSpec{
		Key:       certKey,
		Email:     "user@example.com",
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.Add(90 * 24 * time.Hour),
		KeyUsage:  x509.KeyUsageDigitalSignature,
	})
	p12 := mustPKCS12(t, privateKey, cert, nil, passphrase)
	store := &fakeCertStore{}
	audit := &fakeAuditSink{}
	svc := newTestService(t, store, fakeIdentityLookup{"user@example.com": uuid.New()}, audit)

	_, err := svc.Upload(context.Background(), UploadInput{
		EmailAccountID: accountID,
		PKCS12Blob:     p12,
		Passphrase:     passphrase,
	})
	if !errors.Is(err, ErrInvalidPKCS12) {
		t.Fatalf("expected ErrInvalidPKCS12, got %v", err)
	}
	if len(store.created) != 0 {
		t.Fatalf("mismatched bundle reached repo: %d create calls", len(store.created))
	}
	if len(audit.events) == 0 || audit.events[len(audit.events)-1].Outcome != "key_mismatch" {
		t.Fatalf("audit events = %+v", audit.events)
	}
}

func TestValidateLeafRejectsNotYetValidCert(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	cert := &x509.Certificate{
		NotBefore: now.Add(time.Hour),
		NotAfter:  now.Add(24 * time.Hour),
		KeyUsage:  x509.KeyUsageDigitalSignature,
	}
	if err := validateLeaf(cert, now); !errors.Is(err, ErrNotYetValidCert) {
		t.Fatalf("expected ErrNotYetValidCert, got %v", err)
	}
}

func TestDeleteAuditsCertificateFingerprint(t *testing.T) {
	accountID := uuid.New()
	certID := uuid.New()
	identityID := uuid.New()
	fp := bytes.Repeat([]byte{0xab}, 32)
	store := &fakeCertStore{
		revokeRow: Cert{
			ID:                certID,
			EmailAccountID:    accountID,
			IdentityID:        &identityID,
			FingerprintSHA256: fp,
		},
	}
	audit := &fakeAuditSink{}
	svc := newTestService(t, store, fakeIdentityLookup{"user@example.com": identityID}, audit)

	if err := svc.Delete(context.Background(), accountID, certID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(audit.events) != 1 {
		t.Fatalf("audit events: %d", len(audit.events))
	}
	got := audit.events[0]
	if got.FingerprintSHA256Hex != hex.EncodeToString(fp) {
		t.Fatalf("audit fingerprint = %q, want %q", got.FingerprintSHA256Hex, hex.EncodeToString(fp))
	}
	if got.FingerprintSHA256Hex == certID.String() {
		t.Fatal("delete audit recorded the cert UUID as the fingerprint")
	}
	if got.IdentityID == nil || *got.IdentityID != identityID {
		t.Fatalf("delete audit identity = %v", got.IdentityID)
	}
}

type certSpec struct {
	Key         any
	Email       string
	ExtraEmails []string
	NotBefore   time.Time
	NotAfter    time.Time
	KeyUsage    x509.KeyUsage
	IsCA        bool
	SignerKey   any
	SignerCert  *x509.Certificate
}

func mustRSAKey(t *testing.T, bits int) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	return key
}

func mustCert(t *testing.T, spec certSpec) *x509.Certificate {
	t.Helper()
	parent := spec.SignerCert
	signerKey := spec.SignerKey
	if parent == nil {
		signerKey = spec.Key
	}
	serial := make([]byte, 16)
	if _, err := rand.Read(serial); err != nil {
		t.Fatalf("serial: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber:          new(big.Int).SetBytes(serial),
		Subject:               pkix.Name{CommonName: spec.Email, ExtraNames: []pkix.AttributeTypeAndValue{{Type: oidEmailAddress, Value: spec.Email}}},
		EmailAddresses:        append([]string{spec.Email}, spec.ExtraEmails...),
		NotBefore:             spec.NotBefore,
		NotAfter:              spec.NotAfter,
		KeyUsage:              spec.KeyUsage,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
		BasicConstraintsValid: true,
		IsCA:                  spec.IsCA,
	}
	if spec.IsCA {
		tpl.ExtKeyUsage = nil
	}
	if parent == nil {
		parent = tpl
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, parent, publicKey(t, spec.Key), signerKey)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse cert: %v", err)
	}
	return cert
}

func publicKey(t *testing.T, key any) any {
	t.Helper()
	switch k := key.(type) {
	case *rsa.PrivateKey:
		return &k.PublicKey
	case *ecdsa.PrivateKey:
		return &k.PublicKey
	default:
		t.Fatalf("unsupported key type %T", key)
		return nil
	}
}

func mustPKCS12(t *testing.T, key any, cert *x509.Certificate, chain []*x509.Certificate, passphrase string) []byte {
	t.Helper()
	p12, err := pkcs12.Modern2023.Encode(key, cert, chain, passphrase)
	if err != nil {
		t.Fatalf("encode pkcs12: %v", err)
	}
	return p12
}

func TestPrivateKeyMatchesCertSupportsECDSA(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	cert := mustCert(t, certSpec{
		Key:       key,
		Email:     "ecdsa@example.com",
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.Add(24 * time.Hour),
		KeyUsage:  x509.KeyUsageDigitalSignature,
	})
	if !privateKeyMatchesCert(key, cert) {
		t.Fatal("expected ECDSA key to match cert")
	}
}
