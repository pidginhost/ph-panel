package smime

import (
	"bytes"
	"context"
	"crypto/x509"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestVerifierAcceptsSignerOutput(t *testing.T) {
	// Anchored to the real clock, not a fixed date: these tests round-trip
	// through the signer, and pkcs7 stamps signingTime with time.Now() and
	// rejects a signature whose signing time falls outside the signing
	// certificate's validity. A hardcoded date silently expires the fixture.
	now := time.Now().UTC()
	accountID := uuid.New()
	identityID := uuid.New()
	leaf, signed, ca := signedTestMessage(t, now, accountID, identityID)
	roots := x509.NewCertPool()
	roots.AddCert(ca)

	verifier := NewVerifier(roots)
	verifier.now = func() time.Time { return now }
	rec, err := verifier.Verify(VerifyInput{
		EmailAccountID: accountID,
		Mailbox:        "mbox-AbC123_xYz",
		UIDValidity:    44,
		UID:            55,
		MIMEBody:       signed,
	})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if rec.Status != StatusValid || rec.ReasonCode != "ok" {
		t.Fatalf("status = %s/%s, want valid/ok", rec.Status, rec.ReasonCode)
	}
	if rec.Mailbox != "mbox-AbC123_xYz" {
		t.Fatalf("mailbox = %q, want original canonical id", rec.Mailbox)
	}
	if rec.SignerEmail != "user@example.com" {
		t.Fatalf("signer email = %q", rec.SignerEmail)
	}
	if !bytes.Equal(rec.SignerFingerprintSHA256, fingerprintBytes(leaf)) {
		t.Fatal("signer fingerprint was not recorded")
	}
	if len(rec.SignatureSHA256) != 32 {
		t.Fatalf("signature hash length = %d", len(rec.SignatureSHA256))
	}
}

func TestVerifierRejectsTamperedSignedBody(t *testing.T) {
	// Anchored to the real clock, not a fixed date: these tests round-trip
	// through the signer, and pkcs7 stamps signingTime with time.Now() and
	// rejects a signature whose signing time falls outside the signing
	// certificate's validity. A hardcoded date silently expires the fixture.
	now := time.Now().UTC()
	accountID := uuid.New()
	identityID := uuid.New()
	_, signed, ca := signedTestMessage(t, now, accountID, identityID)
	tampered := bytes.Replace(signed, []byte("hello signed body"), []byte("HELLO signed body"), 1)
	if bytes.Equal(tampered, signed) {
		t.Fatal("test message body was not tampered")
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)

	verifier := NewVerifier(roots)
	verifier.now = func() time.Time { return now }
	rec, err := verifier.Verify(VerifyInput{
		EmailAccountID: accountID,
		Mailbox:        "mbox-inbox",
		UIDValidity:    1,
		UID:            2,
		MIMEBody:       tampered,
	})
	if err != nil {
		t.Fatalf("verify tampered: %v", err)
	}
	if rec.Status != StatusInvalid || rec.ReasonCode != "signature_mismatch" {
		t.Fatalf("status = %s/%s, want invalid/signature_mismatch", rec.Status, rec.ReasonCode)
	}
	if len(rec.SignatureSHA256) != 32 {
		t.Fatalf("signature hash length = %d", len(rec.SignatureSHA256))
	}
}

func TestVerifierUnsupportedRecordCarriesStableHashAndPreservesMailboxID(t *testing.T) {
	body := []byte("Subject: Plain\r\nContent-Type: text/plain\r\n\r\nhello")
	verifier := NewVerifier(x509.NewCertPool())
	rec, err := verifier.Verify(VerifyInput{
		EmailAccountID: uuid.New(),
		Mailbox:        "mbox-AbC123_xYz",
		UIDValidity:    1,
		UID:            2,
		MIMEBody:       body,
	})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if rec.Status != StatusUnsupported || rec.ReasonCode != "not_multipart_signed" {
		t.Fatalf("status = %s/%s, want unsupported/not_multipart_signed", rec.Status, rec.ReasonCode)
	}
	if rec.Mailbox != "mbox-AbC123_xYz" {
		t.Fatalf("mailbox = %q, want original canonical id", rec.Mailbox)
	}
	if !bytes.Equal(rec.SignatureSHA256, hash256(body)) {
		t.Fatal("unsupported record did not get a stable 32-byte hash")
	}
}

func TestSplitMultipartSignedPreservesSignedEntityAndDecodesBase64Signature(t *testing.T) {
	body := strings.NewReader("" +
		"preamble\r\n" +
		"--b\r\n" +
		"Content-Type: text/plain;\r\n" +
		"\tcharset=utf-8\r\n" +
		"X-Exact: one\r\n" +
		"\r\n" +
		"hello\r\n" +
		"--b\r\n" +
		"Content-Type: application/pkcs7-signature\r\n" +
		"Content-Transfer-Encoding: base64\r\n" +
		"\r\n" +
		"AQID\r\n" +
		"--b--\r\n" +
		"epilogue\r\n")

	signedEntity, sigDER, err := splitMultipartSigned(body, "b")
	if err != nil {
		t.Fatalf("split multipart/signed: %v", err)
	}
	wantEntity := []byte("Content-Type: text/plain;\r\n\tcharset=utf-8\r\nX-Exact: one\r\n\r\nhello")
	if !bytes.Equal(signedEntity, wantEntity) {
		t.Fatalf("signed entity changed:\n got %q\nwant %q", signedEntity, wantEntity)
	}
	if !bytes.Equal(sigDER, []byte{1, 2, 3}) {
		t.Fatalf("signature DER = %x, want 010203", sigDER)
	}
}

type testCA struct {
	key  any
	cert *x509.Certificate
}

func signedTestCA(t *testing.T, now time.Time) testCA {
	t.Helper()
	key := mustRSAKey(t, 2048)
	cert := mustCert(t, certSpec{
		Key:       key,
		Email:     "ca@example.test",
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.Add(365 * 24 * time.Hour),
		KeyUsage:  x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		IsCA:      true,
	})
	return testCA{key: key, cert: cert}
}

func signedTestMessage(t *testing.T, now time.Time, accountID, identityID uuid.UUID) (*x509.Certificate, []byte, *x509.Certificate) {
	t.Helper()
	return signedTestMessageFor(t, now, accountID, identityID, "user@example.com", "user@example.com")
}

// signedTestMessageFor signs a message whose outer From header is from,
// with a leaf certificate carrying emails as its rfc822Name SANs.
func signedTestMessageFor(t *testing.T, now time.Time, accountID, identityID uuid.UUID, from string, emails ...string) (*x509.Certificate, []byte, *x509.Certificate) {
	t.Helper()
	ca := signedTestCA(t, now)
	leafKey := mustRSAKey(t, 2048)
	leaf := mustCert(t, certSpec{
		Key:         leafKey,
		Email:       emails[0],
		ExtraEmails: emails[1:],
		NotBefore:   now.Add(-time.Hour),
		NotAfter:    now.Add(90 * 24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		SignerKey:   ca.key,
		SignerCert:  ca.cert,
	})
	ciphertext, err := sealKeyMaterial(leafKey, leaf, []*x509.Certificate{ca.cert}, testEncKeyring)
	if err != nil {
		t.Fatalf("seal key material: %v", err)
	}
	cert := Cert{
		EmailAccountID:        accountID,
		IdentityID:            &identityID,
		KeyMaterialCiphertext: ciphertext,
		NotBefore:             leaf.NotBefore,
		NotAfter:              leaf.NotAfter,
		FingerprintSHA256:     fingerprintBytes(leaf),
	}
	signer, err := NewSigner(fakeActiveCertSelector{cert: cert}, testEncKeyring)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}
	raw := []byte("From: " + from + "\r\nTo: bob@example.net\r\nSubject: Signed\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 7bit\r\n\r\nhello signed body\r\n")
	signed, err := signer.Sign(context.Background(), accountID, identityID, raw)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return leaf, signed, ca.cert
}

// TestVerifierBindsSignerToFromHeader covers a correctly signed message
// whose From header names someone the signer's certificate does not.
// The outer headers are outside the signed entity, so a sender holding
// any trusted certificate could otherwise put a "Signed" badge on mail
// claiming to come from anyone.
func TestVerifierBindsSignerToFromHeader(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name   string
		from   string
		emails []string
		want   SignatureStatus
		reason string
	}{
		{"matching address", "user@example.com", []string{"user@example.com"}, StatusValid, "ok"},
		{"display name and case", `"Some User" <User@Example.COM>`, []string{"user@example.com"}, StatusValid, "ok"},
		{"unknown charset display name", "=?x-unknown?Q?Us=E9r?= <user@example.com>", []string{"user@example.com"}, StatusValid, "ok"},
		{"second certificate address", "alias@example.com", []string{"user@example.com", "alias@example.com"}, StatusValid, "ok"},
		{"different address", "ceo@victim.example", []string{"user@example.com"}, StatusInvalid, "signer_mismatch"},
		{"extra author", "user@example.com, ceo@victim.example", []string{"user@example.com"}, StatusInvalid, "signer_mismatch"},
		{"lookalike display name", `"user@example.com" <ceo@victim.example>`, []string{"user@example.com"}, StatusInvalid, "signer_mismatch"},
		{"unparseable", "not an address", []string{"user@example.com"}, StatusInvalid, "signer_mismatch"},
		{"quoted local part", `"user"@example.com`, []string{"user@example.com"}, StatusValid, "ok"},
		{"quoted certificate local part", "user@example.com", []string{`"user"@example.com`}, StatusValid, "ok"},
		{"matching quoted whitespace", `" user"@example.com`, []string{`" user"@example.com`}, StatusValid, "ok"},
		{"leading space in local part", `" user"@example.com`, []string{"user@example.com"}, StatusInvalid, "signer_mismatch"},
		{"leading tab in local part", "\"\tuser\"@example.com", []string{"user@example.com"}, StatusInvalid, "signer_mismatch"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, signed, ca := signedTestMessageFor(t, now, uuid.New(), uuid.New(), c.from, c.emails...)
			roots := x509.NewCertPool()
			roots.AddCert(ca)
			verifier := NewVerifier(roots)
			verifier.now = func() time.Time { return now }
			rec, err := verifier.Verify(VerifyInput{EmailAccountID: uuid.New(), Mailbox: "mbox-inbox", UIDValidity: 1, UID: 2, MIMEBody: signed})
			if err != nil {
				t.Fatalf("verify: %v", err)
			}
			if rec.Status != c.want || rec.ReasonCode != c.reason {
				t.Fatalf("status = %s/%s, want %s/%s", rec.Status, rec.ReasonCode, c.want, c.reason)
			}
		})
	}
}

func TestVerifierRejectsDuplicateFromHeaders(t *testing.T) {
	now := time.Now().UTC()
	_, signed, ca := signedTestMessage(t, now, uuid.New(), uuid.New())
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	verifier := NewVerifier(roots)
	verifier.now = func() time.Time { return now }
	for _, from := range []string{"ceo@victim.example", "user@example.com", ""} {
		t.Run(from, func(t *testing.T) {
			// Outer headers are unsigned. A second From must not be
			// ignored just because the first one matches the certificate.
			modified := bytes.Replace(signed, []byte("From: user@example.com\r\n"),
				[]byte("From: user@example.com\r\nfRoM: "+from+"\r\n"), 1)
			require.NotEqual(t, signed, modified)
			rec, err := verifier.Verify(VerifyInput{MIMEBody: modified})
			require.NoError(t, err)
			require.Equal(t, StatusInvalid, rec.Status)
			require.Equal(t, "signer_mismatch", rec.ReasonCode)
		})
	}
}

func TestVerifierRejectsMissingFromHeader(t *testing.T) {
	now := time.Now().UTC()
	_, signed, ca := signedTestMessage(t, now, uuid.New(), uuid.New())
	stripped := bytes.Replace(signed, []byte("From: user@example.com\r\n"), nil, 1)
	if bytes.Equal(stripped, signed) {
		t.Fatal("From header was not removed")
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	verifier := NewVerifier(roots)
	verifier.now = func() time.Time { return now }
	rec, err := verifier.Verify(VerifyInput{EmailAccountID: uuid.New(), Mailbox: "mbox-inbox", UIDValidity: 1, UID: 2, MIMEBody: stripped})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if rec.Status != StatusInvalid || rec.ReasonCode != "signer_mismatch" {
		t.Fatalf("status = %s/%s, want invalid/signer_mismatch", rec.Status, rec.ReasonCode)
	}
}
