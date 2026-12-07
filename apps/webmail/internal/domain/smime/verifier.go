// Phase 7-C3 verify-on-read glue. The Verifier parses incoming
// multipart/signed messages, runs the detached PKCS#7 signature
// against the system root pool plus any certs the message bundles
// inline, and emits a SignatureRecord summarising the outcome.
//
// The Verifier never raises raw parser errors to the UI. Every
// failure path is mapped to one of the fixed status allowlist
// values (`valid`, `invalid`, `unknown_issuer`, `expired`,
// `revoked`, `unsupported`) so the SPA renders a stable badge.

package smime

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"strings"
	"time"

	"github.com/digitorus/pkcs7"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// SignatureStatus is one of the fixed allowlist values matching the
// webmail_signature_record.status CHECK constraint.
type SignatureStatus string

const (
	StatusValid         SignatureStatus = "valid"
	StatusInvalid       SignatureStatus = "invalid"
	StatusUnknownIssuer SignatureStatus = "unknown_issuer"
	StatusExpired       SignatureStatus = "expired"
	StatusRevoked       SignatureStatus = "revoked"
	StatusUnsupported   SignatureStatus = "unsupported"
)

// SignatureRecord is the per-message verifier output. The runtime
// fetch path persists this row to webmail_signature_record via
// SignatureRepo.Create after every multipart/signed body it sees.
type SignatureRecord struct {
	ID                      uuid.UUID
	EmailAccountID          uuid.UUID
	Mailbox                 string
	UIDValidity             uint32
	UID                     uint32
	RFC5322MessageID        string
	SignerEmail             string
	SignerSubject           string
	Issuer                  string
	SignerFingerprintSHA256 []byte
	SignatureSHA256         []byte
	Status                  SignatureStatus
	ReasonCode              string
	VerifiedAt              time.Time
}

// Verifier evaluates a single inbound message body.
type Verifier struct {
	roots *x509.CertPool
	now   func() time.Time
}

// NewVerifier constructs a Verifier. roots is the trust anchor pool;
// nil means "system roots" via x509.SystemCertPool(). The Verifier
// holds the pool by reference for the process lifetime.
func NewVerifier(roots *x509.CertPool) *Verifier {
	if roots == nil {
		if sp, err := x509.SystemCertPool(); err == nil {
			roots = sp
		} else {
			roots = x509.NewCertPool()
		}
	}
	return &Verifier{roots: roots, now: time.Now}
}

// VerifyInput is the per-call payload.
type VerifyInput struct {
	EmailAccountID uuid.UUID
	Mailbox        string
	UIDValidity    uint32
	UID            uint32
	MIMEBody       []byte
}

// Verify parses in.MIMEBody as a multipart/signed envelope and returns
// the resulting SignatureRecord. Bodies that are not multipart/signed
// return a record with Status=StatusUnsupported so the fetch path can
// still persist the row (useful for the spoof-detection audit list);
// callers that want to skip unsigned messages check the Content-Type
// before calling Verify.
func (v *Verifier) Verify(in VerifyInput) (SignatureRecord, error) {
	now := v.now().UTC()
	rec := SignatureRecord{
		EmailAccountID:  in.EmailAccountID,
		Mailbox:         strings.TrimSpace(in.Mailbox),
		UIDValidity:     in.UIDValidity,
		UID:             in.UID,
		SignatureSHA256: hash256(in.MIMEBody),
		VerifiedAt:      now,
	}
	if len(in.MIMEBody) == 0 {
		rec.Status = StatusUnsupported
		rec.ReasonCode = "empty_body"
		return rec, nil
	}
	msg, err := mail.ReadMessage(bytes.NewReader(in.MIMEBody))
	if err != nil {
		rec.Status = StatusUnsupported
		rec.ReasonCode = "malformed_envelope"
		return rec, nil //nolint:nilerr // Verifier failures are persisted as status rows, not transport errors.
	}
	rec.RFC5322MessageID = strings.TrimSpace(msg.Header.Get("Message-Id"))

	contentType := msg.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		rec.Status = StatusUnsupported
		rec.ReasonCode = "missing_content_type"
		return rec, nil //nolint:nilerr // Verifier failures are persisted as status rows, not transport errors.
	}
	if !strings.EqualFold(mediaType, "multipart/signed") {
		rec.Status = StatusUnsupported
		rec.ReasonCode = "not_multipart_signed"
		return rec, nil
	}
	protocol := strings.ToLower(params["protocol"])
	if protocol != "application/pkcs7-signature" && protocol != "application/x-pkcs7-signature" {
		rec.Status = StatusUnsupported
		rec.ReasonCode = "unsupported_protocol"
		return rec, nil
	}
	boundary := params["boundary"]
	if boundary == "" {
		rec.Status = StatusUnsupported
		rec.ReasonCode = "missing_boundary"
		return rec, nil
	}

	signedEntity, sigDER, parseErr := splitMultipartSigned(msg.Body, boundary)
	if parseErr != nil {
		rec.Status = StatusUnsupported
		rec.ReasonCode = "parse_failed"
		return rec, nil //nolint:nilerr // Verifier failures are persisted as status rows, not transport errors.
	}

	rec.SignatureSHA256 = hash256(sigDER)
	p7, err := pkcs7.Parse(sigDER)
	if err != nil {
		rec.Status = StatusInvalid
		rec.ReasonCode = "pkcs7_parse_failed"
		return rec, nil //nolint:nilerr // Verifier failures are persisted as status rows, not transport errors.
	}
	p7.Content = signedEntity

	leaf := p7.GetOnlySigner()
	if leaf != nil {
		rec.SignerSubject = leaf.Subject.String()
		rec.Issuer = leaf.Issuer.String()
		rec.SignerEmail = primaryEmail(leaf)
		rec.SignerFingerprintSHA256 = fingerprintBytes(leaf)
	}

	intermediates := x509.NewCertPool()
	for _, cert := range p7.Certificates {
		if leaf == nil || !cert.Equal(leaf) {
			intermediates.AddCert(cert)
		}
	}
	if leaf == nil {
		rec.Status = StatusInvalid
		rec.ReasonCode = "no_signer_cert"
		return rec, nil
	}
	if leaf.NotBefore.After(now) || !leaf.NotAfter.After(now) {
		rec.Status = StatusExpired
		rec.ReasonCode = "expired_signer_cert"
		return rec, nil
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         v.roots,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageEmailProtection},
		CurrentTime:   now,
	}); err != nil {
		rec.Status = StatusUnknownIssuer
		rec.ReasonCode = "unknown_issuer"
		return rec, nil //nolint:nilerr // Verifier failures are persisted as status rows, not transport errors.
	}
	if err := p7.Verify(); err != nil {
		rec.Status = StatusInvalid
		rec.ReasonCode = "signature_mismatch"
		return rec, nil //nolint:nilerr // Verifier failures are persisted as status rows, not transport errors.
	}
	// Multiple From fields are ambiguous: the IMAP server supplying the
	// displayed envelope may choose a different field than Header.Get.
	if len(msg.Header["From"]) != 1 || !signerCoversFrom(leaf, msg.Header.Get("From")) {
		rec.Status = StatusInvalid
		rec.ReasonCode = "signer_mismatch"
		return rec, nil
	}
	if err := mailclient.CheckSignedDisplay(in.MIMEBody, signedEntity); err != nil {
		rec.Status = StatusInvalid
		rec.ReasonCode = "ambiguous_structure"
		return rec, nil //nolint:nilerr // Verifier failures are persisted as status rows, not transport errors.
	}
	rec.Status = StatusValid
	rec.ReasonCode = "ok"
	return rec, nil
}

// splitMultipartSigned reads the two parts of a multipart/signed
// body and returns (signed entity bytes, raw signature DER).
func splitMultipartSigned(body io.Reader, boundary string) ([]byte, []byte, error) {
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, nil, err
	}
	parts, err := rawMultipartParts(raw, boundary)
	if err != nil {
		return nil, nil, err
	}
	if len(parts) != 2 {
		return nil, nil, fmt.Errorf("smime: multipart/signed has %d parts", len(parts))
	}
	der, err := decodeSignaturePart(parts[1])
	if err != nil {
		return nil, nil, err
	}
	return append([]byte(nil), parts[0]...), der, nil
}

// multipart.Reader normalizes part headers, but S/MIME signs the raw
// first part bytes. Keep boundary splitting byte-oriented so folded
// headers and header order survive verification.
func rawMultipartParts(raw []byte, boundary string) ([][]byte, error) {
	if boundary == "" {
		return nil, errors.New("smime: multipart boundary is empty")
	}
	delimiter := []byte("--" + boundary)
	var (
		parts     [][]byte
		inPart    bool
		partStart int
	)
	for pos := 0; pos < len(raw); {
		lineStart := pos
		lineEnd, next := nextMultipartLine(raw, pos)
		switch boundaryLineKind(raw[lineStart:lineEnd], delimiter) {
		case "part":
			if inPart {
				parts = append(parts, trimBoundarySeparator(raw[partStart:lineStart]))
			}
			inPart = true
			partStart = next
		case "close":
			if !inPart {
				return nil, errors.New("smime: closing boundary before first part")
			}
			parts = append(parts, trimBoundarySeparator(raw[partStart:lineStart]))
			return parts, nil
		}
		pos = next
	}
	if inPart {
		return nil, errors.New("smime: multipart missing closing boundary")
	}
	return nil, errors.New("smime: multipart boundary not found")
}

func nextMultipartLine(raw []byte, start int) (int, int) {
	for i := start; i < len(raw); i++ {
		switch raw[i] {
		case '\n':
			end := i
			if i > start && raw[i-1] == '\r' {
				end = i - 1
			}
			return end, i + 1
		case '\r':
			if i+1 < len(raw) && raw[i+1] == '\n' {
				return i, i + 2
			}
			return i, i + 1
		}
	}
	return len(raw), len(raw)
}

func boundaryLineKind(line, delimiter []byte) string {
	trimmed := bytes.TrimRight(line, " \t")
	if bytes.Equal(trimmed, delimiter) {
		return "part"
	}
	if len(trimmed) == len(delimiter)+2 && bytes.HasPrefix(trimmed, delimiter) && trimmed[len(delimiter)] == '-' && trimmed[len(delimiter)+1] == '-' {
		return "close"
	}
	return ""
}

func trimBoundarySeparator(part []byte) []byte {
	switch {
	case bytes.HasSuffix(part, []byte("\r\n")):
		return part[:len(part)-2]
	case bytes.HasSuffix(part, []byte("\n")), bytes.HasSuffix(part, []byte("\r")):
		return part[:len(part)-1]
	default:
		return part
	}
}

// decodeSignaturePart accepts either base64-encoded raw DER or a
// PEM-armoured PKCS7 block. SignedData is the only payload we
// expect; everything else returns an error.
func decodeSignaturePart(part []byte) ([]byte, error) {
	msg, err := mail.ReadMessage(bytes.NewReader(part))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(msg.Body)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if block, _ := pem.Decode(trimmed); block != nil && (block.Type == "PKCS7" || block.Type == "PKCS7 SIGNATURE") {
		return block.Bytes, nil
	}
	if strings.EqualFold(strings.TrimSpace(msg.Header.Get("Content-Transfer-Encoding")), "base64") {
		decoded, err := base64.StdEncoding.DecodeString(string(stripMIMEWhitespace(raw)))
		if err != nil {
			return nil, err
		}
		return decoded, nil
	}
	// digitorus/pkcs7 accepts DER directly; if the multipart
	// transfer-decoded the base64 already, raw IS DER.
	return trimmed, nil
}

func stripMIMEWhitespace(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for _, c := range in {
		switch c {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			out = append(out, c)
		}
	}
	return out
}

// signerCoversFrom reports whether every address in the From header is
// one of the signer certificate's email addresses (RFC 8550 section 3).
// The outer headers sit outside the signed entity, so without this
// check a sender holding any trusted certificate could have its
// signature vouch for mail claiming to come from someone else. Only the
// addr-spec is compared; the display name is ignored and may use any
// charset.
func signerCoversFrom(cert *x509.Certificate, from string) bool {
	// Parse both sides so quoted certificate local parts compare the same
	// way as From addresses, without dropping meaningful whitespace.
	certAddrs := make(map[string]struct{})
	for _, email := range certEmails(cert) {
		addr, err := mail.ParseAddress(email)
		if err != nil || addr.Name != "" {
			continue
		}
		certAddrs[strings.ToLower(addr.Address)] = struct{}{}
	}
	if len(certAddrs) == 0 {
		return false
	}
	parser := mail.AddressParser{WordDecoder: &mime.WordDecoder{
		CharsetReader: func(_ string, input io.Reader) (io.Reader, error) { return input, nil },
	}}
	authors, err := parser.ParseList(from)
	if err != nil || len(authors) == 0 {
		return false
	}
	for _, author := range authors {
		// ParseList already removes surrounding syntax. Any remaining
		// whitespace belongs to a quoted local part and is significant.
		if _, ok := certAddrs[strings.ToLower(author.Address)]; !ok {
			return false
		}
	}
	return true
}

func primaryEmail(cert *x509.Certificate) string {
	if len(cert.EmailAddresses) > 0 {
		return strings.ToLower(strings.TrimSpace(cert.EmailAddresses[0]))
	}
	for _, name := range cert.Subject.Names {
		if name.Type.String() == "1.2.840.113549.1.9.1" {
			if v, ok := name.Value.(string); ok {
				return strings.ToLower(strings.TrimSpace(v))
			}
		}
	}
	return ""
}

func hash256(b []byte) []byte {
	sum := sha256.Sum256(b)
	out := make([]byte, len(sum))
	copy(out, sum[:])
	return out
}

// FingerprintHex is the lowercase hex SHA-256 fingerprint of cert.
// Exported so callers can compare against repo-stored values.
func FingerprintHex(cert *x509.Certificate) string {
	return hex.EncodeToString(fingerprintBytes(cert))
}
