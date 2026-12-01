package models

import "time"

// PKIMaterialKind distinguishes the two singleton rows in pki_material.
type PKIMaterialKind string

const (
	PKIKindCARoot    PKIMaterialKind = "ca_root"
	PKIKindPanelCert PKIMaterialKind = "panel_cert"
)

// PKIMaterial is one row in pki_material — either the root CA or the
// panel's own leaf cert (both singletons). PrivateKey holds the plaintext
// key after decryption; it is never persisted directly.
type PKIMaterial struct {
	Kind       PKIMaterialKind
	CertPEM    []byte
	PrivateKey []byte // PKCS#8 DER, decrypted by the repo
	NotBefore  time.Time
	NotAfter   time.Time
	CreatedAt  time.Time
}
