package methods

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	domainsession "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/smime"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

type fakeSmimeCertService struct {
	uploadIn  smime.UploadInput
	uploadOut smime.Cert
	uploadErr error
	listIn    uuid.UUID
	listOut   []smime.CertMetadata
	listErr   error
	deleteIn  struct {
		accountID uuid.UUID
		id        uuid.UUID
	}
	deleteErr error
}

func (s *fakeSmimeCertService) Upload(_ context.Context, in smime.UploadInput) (smime.Cert, error) {
	s.uploadIn = in
	s.uploadIn.PKCS12Blob = append([]byte(nil), in.PKCS12Blob...)
	if s.uploadErr != nil {
		return smime.Cert{}, s.uploadErr
	}
	return s.uploadOut, nil
}

func (s *fakeSmimeCertService) List(_ context.Context, accountID uuid.UUID) ([]smime.CertMetadata, error) {
	s.listIn = accountID
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.listOut, nil
}

func (s *fakeSmimeCertService) Delete(_ context.Context, accountID, id uuid.UUID) error {
	s.deleteIn.accountID = accountID
	s.deleteIn.id = id
	return s.deleteErr
}

func smimeSessionContext(t *testing.T) (context.Context, domainsession.Session) {
	t.Helper()
	sess := domainsession.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.New(),
		OwnerEmail:     "user@example.com",
	}
	return contextWithSession(t, sess), sess
}

func TestSmimeCertUploadPassesDecodedBlobAndSessionAccount(t *testing.T) {
	certID := uuid.New()
	identityID := uuid.New()
	now := time.Date(2026, 5, 28, 12, 0, 0, 0, time.UTC)
	svc := &fakeSmimeCertService{
		uploadOut: smime.Cert{
			ID:                certID,
			IdentityID:        &identityID,
			SubjectDN:         "CN=user@example.com",
			IssuerDN:          "CN=issuer",
			NotBefore:         now.Add(-time.Hour),
			NotAfter:          now.Add(time.Hour),
			FingerprintSHA256: []byte{0x01, 0x02, 0x03},
			CreatedAt:         now,
		},
	}
	ctx, sess := smimeSessionContext(t)
	blob := []byte("p12 bytes")
	raw, err := json.Marshal(SmimeCertUploadIn{
		PKCS12Base64: base64.StdEncoding.EncodeToString(blob),
		Passphrase:   "secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	out, err := SmimeCertUpload(svc)(ctx, raw)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if svc.uploadIn.EmailAccountID != sess.EmailAccountID {
		t.Fatalf("account id = %s, want %s", svc.uploadIn.EmailAccountID, sess.EmailAccountID)
	}
	if string(svc.uploadIn.PKCS12Blob) != string(blob) || svc.uploadIn.Passphrase != "secret" {
		t.Fatalf("upload input = %+v", svc.uploadIn)
	}
	resp, ok := out.(SmimeCertUploadOut)
	if !ok {
		t.Fatalf("out type = %T", out)
	}
	if resp.Cert.ID != certID || resp.Cert.FingerprintSHA256Hex != "010203" {
		t.Fatalf("response cert = %+v", resp.Cert)
	}
}

func TestSmimeCertUploadMapsValidationErrors(t *testing.T) {
	ctx, _ := smimeSessionContext(t)
	raw, err := json.Marshal(SmimeCertUploadIn{
		PKCS12Base64: base64.StdEncoding.EncodeToString([]byte("p12")),
		Passphrase:   "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, serviceErr := range map[string]error{
		"invalid":       smime.ErrInvalidPKCS12,
		"expired":       smime.ErrExpiredCert,
		"not yet valid": smime.ErrNotYetValidCert,
		"usage":         smime.ErrMissingKeyUsage,
		"weak":          smime.ErrWeakKey,
		"identity":      smime.ErrIdentityMismatch,
		"duplicate":     smime.ErrAlreadyExists,
	} {
		svc := &fakeSmimeCertService{uploadErr: serviceErr}
		_, err := SmimeCertUpload(svc)(ctx, raw)
		var p *wmhttp.Problem
		if !errors.As(err, &p) || p.Status != 400 || p.Type != wmhttp.ProblemInvalidArgs {
			t.Fatalf("%s: expected invalidArgs 400, got %v", name, err)
		}
	}
}

func TestSmimeCertListReturnsEmptySlice(t *testing.T) {
	svc := &fakeSmimeCertService{}
	ctx, sess := smimeSessionContext(t)

	out, err := SmimeCertList(svc)(ctx, nil)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if svc.listIn != sess.EmailAccountID {
		t.Fatalf("account id = %s, want %s", svc.listIn, sess.EmailAccountID)
	}
	resp, ok := out.(SmimeCertListOut)
	if !ok {
		t.Fatalf("out type = %T", out)
	}
	if resp.Certs == nil || len(resp.Certs) != 0 {
		t.Fatalf("certs = %#v, want empty non-nil slice", resp.Certs)
	}
}

func TestSmimeCertDeleteMapsNotFound(t *testing.T) {
	certID := uuid.New()
	svc := &fakeSmimeCertService{deleteErr: smime.ErrNotFound}
	ctx, sess := smimeSessionContext(t)
	raw, err := json.Marshal(SmimeCertDeleteIn{ID: certID.String()})
	if err != nil {
		t.Fatal(err)
	}

	_, err = SmimeCertDelete(svc)(ctx, raw)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Status != 404 {
		t.Fatalf("expected 404 problem, got %v", err)
	}
	if svc.deleteIn.accountID != sess.EmailAccountID || svc.deleteIn.id != certID {
		t.Fatalf("delete input = %+v", svc.deleteIn)
	}
}

func TestSmimeCertHandlersRejectNilAccountSession(t *testing.T) {
	ctx := contextWithSession(t, domainsession.Session{
		ID:             uuid.New(),
		EmailAccountID: uuid.Nil,
		OwnerEmail:     "user@example.com",
	})

	_, err := SmimeCertList(&fakeSmimeCertService{})(ctx, nil)
	var p *wmhttp.Problem
	if !errors.As(err, &p) || p.Type != wmhttp.ProblemInternal {
		t.Fatalf("expected internal problem for nil account session, got %v", err)
	}
}
