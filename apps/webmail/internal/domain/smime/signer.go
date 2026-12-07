// Phase 7-C2 sign-on-send glue. The Signer fetches the mailbox's
// active S/MIME cert + private key, signs the supplied MIME body with
// a detached PKCS#7 SignedData object, and returns a `multipart/signed`
// envelope suitable for IMAP APPEND + SMTP submission.
//
// The signer is the only place outside the Service's Upload path that
// touches plaintext private key material; the decrypted bundle is
// wiped after parsing and the parsed key is held only for the
// SignDetached call.

package smime

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"strings"

	"github.com/digitorus/pkcs7"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
)

// ActiveCertSelector picks the cert row the sender should sign with.
// Production wires *Service; tests stub it.
type ActiveCertSelector interface {
	ActiveCertForIdentity(ctx context.Context, accountID, identityID uuid.UUID) (Cert, error)
}

// Signer wraps an outbound MIME body in a detached-PKCS#7 multipart/
// signed envelope using the mailbox's active S/MIME cert.
type Signer struct {
	certs   ActiveCertSelector
	keyring *cryptobox.Keyring
}

// NewSigner builds a Signer. keyring must wrap the same ENCRYPTION_KEY the
// Upload path sealed the private bundle with; during rotation its previous
// key opens bundles sealed before the swap.
func NewSigner(certs ActiveCertSelector, keyring *cryptobox.Keyring) (*Signer, error) {
	if certs == nil {
		return nil, errors.New("smime: cert selector is nil")
	}
	if !keyring.Configured() {
		return nil, errors.New("smime: encryption key is required")
	}
	return &Signer{certs: certs, keyring: keyring}, nil
}

// Sign returns a `multipart/signed; protocol="application/pkcs7-signature"`
// envelope wrapping body. The body is the panel-built RFC 5322
// envelope (headers + body) the sender would have submitted
// unsigned. The function does not mutate body; the returned bytes
// replace the SMTP DATA payload.
//
// Headers stamped onto the outer envelope (From, To, Subject, ...)
// must already be present in body and are NOT moved into the
// multipart/signed wrapper; the runtime SMTP path passes the wrapper
// straight to RCPT TO + DATA.
func (s *Signer) Sign(ctx context.Context, accountID, identityID uuid.UUID, body []byte) ([]byte, error) {
	if len(body) == 0 {
		return nil, errors.New("smime: cannot sign empty body")
	}
	cert, err := s.certs.ActiveCertForIdentity(ctx, accountID, identityID)
	if err != nil {
		return nil, err
	}
	if cert.RevokedAt != nil {
		return nil, errors.New("smime: active cert is revoked")
	}
	if len(cert.KeyMaterialCiphertext) == 0 {
		return nil, errors.New("smime: cert has no private key material")
	}
	bundle, err := openKeyMaterial(cert.KeyMaterialCiphertext, s.keyring)
	if err != nil {
		return nil, fmt.Errorf("smime: unwrap private key: %w", err)
	}
	leaf, privKey, chain, err := parseSigningBundle(bundle)
	if err != nil {
		return nil, fmt.Errorf("smime: parse signing bundle: %w", err)
	}
	if len(cert.FingerprintSHA256) != 0 && !bytes.Equal(fingerprintBytes(leaf), cert.FingerprintSHA256) {
		return nil, errors.New("smime: cert fingerprint does not match key material")
	}
	if !privateKeyMatchesCert(privKey, leaf) {
		return nil, errors.New("smime: private key does not match signing cert")
	}

	envelope, err := parseMIMEEnvelope(body)
	if err != nil {
		return nil, err
	}
	signedEntity := buildSignedEntity(envelope.contentHeaders, envelope.body)
	sigDER, err := signDetached(leaf, privKey, chain, signedEntity)
	if err != nil {
		return nil, err
	}
	return renderMultipartSigned(envelope.outerHeaders, signedEntity, sigDER), nil
}

type parsedMIMEEnvelope struct {
	outerHeaders   []headerField
	contentHeaders []headerField
	body           []byte
}

type headerField struct {
	name string
	raw  []byte
}

// parseMIMEEnvelope divides an RFC 5322 envelope into message
// headers that stay on the outer message and Content-* headers that
// become the signed first MIME part.
func parseMIMEEnvelope(body []byte) (parsedMIMEEnvelope, error) {
	headerBlock, messageBody, ok := splitMIME(body)
	if !ok {
		return parsedMIMEEnvelope{}, errors.New("smime: message is missing header terminator")
	}
	fields, err := parseHeaderFields(headerBlock)
	if err != nil {
		return parsedMIMEEnvelope{}, err
	}
	out := parsedMIMEEnvelope{
		outerHeaders:   make([]headerField, 0, len(fields)),
		contentHeaders: make([]headerField, 0, 2),
		body:           messageBody,
	}
	for _, field := range fields {
		if strings.HasPrefix(strings.ToLower(field.name), "content-") {
			out.contentHeaders = append(out.contentHeaders, field)
			continue
		}
		out.outerHeaders = append(out.outerHeaders, field)
	}
	if !hasHeader(out.contentHeaders, "Content-Type") {
		out.contentHeaders = append([]headerField{{
			name: "Content-Type",
			raw:  []byte("Content-Type: text/plain; charset=us-ascii\r\n"),
		}}, out.contentHeaders...)
	}
	return out, nil
}

// splitMIME divides an RFC 5322 envelope into header bytes without
// the blank-line terminator and the body after that terminator.
func splitMIME(body []byte) ([]byte, []byte, bool) {
	if idx := bytes.Index(body, []byte("\r\n\r\n")); idx >= 0 {
		return body[:idx], body[idx+4:], true
	}
	if idx := bytes.Index(body, []byte("\n\n")); idx >= 0 {
		return body[:idx], body[idx+2:], true
	}
	return nil, nil, false
}

func parseHeaderFields(raw []byte) ([]headerField, error) {
	lines := bytes.Split(normalizeHeaderNewlines(raw), []byte("\r\n"))
	fields := make([]headerField, 0, len(lines))
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(fields) == 0 {
				return nil, errors.New("smime: malformed folded header")
			}
			fields[len(fields)-1].raw = append(fields[len(fields)-1].raw, appendCRLF(line)...)
			continue
		}
		colon := bytes.IndexByte(line, ':')
		if colon <= 0 {
			return nil, fmt.Errorf("smime: malformed header %q", string(line))
		}
		name := strings.TrimSpace(string(line[:colon]))
		if name == "" {
			return nil, errors.New("smime: empty header name")
		}
		fields = append(fields, headerField{name: name, raw: appendCRLF(line)})
	}
	return fields, nil
}

func normalizeHeaderNewlines(raw []byte) []byte {
	normalized := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	normalized = bytes.ReplaceAll(normalized, []byte("\r"), []byte("\n"))
	return bytes.ReplaceAll(normalized, []byte("\n"), []byte("\r\n"))
}

func appendCRLF(line []byte) []byte {
	out := make([]byte, 0, len(line)+2)
	out = append(out, line...)
	out = append(out, '\r', '\n')
	return out
}

func hasHeader(fields []headerField, name string) bool {
	for _, field := range fields {
		if strings.EqualFold(field.name, name) {
			return true
		}
	}
	return false
}

func buildSignedEntity(contentHeaders []headerField, body []byte) []byte {
	var buf bytes.Buffer
	for _, field := range contentHeaders {
		buf.Write(field.raw)
	}
	buf.WriteString("\r\n")
	buf.Write(body)
	return buf.Bytes()
}

func signDetached(leaf *x509.Certificate, privKey any, chain []*x509.Certificate, body []byte) ([]byte, error) {
	signed, err := pkcs7.NewSignedData(body)
	if err != nil {
		return nil, fmt.Errorf("smime: build signed data: %w", err)
	}
	signed.SetDigestAlgorithm(pkcs7.OIDDigestAlgorithmSHA256)
	if err := signed.AddSigner(leaf, privKey, pkcs7.SignerInfoConfig{}); err != nil {
		return nil, fmt.Errorf("smime: add signer: %w", err)
	}
	for _, c := range chain {
		if c != nil {
			signed.AddCertificate(c)
		}
	}
	signed.Detach()
	sigDER, err := signed.Finish()
	if err != nil {
		return nil, fmt.Errorf("smime: finish signed data: %w", err)
	}
	return sigDER, nil
}

func renderMultipartSigned(outerHeaders []headerField, signedEntity, sigDER []byte) []byte {
	boundary := newMIMEBoundary()
	contentType := fmt.Sprintf(`multipart/signed; micalg=sha-256; protocol="application/pkcs7-signature"; boundary="%s"`, boundary)
	var buf bytes.Buffer
	for _, field := range outerHeaders {
		buf.Write(field.raw)
	}
	fmt.Fprintf(&buf, "Content-Type: %s\r\n\r\n", contentType)
	fmt.Fprintf(&buf, "--%s\r\n", boundary)
	buf.Write(signedEntity)
	buf.WriteString("\r\n")
	fmt.Fprintf(&buf, "--%s\r\n", boundary)
	buf.WriteString("Content-Type: application/pkcs7-signature; name=\"smime.p7s\"\r\n")
	buf.WriteString("Content-Transfer-Encoding: base64\r\n")
	buf.WriteString("Content-Disposition: attachment; filename=\"smime.p7s\"\r\n\r\n")
	buf.WriteString(base64Wrap(sigDER))
	fmt.Fprintf(&buf, "--%s--\r\n", boundary)
	return buf.Bytes()
}

func newMIMEBoundary() string {
	w := multipart.NewWriter(io.Discard)
	out := w.Boundary()
	_ = w.Close()
	return out
}

func base64Wrap(data []byte) string {
	enc := base64.StdEncoding.EncodeToString(data)
	const width = 76
	var b strings.Builder
	for i := 0; i < len(enc); i += width {
		end := i + width
		if end > len(enc) {
			end = len(enc)
		}
		b.WriteString(enc[i:end])
		b.WriteString("\r\n")
	}
	return b.String()
}

// parseSigningBundle reads the cryptobox-decrypted bundle and
// returns the leaf cert, private key, and chain certs.
func parseSigningBundle(bundle keyMaterialBundle) (*x509.Certificate, any, []*x509.Certificate, error) {
	if len(bundle.LeafCertDER) == 0 {
		return nil, nil, nil, errors.New("smime: signing bundle missing leaf certificate")
	}
	if len(bundle.PrivateKeyPKCS8) == 0 {
		return nil, nil, nil, errors.New("smime: signing bundle missing private key")
	}
	defer wipe(bundle.PrivateKeyPKCS8)
	leaf, err := x509.ParseCertificate(bundle.LeafCertDER)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse leaf certificate: %w", err)
	}
	key, err := x509.ParsePKCS8PrivateKey(bundle.PrivateKeyPKCS8)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("parse private key: %w", err)
	}
	chain := make([]*x509.Certificate, 0, len(bundle.ChainCertDER))
	for i, der := range bundle.ChainCertDER {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("parse chain certificate %d: %w", i, err)
		}
		chain = append(chain, cert)
	}
	return leaf, key, chain, nil
}

// wipe zeroes the slice. The Go runtime may copy the slice
// internally; this is best-effort.
func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
