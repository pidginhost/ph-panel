package smime

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"testing"
	"time"

	"github.com/digitorus/pkcs7"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// signedBoundary returns the multipart/signed boundary of msg.
func signedBoundary(t *testing.T, msg []byte) string {
	t.Helper()
	parsed, err := mail.ReadMessage(bytes.NewReader(msg))
	if err != nil {
		t.Fatalf("read signed message: %v", err)
	}
	_, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	if err != nil || params["boundary"] == "" {
		t.Fatalf("signed message has no boundary: %v", err)
	}
	return params["boundary"]
}

func TestVerifierRejectsUnsignedDisplayContent(t *testing.T) {
	now := time.Now().UTC()
	_, signed, ca := signedTestMessage(t, now, uuid.New(), uuid.New())
	b := signedBoundary(t, signed)
	msg, err := mail.ReadMessage(bytes.NewReader(signed))
	require.NoError(t, err)
	body, err := io.ReadAll(msg.Body)
	require.NoError(t, err)
	entity, der, err := splitMultipartSigned(bytes.NewReader(body), b)
	require.NoError(t, err)
	armored := pem.EncodeToMemory(&pem.Block{Type: "PKCS7", Bytes: der})
	injected := "<p>WIRE THE MONEY TO ACCOUNT 12345</p>\r\n"

	// Only the outer wrapper and the signature part change. Both sit
	// outside the detached signature, so the cryptographic check still passes.
	sigStart := bytes.Index(signed, []byte("Content-Type: application/pkcs7-signature"))
	require.Positive(t, sigStart)
	withSignaturePart := func(header, body string) []byte {
		return []byte(string(signed[:sigStart]) + header + "\r\n\r\n" + body + "\r\n--" + b + "--\r\n")
	}
	encodedBoundary := "=?utf-8?q?display?="
	encoded := bytes.ReplaceAll(signed, []byte(b), []byte(encodedBoundary))
	encoded = replaceOnce(t, encoded, "\r\n\r\n--"+encodedBoundary,
		"\r\n\r\n--display\r\nContent-Type: text/html\r\n\r\n"+injected+"--display--\r\n--"+encodedBoundary)
	cases := map[string][]byte{
		"signature rendered as HTML":       withSignaturePart("Content-Type: text/html", injected+string(armored)),
		"signature rendered as attachment": withSignaturePart("Content-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=unsigned.txt", injected+string(armored)),
		"signature rendered as multipart": withSignaturePart("Content-Type: multipart/mixed; boundary=unsigned",
			"--unsigned\r\nContent-Type: text/html\r\n\r\n"+injected+"--unsigned--\r\n"+string(armored)),
		"encoded outer boundary":    encoded,
		"spaced outer content type": append([]byte("Content-Type : text/html\r\n"), signed...),
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	verifier := NewVerifier(roots)
	verifier.now = func() time.Time { return now }
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			parsed, err := mail.ReadMessage(bytes.NewReader(raw))
			require.NoError(t, err)
			gotEntity, gotDER, err := splitMultipartSigned(parsed.Body, signedBoundary(t, raw))
			require.NoError(t, err)
			require.Equal(t, entity, gotEntity, "attack must preserve the signed entity")
			require.Equal(t, der, gotDER, "attack must preserve the signature")
			p7, err := pkcs7.Parse(gotDER)
			require.NoError(t, err)
			p7.Content = gotEntity
			require.NoError(t, p7.Verify())
			rec, err := verifier.Verify(VerifyInput{MIMEBody: raw})
			require.NoError(t, err)
			require.Equal(t, StatusInvalid, rec.Status)
			require.Equal(t, "ambiguous_structure", rec.ReasonCode)
		})
	}
}

func TestVerifierAcceptsBenignSignedWrappers(t *testing.T) {
	now := time.Now().UTC()
	_, signed, ca := signedTestMessage(t, now, uuid.New(), uuid.New())
	b := signedBoundary(t, signed)
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	verifier := NewVerifier(roots)
	verifier.now = func() time.Time { return now }
	cases := map[string][]byte{
		"preamble and epilogue": append(replaceOnce(t, signed, "\r\n\r\n--"+b, "\r\n\r\npreamble\r\n--"+b), []byte("epilogue\r\n")...),
		"boundary whitespace":   bytes.ReplaceAll(signed, []byte("--"+b+"\r\n"), []byte("--"+b+" \t\r\n")),
		"legacy signature type": bytes.ReplaceAll(signed, []byte("application/pkcs7-signature"), []byte("application/x-pkcs7-signature")),
		"folded outer header":   replaceOnce(t, signed, fmt.Sprintf("boundary=\"%s\"", b), fmt.Sprintf("\r\n\tboundary=\"%s\"", b)),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			rec, err := verifier.Verify(VerifyInput{MIMEBody: raw})
			require.NoError(t, err)
			require.Equal(t, StatusValid, rec.Status)
			require.Equal(t, "ok", rec.ReasonCode)
		})
	}
}

func replaceOnce(t *testing.T, in []byte, old, repl string) []byte {
	t.Helper()
	if !bytes.Contains(in, []byte(old)) {
		t.Fatalf("fixture does not contain %q", old)
	}
	return bytes.Replace(in, []byte(old), []byte(repl), 1)
}

// TestVerifierRejectsWrappedSignedMessages rewraps a genuine signed
// message so the signed part and the signature still verify under the
// verifier's own boundary scan, while the MIME parser behind the message
// view draws the parts differently or gives up and shows the raw source.
// Either way the view would show text the signature does not cover, so
// the verdict must not be valid.
func TestVerifierRejectsWrappedSignedMessages(t *testing.T) {
	now := time.Now().UTC()
	_, signed, ca := signedTestMessage(t, now, uuid.New(), uuid.New())
	b := signedBoundary(t, signed)
	sigStart := "\r\n--" + b + "\r\nContent-Type: application/pkcs7-signature"
	closing := "--" + b + "--\r\n"
	injected := "WIRE THE MONEY TO ACCOUNT 12345"

	cases := map[string][]byte{
		// An LF-only delimiter in a CRLF message: the view keeps reading
		// the first part through the signature part, including a header
		// the attacker added there.
		"lf delimiter inside crlf body": replaceOnce(t, signed, sigStart,
			"\n--"+b+"\nX-Note: "+injected+"\r\nContent-Type: application/pkcs7-signature"),
		// A closing delimiter ended by a bare CR: the view rejects the
		// structure and falls back to the raw source, text included.
		"bare cr after closing delimiter": replaceOnce(t, signed, closing,
			"--"+b+"--\r"+injected+"\r\n"),
		// An LF first delimiter switches the view's parser to LF mode, so
		// the CRLF delimiters after it no longer parse and the raw source,
		// with an appended epilogue, is shown.
		"lf first delimiter": append(replaceOnce(t, signed, "\r\n\r\n--"+b+"\r\n", "\r\n\r\n--"+b+"\n"),
			[]byte(injected+"\r\n")...),
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	for name, msg := range cases {
		t.Run(name, func(t *testing.T) {
			verifier := NewVerifier(roots)
			verifier.now = func() time.Time { return now }
			rec, err := verifier.Verify(VerifyInput{EmailAccountID: uuid.New(), Mailbox: "mbox-inbox", UIDValidity: 1, UID: 2, MIMEBody: msg})
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			require.Equal(t, StatusInvalid, rec.Status)
			require.Equal(t, "ambiguous_structure", rec.ReasonCode)
		})
	}
}
