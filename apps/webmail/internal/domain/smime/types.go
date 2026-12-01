// Package smime implements the Phase 7-C panel-side S/MIME certificate
// store + parse + sign/verify glue.
//
// 7-C1 covers the per-mailbox PKCS#12 bundle storage. The PKCS#12 blob
// the operator uploads is parsed with `software.sslmate.com/src/go-pkcs12`
// inside the service; the panel persists the cert metadata plus the
// AES-256-GCM ciphertext of the normalized signing bundle (private key,
// leaf certificate, and chain) wrapped with the same ENCRYPTION_KEY
// cryptobox uses elsewhere. The plaintext private key is never stored on
// disk or in audit logs.

package smime

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Cert is one row of webmail_user_smime_cert. The repo + service
// surface uses this shape; the wire shape returned to the SPA
// (CertMetadata) is a strict subset that never carries the
// ciphertext.
type Cert struct {
	ID                    uuid.UUID
	EmailAccountID        uuid.UUID
	IdentityID            *uuid.UUID
	KeyMaterialCiphertext []byte
	SubjectDN             string
	IssuerDN              string
	NotBefore             time.Time
	NotAfter              time.Time
	FingerprintSHA256     []byte
	CreatedAt             time.Time
	RevokedAt             *time.Time
}

// CertMetadata is the SPA-facing subset. The private-key ciphertext +
// the raw fingerprint bytes never leave the panel.
type CertMetadata struct {
	ID                   uuid.UUID  `json:"id"`
	IdentityID           *uuid.UUID `json:"identity_id,omitempty"`
	SubjectDN            string     `json:"subject_dn"`
	IssuerDN             string     `json:"issuer_dn"`
	NotBefore            time.Time  `json:"not_before"`
	NotAfter             time.Time  `json:"not_after"`
	FingerprintSHA256Hex string     `json:"fingerprint_sha256_hex"`
	CreatedAt            time.Time  `json:"created_at"`
	RevokedAt            *time.Time `json:"revoked_at,omitempty"`
}

// AuditEvent is the S/MIME-specific audit shape passed to the webmail
// server's audit adapter. It deliberately carries only stable metadata:
// no PKCS#12 bytes, passphrase, plaintext private key, or ciphertext.
type AuditEvent struct {
	EmailAccountID       uuid.UUID
	IdentityID           *uuid.UUID
	Action               string
	Outcome              string
	FingerprintSHA256Hex string
}

// Sentinel errors. Callers test with errors.Is so the service can wrap
// them with extra context (e.g. the parser's error message) without
// breaking the typed-error contract.
var (
	// ErrNotFound is returned by repo + service Get/Delete paths
	// when no row matches.
	ErrNotFound = errors.New("smime: cert not found")

	// ErrAlreadyExists is returned when an Upload would collide on
	// the (email_account_id, fingerprint_sha256) unique index.
	ErrAlreadyExists = errors.New("smime: cert with this fingerprint already exists")

	// ErrInvalidPKCS12 is returned when the PKCS#12 blob fails to
	// parse, when the passphrase is wrong, or when the bundle does
	// not include exactly one private key + one matching cert.
	ErrInvalidPKCS12 = errors.New("smime: invalid PKCS#12 bundle")

	// ErrExpiredCert is returned when the parsed cert's NotAfter is
	// in the past.
	ErrExpiredCert = errors.New("smime: certificate is expired")

	// ErrNotYetValidCert is returned when the parsed cert's NotBefore
	// is still in the future.
	ErrNotYetValidCert = errors.New("smime: certificate is not yet valid")

	// ErrWeakKey is returned when the private key is below the
	// minimum bit length (RSA < 2048, EC < P-256).
	ErrWeakKey = errors.New("smime: key is below minimum strength")

	// ErrMissingKeyUsage is returned when the cert does not carry
	// the digitalSignature key-usage extension.
	ErrMissingKeyUsage = errors.New("smime: cert missing digitalSignature key usage")

	// ErrIdentityMismatch is returned when the cert's rfc822Name SAN
	// (or subject email) does not match any webmail_identity row.
	ErrIdentityMismatch = errors.New("smime: cert does not match any identity")
)
