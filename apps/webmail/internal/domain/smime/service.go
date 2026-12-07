package smime

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"software.sslmate.com/src/go-pkcs12"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
)

// maxPKCS12Bytes caps the operator-supplied PKCS#12 blob at 256 KiB.
// Real S/MIME certificate bundles are well under this size; the cap
// protects the parser from DoS.
const maxPKCS12Bytes = 256 * 1024

// minRSABits is the smallest RSA modulus length the service accepts.
const minRSABits = 2048

// AuditSink is the narrow surface the service writes audit lines to.
// Production wires this to audit.Repo via an adapter so a future
// audit-sink swap (e.g. structured log channel) does not require a
// service rewrite.
type AuditSink interface {
	Record(ctx context.Context, ev AuditEvent)
}

// IdentityLookup returns the identity_id matching one of the cert's
// rfc822Name SAN values (or the subject email). Returns false when
// no identity matches.
type IdentityLookup interface {
	LookupByEmail(ctx context.Context, accountID uuid.UUID, email string) (uuid.UUID, bool, error)
}

type certStore interface {
	Create(ctx context.Context, in Cert) (Cert, error)
	List(ctx context.Context, accountID uuid.UUID) ([]Cert, error)
	Revoke(ctx context.Context, accountID, id uuid.UUID) (Cert, error)
}

// Service implements the Smime/cert/{upload,list,delete} business
// logic. The service owns the key_material_ciphertext format; callers
// above (HTTP method handlers) never see plaintext keys.
type Service struct {
	repo       certStore
	keyring    *cryptobox.Keyring
	identities IdentityLookup
	audit      AuditSink
	now        func() time.Time
}

// NewService builds a Service. keyring wraps the global ENCRYPTION_KEY (plus
// an optional previous key during rotation); the service seals the
// normalized signing bundle with the primary and opens older bundles with
// the previous key, so an online ENCRYPTION_KEY rotation covers S/MIME too.
func NewService(repo certStore, keyring *cryptobox.Keyring, identities IdentityLookup, audit AuditSink) (*Service, error) {
	if repo == nil {
		return nil, errors.New("smime: repo is nil")
	}
	if !keyring.Configured() {
		return nil, errors.New("smime: encryption key is required")
	}
	if identities == nil {
		return nil, errors.New("smime: identity lookup is required")
	}
	return &Service{repo: repo, keyring: keyring, identities: identities, audit: audit, now: time.Now}, nil
}

// UploadInput is the per-Upload payload. The PKCS#12 blob and the
// passphrase are operator-supplied; the service parses, validates,
// wraps the normalized signing bundle, and persists the cert metadata.
type UploadInput struct {
	EmailAccountID uuid.UUID
	PKCS12Blob     []byte
	Passphrase     string
}

// Upload parses the PKCS#12 bundle, validates the cert, AES-GCM
// wraps the normalized signing bundle, and persists the row. Returns
// the resulting Cert (without the ciphertext stripped) so the caller
// can render metadata via Cert.ToMetadata(). Audit logs record the
// outcome keyed by fingerprint, never by passphrase or key material.
func (s *Service) Upload(ctx context.Context, in UploadInput) (Cert, error) {
	if in.EmailAccountID == uuid.Nil {
		return Cert{}, errors.New("smime: email_account_id required")
	}
	if len(in.PKCS12Blob) == 0 {
		return Cert{}, fmt.Errorf("%w: empty blob", ErrInvalidPKCS12)
	}
	if len(in.PKCS12Blob) > maxPKCS12Bytes {
		return Cert{}, fmt.Errorf("%w: blob exceeds %d bytes", ErrInvalidPKCS12, maxPKCS12Bytes)
	}
	if strings.TrimSpace(in.Passphrase) == "" {
		return Cert{}, fmt.Errorf("%w: passphrase required", ErrInvalidPKCS12)
	}

	privKey, leaf, chain, err := pkcs12.DecodeChain(in.PKCS12Blob, in.Passphrase)
	if err != nil {
		s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, Action: "upload", Outcome: "invalid_pkcs12"})
		return Cert{}, fmt.Errorf("%w: %v", ErrInvalidPKCS12, err)
	}
	if leaf == nil {
		s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, Action: "upload", Outcome: "invalid_pkcs12"})
		return Cert{}, fmt.Errorf("%w: no leaf certificate", ErrInvalidPKCS12)
	}
	if !privateKeyMatchesCert(privKey, leaf) {
		fp := fingerprintHex(leaf)
		s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, Action: "upload", Outcome: "key_mismatch", FingerprintSHA256Hex: fp})
		return Cert{}, fmt.Errorf("%w: private key does not match leaf certificate", ErrInvalidPKCS12)
	}
	if err := validateLeaf(leaf, s.now()); err != nil {
		fp := fingerprintHex(leaf)
		s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, Action: "upload", Outcome: outcomeForValidationError(err), FingerprintSHA256Hex: fp})
		return Cert{}, err
	}
	if err := validateKeyStrength(privKey); err != nil {
		fp := fingerprintHex(leaf)
		s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, Action: "upload", Outcome: "weak_key", FingerprintSHA256Hex: fp})
		return Cert{}, err
	}

	identityID, err := s.matchIdentity(ctx, in.EmailAccountID, leaf)
	if err != nil {
		fp := fingerprintHex(leaf)
		s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, Action: "upload", Outcome: "identity_mismatch", FingerprintSHA256Hex: fp})
		return Cert{}, err
	}

	ciphertext, err := sealKeyMaterial(privKey, leaf, chain, s.keyring)
	if err != nil {
		s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, IdentityID: identityID, Action: "upload", Outcome: "wrap_key", FingerprintSHA256Hex: fingerprintHex(leaf)})
		return Cert{}, fmt.Errorf("smime: wrap private key: %w", err)
	}

	fp := fingerprintBytes(leaf)
	cert := Cert{
		EmailAccountID:        in.EmailAccountID,
		IdentityID:            identityID,
		KeyMaterialCiphertext: ciphertext,
		SubjectDN:             leaf.Subject.String(),
		IssuerDN:              leaf.Issuer.String(),
		NotBefore:             leaf.NotBefore,
		NotAfter:              leaf.NotAfter,
		FingerprintSHA256:     fp,
	}
	row, err := s.repo.Create(ctx, cert)
	if err != nil {
		if errors.Is(err, ErrAlreadyExists) {
			s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, IdentityID: identityID, Action: "upload", Outcome: "duplicate", FingerprintSHA256Hex: hex.EncodeToString(fp)})
		} else {
			s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, IdentityID: identityID, Action: "upload", Outcome: "internal", FingerprintSHA256Hex: hex.EncodeToString(fp)})
		}
		return Cert{}, err
	}
	s.recordAudit(ctx, AuditEvent{EmailAccountID: in.EmailAccountID, IdentityID: identityID, Action: "upload", Outcome: "ok", FingerprintSHA256Hex: hex.EncodeToString(fp)})
	return row, nil
}

// ActiveCertForIdentity returns the newest non-revoked, unexpired cert
// row matching the supplied identity_id. Used by the Phase 7-C2 Signer
// to fetch the signing cert + wrapped key for sign-on-send. Returns
// ErrNotFound when no usable cert is on file.
func (s *Service) ActiveCertForIdentity(ctx context.Context, accountID, identityID uuid.UUID) (Cert, error) {
	rows, err := s.repo.List(ctx, accountID)
	if err != nil {
		return Cert{}, err
	}
	now := s.now()
	var selected *Cert
	for _, r := range rows {
		if r.RevokedAt != nil {
			continue
		}
		if r.IdentityID == nil {
			continue
		}
		if *r.IdentityID != identityID {
			continue
		}
		if r.NotBefore.After(now) || !r.NotAfter.After(now) {
			continue
		}
		if selected == nil || r.CreatedAt.After(selected.CreatedAt) {
			row := r
			selected = &row
		}
	}
	if selected != nil {
		return *selected, nil
	}
	return Cert{}, ErrNotFound
}

// List returns the cert metadata rows for one mailbox. Revoked rows
// are included so the SPA can render the audit history; callers that
// want only usable certs filter on `RevokedAt == nil`.
func (s *Service) List(ctx context.Context, accountID uuid.UUID) ([]CertMetadata, error) {
	rows, err := s.repo.List(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make([]CertMetadata, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ToMetadata())
	}
	return out, nil
}

// Delete sets revoked_at on the cert row. Idempotent: a second call
// is a no-op. Returns ErrNotFound when the row does not exist.
func (s *Service) Delete(ctx context.Context, accountID, id uuid.UUID) error {
	row, err := s.repo.Revoke(ctx, accountID, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			s.recordAudit(ctx, AuditEvent{EmailAccountID: accountID, Action: "delete", Outcome: "not_found"})
		} else {
			s.recordAudit(ctx, AuditEvent{EmailAccountID: accountID, Action: "delete", Outcome: "internal"})
		}
		return err
	}
	s.recordAudit(ctx, AuditEvent{
		EmailAccountID:       accountID,
		IdentityID:           row.IdentityID,
		Action:               "delete",
		Outcome:              "ok",
		FingerprintSHA256Hex: hex.EncodeToString(row.FingerprintSHA256),
	})
	return nil
}

// ToMetadata projects the cert row to the SPA-facing shape. The
// fingerprint is rendered as lowercase hex; ciphertext + the raw
// bytes never appear in the response.
func (c Cert) ToMetadata() CertMetadata {
	return CertMetadata{
		ID:                   c.ID,
		IdentityID:           c.IdentityID,
		SubjectDN:            c.SubjectDN,
		IssuerDN:             c.IssuerDN,
		NotBefore:            c.NotBefore,
		NotAfter:             c.NotAfter,
		FingerprintSHA256Hex: hex.EncodeToString(c.FingerprintSHA256),
		CreatedAt:            c.CreatedAt,
		RevokedAt:            c.RevokedAt,
	}
}

func (s *Service) matchIdentity(ctx context.Context, accountID uuid.UUID, leaf *x509.Certificate) (*uuid.UUID, error) {
	candidates := certEmails(leaf)
	if len(candidates) == 0 {
		return nil, ErrIdentityMismatch
	}
	for _, email := range candidates {
		id, ok, err := s.identities.LookupByEmail(ctx, accountID, email)
		if err != nil {
			return nil, fmt.Errorf("smime: identity lookup: %w", err)
		}
		if ok {
			return &id, nil
		}
	}
	return nil, ErrIdentityMismatch
}

func (s *Service) recordAudit(ctx context.Context, ev AuditEvent) {
	if s.audit == nil {
		return
	}
	s.audit.Record(ctx, ev)
}

// validateLeaf checks expiry + key-usage. The S/MIME spec requires
// the digitalSignature key-usage extension for signing.
func validateLeaf(cert *x509.Certificate, now time.Time) error {
	if cert.NotBefore.After(now) {
		return ErrNotYetValidCert
	}
	if !cert.NotAfter.After(now) {
		return ErrExpiredCert
	}
	if cert.KeyUsage&x509.KeyUsageDigitalSignature == 0 {
		return ErrMissingKeyUsage
	}
	return nil
}

func validateKeyStrength(key any) error {
	switch k := key.(type) {
	case *rsa.PrivateKey:
		if k.N.BitLen() < minRSABits {
			return fmt.Errorf("%w: rsa %d bits < %d", ErrWeakKey, k.N.BitLen(), minRSABits)
		}
		return nil
	case *ecdsa.PrivateKey:
		if k.Curve == nil {
			return fmt.Errorf("%w: ecdsa curve missing", ErrWeakKey)
		}
		switch k.Curve {
		case elliptic.P256(), elliptic.P384(), elliptic.P521():
			return nil
		default:
			return fmt.Errorf("%w: ecdsa curve %s not allowed", ErrWeakKey, k.Curve.Params().Name)
		}
	default:
		return fmt.Errorf("%w: unsupported key type %T", ErrWeakKey, key)
	}
}

func privateKeyMatchesCert(key any, cert *x509.Certificate) bool {
	if cert == nil {
		return false
	}
	var publicKey any
	switch k := key.(type) {
	case *rsa.PrivateKey:
		publicKey = &k.PublicKey
	case *ecdsa.PrivateKey:
		publicKey = &k.PublicKey
	default:
		return false
	}
	certDER, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		return false
	}
	keyDER, err := x509.MarshalPKIXPublicKey(publicKey)
	if err != nil {
		return false
	}
	return bytes.Equal(certDER, keyDER)
}

const keyMaterialVersion = 1

type keyMaterialBundle struct {
	Version         int      `json:"version"`
	PrivateKeyPKCS8 []byte   `json:"private_key_pkcs8"`
	LeafCertDER     []byte   `json:"leaf_cert_der"`
	ChainCertDER    [][]byte `json:"chain_cert_der"`
}

func sealKeyMaterial(key any, leaf *x509.Certificate, chain []*x509.Certificate, keyring *cryptobox.Keyring) ([]byte, error) {
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal private key: %w", err)
	}
	bundle := keyMaterialBundle{
		Version:         keyMaterialVersion,
		PrivateKeyPKCS8: append([]byte(nil), keyDER...),
		LeafCertDER:     append([]byte(nil), leaf.Raw...),
		ChainCertDER:    make([][]byte, 0, len(chain)),
	}
	for _, cert := range chain {
		if cert == nil {
			continue
		}
		bundle.ChainCertDER = append(bundle.ChainCertDER, append([]byte(nil), cert.Raw...))
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		return nil, fmt.Errorf("marshal key material bundle: %w", err)
	}
	return keyring.Encrypt(raw)
}

func openKeyMaterial(ciphertext []byte, keyring *cryptobox.Keyring) (keyMaterialBundle, error) {
	raw, err := keyring.Decrypt(ciphertext)
	if err != nil {
		return keyMaterialBundle{}, err
	}
	defer wipe(raw)
	var bundle keyMaterialBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		return keyMaterialBundle{}, fmt.Errorf("unmarshal key material bundle: %w", err)
	}
	if bundle.Version != keyMaterialVersion {
		return keyMaterialBundle{}, fmt.Errorf("unsupported key material version %d", bundle.Version)
	}
	return bundle, nil
}

func fingerprintHex(cert *x509.Certificate) string {
	return hex.EncodeToString(fingerprintBytes(cert))
}

func fingerprintBytes(cert *x509.Certificate) []byte {
	sum := sha256.Sum256(cert.Raw)
	out := make([]byte, len(sum))
	copy(out, sum[:])
	return out
}

func certEmails(cert *x509.Certificate) []string {
	seen := map[string]struct{}{}
	out := make([]string, 0, len(cert.EmailAddresses)+1)
	for _, e := range cert.EmailAddresses {
		k := strings.ToLower(strings.TrimSpace(e))
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	for _, name := range cert.Subject.Names {
		if name.Type.String() == "1.2.840.113549.1.9.1" {
			if v, ok := name.Value.(string); ok {
				k := strings.ToLower(strings.TrimSpace(v))
				if k == "" {
					continue
				}
				if _, dup := seen[k]; dup {
					continue
				}
				seen[k] = struct{}{}
				out = append(out, k)
			}
		}
	}
	return out
}

func outcomeForValidationError(err error) string {
	switch {
	case errors.Is(err, ErrNotYetValidCert):
		return "not_yet_valid"
	case errors.Is(err, ErrExpiredCert):
		return "expired"
	case errors.Is(err, ErrMissingKeyUsage):
		return "missing_key_usage"
	default:
		return "invalid_pkcs12"
	}
}
