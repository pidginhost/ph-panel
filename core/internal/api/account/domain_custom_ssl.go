package account

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	cryptobox "github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/httputil"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// uploadCustomSSLRequest: leaf+chain PEM bundle + matching key PEM.
// No password-protected keys — tenant decrypts before upload.
type uploadCustomSSLRequest struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

// UploadCustomSSL pins a tenant cert/key to the domain (validates
// PEM, hostname coverage, key↔cert match, not-before/after).
func (h *Handler) UploadCustomSSL(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	accountID := mw.AccountIDFromCtx(r.Context())
	if domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	var req uploadCustomSSLRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Cert == "" || req.Key == "" {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_request_body")
		return
	}

	leaf, err := parseLeafCert([]byte(req.Cert))
	if err != nil {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "invalid_cert_pem")
		return
	}
	if !certCoversName(leaf, domain.Name) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "cert_does_not_cover_domain")
		return
	}
	// Reject expired / not-yet-valid up-front for an actionable 422.
	now := time.Now()
	if now.After(leaf.NotAfter) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "cert_expired")
		return
	}
	if now.Before(leaf.NotBefore) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "cert_not_yet_valid")
		return
	}
	if err := keyMatchesCert([]byte(req.Key), leaf); err != nil {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "key_does_not_match_cert")
		return
	}

	if h.config.EncryptionKey == "" {
		// Refuse to persist plaintext.
		httputil.RespondError(w, http.StatusInternalServerError, "encryption_not_configured")
		return
	}
	certEnc, err := cryptobox.Encrypt([]byte(req.Cert), h.config.EncryptionKey)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "cert_seal_failed")
		return
	}
	keyEnc, err := cryptobox.Encrypt([]byte(req.Key), h.config.EncryptionKey)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "key_seal_failed")
		return
	}

	sum := sha256.Sum256(leaf.Raw)
	fingerprint := "sha256:" + hex.EncodeToString(sum[:])

	tx := h.beginSiteWrite(w, r, domain, false)
	if tx == nil {
		return
	}
	defer tx.Rollback() //nolint:errcheck
	// A preferred name makes the node serve www.<domain> with this
	// certificate too.
	siteRules, err := repo.NewDomainSiteRuleRepo(tx).ListByDomain(r.Context(), domain.ID)
	if err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "site_rules_list_failed")
		return
	}
	if splitSiteRules(siteRules).CanonicalName != "" && !certCoversName(leaf, "www."+domain.Name) {
		httputil.RespondError(w, http.StatusUnprocessableEntity, "cert_does_not_cover_www")
		return
	}
	if err := repo.NewDomainRepo(tx).SetCustomSSL(r.Context(), domainID, certEnc, keyEnc, leaf.NotAfter, leaf.Issuer.CommonName, fingerprint); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "custom_ssl_save_failed")
		return
	}
	if err := tx.Commit(); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "custom_ssl_save_failed")
		return
	}
	domain.SSLMode = "custom"
	domain.SSLEnabled = true
	domain.SSLExpiresAt = &leaf.NotAfter
	domain.SSLIssuer = leaf.Issuer.CommonName
	domain.SSLFingerprint = fingerprint

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainSSLChanged, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditUpdate, "domain_custom_ssl", domainID.String(),
		map[string]string{"issuer": leaf.Issuer.CommonName, "fingerprint": fingerprint})

	httputil.RespondJSON(w, http.StatusOK, domain)
}

// DeleteCustomSSL reverts to ACME and drops the stored cert/key.
func (h *Handler) DeleteCustomSSL(w http.ResponseWriter, r *http.Request) {
	domainID, err := uuid.Parse(chi.URLParam(r, "domainID"))
	if err != nil {
		httputil.RespondError(w, http.StatusBadRequest, "invalid_domain_id")
		return
	}
	domain, err := h.domains.FindByID(r.Context(), domainID)
	if err != nil || domain == nil {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}
	accountID := mw.AccountIDFromCtx(r.Context())
	if domain.AccountID != accountID {
		httputil.RespondError(w, http.StatusNotFound, "domain_not_found")
		return
	}

	if err := h.domains.ClearCustomSSL(r.Context(), domainID); err != nil {
		httputil.RespondError(w, http.StatusInternalServerError, "custom_ssl_clear_failed")
		return
	}
	domain.SSLMode = "acme"
	domain.SSLExpiresAt = nil
	domain.SSLIssuer = ""
	domain.SSLFingerprint = ""

	h.events.Emit(r.Context(), service.Event{
		Type: service.EventDomainSSLChanged, AccountID: accountID, Domain: domain,
	})
	h.audit.Log(r, models.AuditDelete, "domain_custom_ssl", domainID.String(), nil)

	httputil.RespondJSON(w, http.StatusOK, domain)
}

// parseLeafCert returns the first CERTIFICATE block as the leaf.
func parseLeafCert(certPEM []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errInvalidPEM
	}
	return x509.ParseCertificate(block.Bytes)
}

// certCoversName: CN/SAN match incl. one-level wildcard SANs.
func certCoversName(cert *x509.Certificate, name string) bool {
	return cert.VerifyHostname(name) == nil
}

// keyMatchesCert verifies the private key matches the leaf's pubkey.
func keyMatchesCert(keyPEM []byte, leaf *x509.Certificate) error {
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return errInvalidPEM
	}
	priv, err := parsePrivateKey(block.Bytes)
	if err != nil {
		return err
	}
	switch leafPub := leaf.PublicKey.(type) {
	case *rsa.PublicKey:
		rsaKey, ok := priv.(*rsa.PrivateKey)
		if !ok {
			return errKeyMismatch
		}
		if rsaKey.N.Cmp(leafPub.N) != 0 || rsaKey.E != leafPub.E {
			return errKeyMismatch
		}
	default:
		// ECDSA / Ed25519: every concrete *PrivateKey type in
		// crypto/ implements `Public() crypto.PublicKey`, so the
		// signer interface gives us a uniform handle. Compare by
		// SubjectPublicKeyInfo bytes — that's what x509 stores
		// inside the cert and what gets matched at TLS handshake.
		signer, ok := priv.(crypto.Signer)
		if !ok {
			return errKeyMismatch
		}
		leafBytes, _ := x509.MarshalPKIXPublicKey(leaf.PublicKey)
		privBytes, _ := x509.MarshalPKIXPublicKey(signer.Public())
		if string(leafBytes) != string(privBytes) {
			return errKeyMismatch
		}
	}
	return nil
}

func parsePrivateKey(der []byte) (any, error) {
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		return k, nil
	}
	if k, err := x509.ParseECPrivateKey(der); err == nil {
		return k, nil
	}
	return nil, errInvalidPEM
}

// Sentinel errors — kept short because they end up in HTTP error
// codes (e.g. "key_does_not_match_cert"), not in user-facing
// messages.
var (
	errInvalidPEM  = customSSLErr("invalid_pem")
	errKeyMismatch = customSSLErr("key_mismatch")
)

type customSSLErr string

func (e customSSLErr) Error() string { return string(e) }
