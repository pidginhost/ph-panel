package pgpmime

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	openpgp "github.com/ProtonMail/go-crypto/openpgp/v2"
)

// sampleMessage is a built RFC 5322 message shaped like buildMIME's
// output: envelope headers, then the Content-* headers of a
// multipart/mixed carrying a body part and one attachment.
const sampleMessage = "From: sender@example.com\r\n" +
	"To: bob@example.com\r\n" +
	"Cc: carol@example.com\r\n" +
	"Subject: lunch\r\n" +
	"Date: Mon, 02 Jun 2026 10:00:00 +0000\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Message-ID: <abc@example.com>\r\n" +
	"Content-Type: multipart/mixed; boundary=\"MIX\"\r\n" +
	"\r\n" +
	"--MIX\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"secret body text\r\n" +
	"--MIX\r\n" +
	"Content-Type: application/pdf; name=\"plan.pdf\"\r\n" +
	"Content-Disposition: attachment; filename=\"plan.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"c2VjcmV0IGF0dGFjaG1lbnQ=\r\n" +
	"--MIX--\r\n"

func newTestEntity(t *testing.T) *openpgp.Entity {
	t.Helper()
	e, err := openpgp.NewEntity("Test User", "", "bob@example.com", nil)
	if err != nil {
		t.Fatalf("NewEntity: %v", err)
	}
	return e
}

func armorPublicKey(t *testing.T, e *openpgp.Entity) string {
	t.Helper()
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatalf("armor encode: %v", err)
	}
	if err := e.Serialize(w); err != nil {
		t.Fatalf("serialize public key: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close armor: %v", err)
	}
	return buf.String()
}

// decryptPayload pulls the armored PGP MESSAGE out of the octet-stream
// part of a multipart/encrypted message and decrypts it with the entity.
func decryptPayload(t *testing.T, out []byte, e *openpgp.Entity) []byte {
	t.Helper()
	const begin = "-----BEGIN PGP MESSAGE-----"
	const end = "-----END PGP MESSAGE-----"
	s := string(out)
	i := strings.Index(s, begin)
	j := strings.Index(s, end)
	if i < 0 || j < 0 {
		t.Fatalf("no PGP MESSAGE block in output:\n%s", s)
	}
	block := s[i : j+len(end)]
	dec, err := armor.Decode(strings.NewReader(block))
	if err != nil {
		t.Fatalf("armor decode: %v", err)
	}
	md, err := openpgp.ReadMessage(dec.Body, openpgp.EntityList{e}, nil, nil)
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	plain, err := io.ReadAll(md.UnverifiedBody)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return plain
}

func TestEncryptMessage_RoundTrip(t *testing.T) {
	e := newTestEntity(t)
	pub := armorPublicKey(t, e)

	out, err := EncryptMessage([]byte(sampleMessage), []string{pub})
	if err != nil {
		t.Fatalf("EncryptMessage: %v", err)
	}
	got := string(out)

	// Envelope headers are preserved on the outer message.
	for _, want := range []string{
		"To: bob@example.com\r\n",
		"Cc: carol@example.com\r\n",
		"Subject: lunch\r\n",
		"Message-ID: <abc@example.com>\r\n",
		"MIME-Version: 1.0\r\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing envelope header %q", want)
		}
	}

	// The original content type must NOT leak on the outer message.
	if strings.Contains(got, "multipart/mixed") {
		t.Error("inner multipart/mixed content-type leaked onto the outer message")
	}
	if !strings.Contains(got, "multipart/encrypted") ||
		!strings.Contains(got, "protocol=\"application/pgp-encrypted\"") {
		t.Error("output is not RFC 3156 multipart/encrypted")
	}
	if !strings.Contains(got, "Version: 1") {
		t.Error("missing PGP/MIME version part")
	}
	// Plaintext must not appear in the clear anywhere in the output.
	if strings.Contains(got, "secret body text") ||
		strings.Contains(got, "c2VjcmV0IGF0dGFjaG1lbnQ=") {
		t.Fatal("plaintext leaked into the encrypted message")
	}

	// Decrypting recovers the full inner entity: body + attachment.
	inner := string(decryptPayload(t, out, e))
	if !strings.Contains(inner, "Content-Type: multipart/mixed; boundary=\"MIX\"") {
		t.Errorf("inner entity lost its multipart/mixed content-type:\n%s", inner)
	}
	if !strings.Contains(inner, "secret body text") {
		t.Error("inner entity lost the body text")
	}
	if !strings.Contains(inner, "plan.pdf") ||
		!strings.Contains(inner, "c2VjcmV0IGF0dGFjaG1lbnQ=") {
		t.Error("inner entity lost the attachment")
	}
}

func TestEncryptMessage_MultipleRecipients(t *testing.T) {
	a := newTestEntity(t)
	b := newTestEntity(t)
	out, err := EncryptMessage([]byte(sampleMessage),
		[]string{armorPublicKey(t, a), armorPublicKey(t, b)})
	if err != nil {
		t.Fatalf("EncryptMessage: %v", err)
	}
	// Either recipient key can decrypt.
	for name, e := range map[string]*openpgp.Entity{"a": a, "b": b} {
		inner := string(decryptPayload(t, out, e))
		if !strings.Contains(inner, "secret body text") {
			t.Errorf("recipient %s could not recover the body", name)
		}
	}
}

// TestEncryptMessage_HidesRecipientKeyIDs proves the Bcc-privacy fix:
// every public-key encrypted session-key packet must carry a wildcard
// (zero) key ID, so the message discloses none of its recipients -- a
// To/Cc recipient cannot tell that a Bcc recipient was included.
func TestEncryptMessage_HidesRecipientKeyIDs(t *testing.T) {
	a := newTestEntity(t)
	b := newTestEntity(t)
	out, err := EncryptMessage([]byte(sampleMessage),
		[]string{armorPublicKey(t, a), armorPublicKey(t, b)})
	if err != nil {
		t.Fatalf("EncryptMessage: %v", err)
	}

	const begin = "-----BEGIN PGP MESSAGE-----"
	const end = "-----END PGP MESSAGE-----"
	s := string(out)
	block := s[strings.Index(s, begin) : strings.Index(s, end)+len(end)]
	dec, err := armor.Decode(strings.NewReader(block))
	if err != nil {
		t.Fatalf("armor decode: %v", err)
	}
	reader := packet.NewReader(dec.Body)
	pkesk := 0
	for {
		p, err := reader.Next()
		if err != nil {
			break
		}
		if ek, ok := p.(*packet.EncryptedKey); ok {
			pkesk++
			if ek.KeyId != 0 {
				t.Errorf("PKESK discloses recipient key ID %x; want wildcard 0", ek.KeyId)
			}
		}
	}
	if pkesk == 0 {
		t.Fatal("no public-key encrypted session-key packets found")
	}
}

func TestEncryptMessage_NoRecipients(t *testing.T) {
	if _, err := EncryptMessage([]byte(sampleMessage), nil); err != ErrNoRecipients {
		t.Fatalf("want ErrNoRecipients, got %v", err)
	}
	if _, err := EncryptMessage([]byte(sampleMessage), []string{"   "}); err != ErrNoRecipients {
		t.Fatalf("blank key: want ErrNoRecipients, got %v", err)
	}
}

func TestEncryptMessage_InvalidMessage(t *testing.T) {
	e := newTestEntity(t)
	if _, err := EncryptMessage([]byte("no separator here"), []string{armorPublicKey(t, e)}); err != ErrInvalidMessage {
		t.Fatalf("want ErrInvalidMessage, got %v", err)
	}
}

func TestEncryptMessage_FoldedHeader(t *testing.T) {
	// A folded Subject (continuation line) must stay on the envelope and
	// remain intact.
	msg := "From: a@example.com\r\n" +
		"To: bob@example.com\r\n" +
		"Subject: a very long subject that the builder\r\n folded across lines\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"hello\r\n"
	e := newTestEntity(t)
	out, err := EncryptMessage([]byte(msg), []string{armorPublicKey(t, e)})
	if err != nil {
		t.Fatalf("EncryptMessage: %v", err)
	}
	if !strings.Contains(string(out), "Subject: a very long subject that the builder\r\n folded across lines\r\n") {
		t.Errorf("folded subject not preserved:\n%s", out)
	}
	inner := string(decryptPayload(t, out, e))
	if !strings.Contains(inner, "hello") {
		t.Error("body lost for simple text message")
	}
}
