// Package pgpmime rewrites a built RFC 5322 message into an RFC 3156
// PGP/MIME multipart/encrypted message.
//
// Encryption needs only the recipients' public keys, so this runs
// server-side without ever touching a private key: the webmail server
// already assembled the plaintext message (it autosaves drafts in the
// clear), so encrypting the whole entity here adds no plaintext exposure
// while finally covering attachments, which the inline-armor path could
// not. The message's envelope headers (From/To/Cc/Subject/Date/...) are
// preserved; everything from the Content-* headers down becomes the
// encrypted payload.
package pgpmime

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp/armor"
	openpgp "github.com/ProtonMail/go-crypto/openpgp/v2"
)

// ErrNoRecipients is returned when no public keys are supplied; the
// caller must fail closed rather than send an unencrypted message.
var ErrNoRecipients = errors.New("pgpmime: no recipient public keys")

// ErrInvalidMessage is returned when raw is not a header/body MIME
// message this rewriter can split.
var ErrInvalidMessage = errors.New("pgpmime: message has no header/body separator")

// EncryptMessage encrypts the content of a built RFC 5322 message to the
// supplied armored public keys and returns the equivalent RFC 3156
// multipart/encrypted message. Envelope headers are preserved verbatim;
// the Content-* headers and body are moved into the encrypted payload.
func EncryptMessage(raw []byte, recipientPubkeysArmored []string) ([]byte, error) {
	if len(recipientPubkeysArmored) == 0 {
		return nil, ErrNoRecipients
	}
	recipients, err := readPublicKeys(recipientPubkeysArmored)
	if err != nil {
		return nil, err
	}
	if len(recipients) == 0 {
		return nil, ErrNoRecipients
	}

	headerBlock, body, err := splitHeaderBody(raw)
	if err != nil {
		return nil, err
	}
	fields, err := parseHeaderFields(headerBlock)
	if err != nil {
		return nil, err
	}

	var envelope, content []headerField
	for _, f := range fields {
		if f.isContent() {
			content = append(content, f)
		} else {
			envelope = append(envelope, f)
		}
	}

	// Inner entity = the Content-* headers + a blank line + the body.
	var inner bytes.Buffer
	writeFields(&inner, content)
	inner.WriteString("\r\n")
	inner.Write(body)

	ciphertext, err := encryptArmored(inner.Bytes(), recipients)
	if err != nil {
		return nil, err
	}

	boundary, err := newBoundary()
	if err != nil {
		return nil, err
	}

	var out bytes.Buffer
	writeFields(&out, envelope)
	fmt.Fprintf(&out,
		"Content-Type: multipart/encrypted; protocol=\"application/pgp-encrypted\"; boundary=\"%s\"\r\n",
		boundary)
	out.WriteString("\r\n")
	fmt.Fprintf(&out, "--%s\r\n", boundary)
	out.WriteString("Content-Type: application/pgp-encrypted\r\n")
	out.WriteString("Content-Description: PGP/MIME version identification\r\n\r\n")
	out.WriteString("Version: 1\r\n")
	fmt.Fprintf(&out, "--%s\r\n", boundary)
	out.WriteString("Content-Type: application/octet-stream; name=\"encrypted.asc\"\r\n")
	out.WriteString("Content-Description: OpenPGP encrypted message\r\n")
	out.WriteString("Content-Disposition: inline; filename=\"encrypted.asc\"\r\n\r\n")
	out.WriteString(toCRLF(ciphertext))
	out.WriteString("\r\n")
	fmt.Fprintf(&out, "--%s--\r\n", boundary)
	return out.Bytes(), nil
}

func readPublicKeys(armored []string) (openpgp.EntityList, error) {
	var list openpgp.EntityList
	for _, a := range armored {
		if strings.TrimSpace(a) == "" {
			continue
		}
		el, err := openpgp.ReadArmoredKeyRing(strings.NewReader(a))
		if err != nil {
			return nil, fmt.Errorf("pgpmime: read recipient key: %w", err)
		}
		list = append(list, el...)
	}
	return list, nil
}

func encryptArmored(plaintext []byte, to openpgp.EntityList) (string, error) {
	var buf bytes.Buffer
	aw, err := armor.Encode(&buf, "PGP MESSAGE", nil)
	if err != nil {
		return "", fmt.Errorf("pgpmime: armor encode: %w", err)
	}
	// All recipients are passed as hidden (toHidden), so every PKESK
	// packet carries a wildcard key ID instead of the recipient's. This
	// discloses no recipient key IDs, keeping Bcc recipients -- and the
	// recipient set as a whole -- private; recipients trial-decrypt with
	// their own key. signers=nil (encrypt-only; signing would need a
	// private key), hints nil, default config.
	w, err := openpgp.Encrypt(aw, nil, to, nil, nil, nil)
	if err != nil {
		return "", fmt.Errorf("pgpmime: encrypt: %w", err)
	}
	if _, err := w.Write(plaintext); err != nil {
		return "", fmt.Errorf("pgpmime: write plaintext: %w", err)
	}
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("pgpmime: close encrypt writer: %w", err)
	}
	if err := aw.Close(); err != nil {
		return "", fmt.Errorf("pgpmime: close armor writer: %w", err)
	}
	return buf.String(), nil
}

type headerField struct {
	name string
	raw  string // full field including any folded continuation lines, no trailing CRLF
}

func (f headerField) isContent() bool {
	return strings.HasPrefix(strings.ToLower(f.name), "content-")
}

func writeFields(buf *bytes.Buffer, fields []headerField) {
	for _, f := range fields {
		buf.WriteString(f.raw)
		buf.WriteString("\r\n")
	}
}

// splitHeaderBody splits raw at the first blank line. It accepts CRLF
// (canonical) and bare-LF separators; the returned header block excludes
// the terminating blank line and the body is everything after it.
func splitHeaderBody(raw []byte) (header, body []byte, err error) {
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i >= 0 {
		return raw[:i], raw[i+4:], nil
	}
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 {
		return raw[:i], raw[i+2:], nil
	}
	return nil, nil, ErrInvalidMessage
}

// parseHeaderFields parses a header block into ordered fields, joining
// folded continuation lines (those starting with space or tab) onto the
// preceding field. Line endings are normalised to CRLF in the stored
// field text.
func parseHeaderFields(header []byte) ([]headerField, error) {
	normalized := strings.ReplaceAll(string(header), "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	var fields []headerField
	for _, ln := range lines {
		if ln == "" {
			continue
		}
		if ln[0] == ' ' || ln[0] == '\t' {
			if len(fields) == 0 {
				return nil, fmt.Errorf("pgpmime: header continuation with no field: %q", ln)
			}
			fields[len(fields)-1].raw += "\r\n" + ln
			continue
		}
		colon := strings.IndexByte(ln, ':')
		if colon <= 0 {
			return nil, fmt.Errorf("pgpmime: malformed header line: %q", ln)
		}
		fields = append(fields, headerField{
			name: strings.TrimSpace(ln[:colon]),
			raw:  ln,
		})
	}
	return fields, nil
}

// toCRLF normalises armor (which uses bare LF) to CRLF so the encrypted
// part is canonical MIME.
func toCRLF(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

func newBoundary() (string, error) {
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("pgpmime: boundary: %w", err)
	}
	return "pgpmime-" + hex.EncodeToString(b), nil
}
