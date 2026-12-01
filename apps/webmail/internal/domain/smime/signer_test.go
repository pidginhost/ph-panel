package smime

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/digitorus/pkcs7"
	"github.com/google/uuid"
)

type fakeActiveCertSelector struct {
	cert Cert
	err  error
}

func (s fakeActiveCertSelector) ActiveCertForIdentity(context.Context, uuid.UUID, uuid.UUID) (Cert, error) {
	if s.err != nil {
		return Cert{}, s.err
	}
	return s.cert, nil
}

func TestSignerSignsStoredJSONBundleAndPreservesMimeEntity(t *testing.T) {
	now := time.Now().UTC()
	accountID := uuid.New()
	identityID := uuid.New()
	caKey := mustRSAKey(t, 2048)
	ca := mustCert(t, certSpec{
		Key:       caKey,
		Email:     "ca@example.test",
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.Add(365 * 24 * time.Hour),
		KeyUsage:  x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		IsCA:      true,
	})
	leafKey := mustRSAKey(t, 2048)
	leaf := mustCert(t, certSpec{
		Key:        leafKey,
		Email:      "user@example.com",
		NotBefore:  now.Add(-time.Hour),
		NotAfter:   now.Add(90 * 24 * time.Hour),
		KeyUsage:   x509.KeyUsageDigitalSignature,
		SignerKey:  caKey,
		SignerCert: ca,
	})
	ciphertext, err := sealKeyMaterial(leafKey, leaf, []*x509.Certificate{ca}, testEncKeyring)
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

	innerBody := []byte("--alt-1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nhello\r\n--alt-1--\r\n")
	raw := append([]byte("From: user@example.com\r\nTo: bob@example.net\r\nSubject: Signed\r\nMIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=\"alt-1\"\r\nContent-Transfer-Encoding: 7bit\r\n\r\n"), innerBody...)

	got, err := signer.Sign(context.Background(), accountID, identityID, raw)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if bytes.Contains(got, []byte("-----BEGIN PKCS7-----")) {
		t.Fatal("signature part was PEM armor despite base64 transfer encoding")
	}

	msg, err := mail.ReadMessage(bytes.NewReader(got))
	if err != nil {
		t.Fatalf("read signed message: %v", err)
	}
	if msg.Header.Get("Content-Transfer-Encoding") != "" {
		t.Fatalf("outer Content-Transfer-Encoding leaked from original body: %q", msg.Header.Get("Content-Transfer-Encoding"))
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("parse outer content-type: %v", err)
	}
	if mediaType != "multipart/signed" {
		t.Fatalf("outer media type = %q, want multipart/signed", mediaType)
	}
	if params["protocol"] != "application/pkcs7-signature" || params["micalg"] != "sha-256" || params["boundary"] == "" {
		t.Fatalf("outer content-type params = %+v", params)
	}

	mr := multipart.NewReader(msg.Body, params["boundary"])
	bodyPart, err := mr.NextPart()
	if err != nil {
		t.Fatalf("read signed body part: %v", err)
	}
	if got := bodyPart.Header.Get("Content-Type"); got != `multipart/alternative; boundary="alt-1"` {
		t.Fatalf("body part content-type = %q", got)
	}
	if got := bodyPart.Header.Get("Content-Transfer-Encoding"); got != "7bit" {
		t.Fatalf("body part content-transfer-encoding = %q", got)
	}
	gotBody, err := io.ReadAll(bodyPart)
	if err != nil {
		t.Fatalf("read signed body: %v", err)
	}
	if !bytes.Equal(gotBody, innerBody) {
		t.Fatalf("signed body changed:\n got %q\nwant %q", gotBody, innerBody)
	}

	sigPart, err := mr.NextPart()
	if err != nil {
		t.Fatalf("read signature part: %v", err)
	}
	if got := sigPart.Header.Get("Content-Transfer-Encoding"); got != "base64" {
		t.Fatalf("signature transfer encoding = %q", got)
	}
	sigDER, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, sigPart))
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	if _, err := mr.NextPart(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected exactly two signed parts, got %v", err)
	}
	p7, err := pkcs7.Parse(sigDER)
	if err != nil {
		t.Fatalf("parse pkcs7: %v", err)
	}
	signedEntity := append([]byte("Content-Type: multipart/alternative; boundary=\"alt-1\"\r\nContent-Transfer-Encoding: 7bit\r\n\r\n"), innerBody...)
	p7.Content = signedEntity
	if err := p7.Verify(); err != nil {
		t.Fatalf("verify signed entity: %v", err)
	}
	tampered := append([]byte(nil), signedEntity...)
	tampered[len(tampered)-1] ^= 1
	p7.Content = tampered
	if err := p7.Verify(); err == nil {
		t.Fatal("tampered signed entity verified")
	}
}

func TestSignerDecryptsPreviousKeyMaterialDuringRotation(t *testing.T) {
	now := time.Now().UTC()
	accountID := uuid.New()
	identityID := uuid.New()
	caKey := mustRSAKey(t, 2048)
	ca := mustCert(t, certSpec{
		Key:       caKey,
		Email:     "ca@example.test",
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.Add(365 * 24 * time.Hour),
		KeyUsage:  x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		IsCA:      true,
	})
	leafKey := mustRSAKey(t, 2048)
	leaf := mustCert(t, certSpec{
		Key:        leafKey,
		Email:      "user@example.com",
		NotBefore:  now.Add(-time.Hour),
		NotAfter:   now.Add(90 * 24 * time.Hour),
		KeyUsage:   x509.KeyUsageDigitalSignature,
		SignerKey:  caKey,
		SignerCert: ca,
	})
	ciphertext, err := sealKeyMaterial(leafKey, leaf, []*x509.Certificate{ca}, testEncKeyring)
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
	signer, err := NewSigner(fakeActiveCertSelector{cert: cert}, mustSmimeRotationKeyring())
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}

	raw := []byte("From: user@example.com\r\nTo: bob@example.net\r\nSubject: Signed\r\n\r\nhello\r\n")
	got, err := signer.Sign(context.Background(), accountID, identityID, raw)
	if err != nil {
		t.Fatalf("sign previous-key material: %v", err)
	}
	if !bytes.Contains(got, []byte("multipart/signed")) {
		t.Fatalf("signed body missing multipart/signed wrapper:\n%s", got)
	}
}

func TestParseMIMEEnvelopeRequiresHeaderTerminator(t *testing.T) {
	_, err := parseMIMEEnvelope([]byte("Subject: no terminator\r\nContent-Type: text/plain\r\nbody"))
	if err == nil || !strings.Contains(err.Error(), "header terminator") {
		t.Fatalf("expected header terminator error, got %v", err)
	}
}

func TestActiveCertForIdentitySkipsUnusableRowsAndChoosesNewest(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	accountID := uuid.New()
	identityID := uuid.New()
	otherIdentityID := uuid.New()
	revokedAt := now.Add(-time.Minute)
	oldUsable := Cert{
		ID:             uuid.New(),
		EmailAccountID: accountID,
		IdentityID:     &identityID,
		NotBefore:      now.Add(-time.Hour),
		NotAfter:       now.Add(time.Hour),
		CreatedAt:      now.Add(-30 * time.Minute),
	}
	newUsable := oldUsable
	newUsable.ID = uuid.New()
	newUsable.CreatedAt = now.Add(-10 * time.Minute)
	expired := oldUsable
	expired.ID = uuid.New()
	expired.NotAfter = now.Add(-time.Minute)
	expired.CreatedAt = now
	revoked := oldUsable
	revoked.ID = uuid.New()
	revoked.RevokedAt = &revokedAt
	revoked.CreatedAt = now.Add(time.Minute)
	otherIdentity := oldUsable
	otherIdentity.ID = uuid.New()
	otherIdentity.IdentityID = &otherIdentityID
	otherIdentity.CreatedAt = now.Add(2 * time.Minute)

	store := &fakeCertStore{listRows: []Cert{expired, oldUsable, revoked, otherIdentity, newUsable}}
	svc := newTestService(t, store, fakeIdentityLookup{"user@example.com": identityID}, nil)

	got, err := svc.ActiveCertForIdentity(context.Background(), accountID, identityID)
	if err != nil {
		t.Fatalf("active cert: %v", err)
	}
	if got.ID != newUsable.ID {
		t.Fatalf("selected cert %s, want newest usable %s", got.ID, newUsable.ID)
	}
}

func TestActiveCertForIdentityReturnsNotFoundWhenOnlyExpired(t *testing.T) {
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	identityID := uuid.New()
	store := &fakeCertStore{listRows: []Cert{{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		IdentityID:     &identityID,
		NotBefore:      now.Add(-2 * time.Hour),
		NotAfter:       now.Add(-time.Hour),
		CreatedAt:      now.Add(-time.Hour),
	}}}
	svc := newTestService(t, store, fakeIdentityLookup{"user@example.com": identityID}, nil)

	_, err := svc.ActiveCertForIdentity(context.Background(), uuid.New(), identityID)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestSignerRejectsCorruptedKeyMaterialFingerprint(t *testing.T) {
	now := time.Now().UTC()
	accountID := uuid.New()
	identityID := uuid.New()
	key := mustRSAKey(t, 2048)
	leaf := mustCert(t, certSpec{
		Key:       key,
		Email:     "user@example.com",
		NotBefore: now.Add(-time.Hour),
		NotAfter:  now.Add(time.Hour),
		KeyUsage:  x509.KeyUsageDigitalSignature,
	})
	ciphertext, err := sealKeyMaterial(key, leaf, nil, testEncKeyring)
	if err != nil {
		t.Fatalf("seal key material: %v", err)
	}
	wrongFingerprint := make([]byte, 32)
	if _, err := rand.Read(wrongFingerprint); err != nil {
		t.Fatalf("random fingerprint: %v", err)
	}
	cert := Cert{
		EmailAccountID:        accountID,
		IdentityID:            &identityID,
		KeyMaterialCiphertext: ciphertext,
		NotBefore:             leaf.NotBefore,
		NotAfter:              leaf.NotAfter,
		FingerprintSHA256:     wrongFingerprint,
	}
	signer, err := NewSigner(fakeActiveCertSelector{cert: cert}, testEncKeyring)
	if err != nil {
		t.Fatalf("new signer: %v", err)
	}

	_, err = signer.Sign(context.Background(), accountID, identityID, []byte("Subject: hi\r\nContent-Type: text/plain\r\n\r\nbody"))
	if err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("expected fingerprint mismatch, got %v", err)
	}
}
