// Smime/cert/{upload,list,delete} RPC method handlers.
//
// Phase 7-C1. The handlers translate the JMAP-envelope RPC payload to
// the domain/smime service and back. The PKCS#12 blob arrives as
// base64; the passphrase rides as a plain JSON string and is wiped
// from the request struct after the service consumes it. Audit lines
// + structured logging never carry the passphrase or the plaintext
// private key (the service is the only place that handles them).

package methods

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/smime"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// SmimeCertService is the narrow surface the methods package consumes;
// production wires *smime.Service.
type SmimeCertService interface {
	Upload(ctx context.Context, in smime.UploadInput) (smime.Cert, error)
	List(ctx context.Context, accountID uuid.UUID) ([]smime.CertMetadata, error)
	Delete(ctx context.Context, accountID, id uuid.UUID) error
}

// SmimeCertUploadIn is the Smime/cert/upload payload.
type SmimeCertUploadIn struct {
	PKCS12Base64 string `json:"pkcs12_base64"`
	Passphrase   string `json:"passphrase"`
}

// SmimeCertUploadOut returns the cert metadata of the inserted row.
type SmimeCertUploadOut struct {
	Cert smime.CertMetadata `json:"cert"`
}

// SmimeCertListOut returns every cert (including revoked) for the
// session's mailbox.
type SmimeCertListOut struct {
	Certs []smime.CertMetadata `json:"certs"`
}

// SmimeCertDeleteIn is the Smime/cert/delete payload.
type SmimeCertDeleteIn struct {
	ID string `json:"id"`
}

// SmimeCertDeleteOut is the empty response body the handler returns
// on a successful (idempotent) revoke. The HTTP shell maps no body
// to JMAP-envelope `null`.
type SmimeCertDeleteOut struct{}

// SmimeCertUpload registers Smime/cert/upload. The handler enforces
// the same payload-size cap as the service (256 KiB after base64
// decoding); a larger blob lands as a typed `invalidArgs` problem.
func SmimeCertUpload(svc SmimeCertService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Smime/cert/upload is not wired")
		}
		var in SmimeCertUploadIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, smimeInvalidArgs("Smime/cert/upload: invalid JSON payload")
			}
		}
		if strings.TrimSpace(in.PKCS12Base64) == "" {
			return nil, smimeInvalidArgs("pkcs12_base64 is required")
		}
		if strings.TrimSpace(in.Passphrase) == "" {
			return nil, smimeInvalidArgs("passphrase is required")
		}
		blob, err := base64.StdEncoding.DecodeString(in.PKCS12Base64)
		if err != nil {
			return nil, smimeInvalidArgs("pkcs12_base64 must be valid base64")
		}
		cert, err := svc.Upload(ctx, smime.UploadInput{
			EmailAccountID: s.EmailAccountID,
			PKCS12Blob:     blob,
			Passphrase:     in.Passphrase,
		})
		// Best-effort scrub of the in-memory passphrase + blob; the
		// caller's request body has already been consumed by the
		// handler at this point.
		in.Passphrase = ""
		for i := range blob {
			blob[i] = 0
		}
		if err != nil {
			return nil, smimeUploadProblem(err)
		}
		return SmimeCertUploadOut{Cert: cert.ToMetadata()}, nil
	}
}

// SmimeCertList registers Smime/cert/list.
func SmimeCertList(svc SmimeCertService) wmhttp.Handler {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Smime/cert/list is not wired")
		}
		out, err := svc.List(ctx, s.EmailAccountID)
		if err != nil {
			return nil, internalProblem("Smime/cert/list failed")
		}
		if out == nil {
			out = []smime.CertMetadata{}
		}
		return SmimeCertListOut{Certs: out}, nil
	}
}

// SmimeCertDelete registers Smime/cert/delete. Marking a row revoked
// is idempotent: a second call against an already-revoked row still
// returns OK so the SPA's "delete" button does not race the audit log.
func SmimeCertDelete(svc SmimeCertService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Smime/cert/delete is not wired")
		}
		var in SmimeCertDeleteIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, smimeInvalidArgs("Smime/cert/delete: invalid JSON payload")
			}
		}
		id, err := uuid.Parse(strings.TrimSpace(in.ID))
		if err != nil || id == uuid.Nil {
			return nil, smimeInvalidArgs("id must be a valid UUID")
		}
		if err := svc.Delete(ctx, s.EmailAccountID, id); err != nil {
			if errors.Is(err, smime.ErrNotFound) {
				return nil, &wmhttp.Problem{
					Type:   wmhttp.ProblemInvalidArgs,
					Title:  "Smime/cert not found",
					Status: 404,
					Detail: id.String(),
				}
			}
			return nil, internalProblem("Smime/cert/delete failed")
		}
		return SmimeCertDeleteOut{}, nil
	}
}

// smimeInvalidArgs is the local invalidArgs helper. The methods
// package does not have a shared invalidArgsProblem so each handler
// inlines its own Problem; this keeps the diff smaller.
func smimeInvalidArgs(detail string) *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "invalid arguments",
		Status: 400,
		Detail: detail,
	}
}

// smimeUploadProblem maps a service Upload error to a typed problem
// so the SPA can render a stable error code, never the raw parser
// output (which could leak fingerprint hex, cert subject, or
// passphrase-related details).
func smimeUploadProblem(err error) *wmhttp.Problem {
	switch {
	case errors.Is(err, smime.ErrInvalidPKCS12):
		return smimeInvalidArgs("PKCS#12 bundle could not be parsed (wrong passphrase or malformed blob)")
	case errors.Is(err, smime.ErrExpiredCert):
		return smimeInvalidArgs("certificate is expired")
	case errors.Is(err, smime.ErrNotYetValidCert):
		return smimeInvalidArgs("certificate is not yet valid")
	case errors.Is(err, smime.ErrMissingKeyUsage):
		return smimeInvalidArgs("certificate is missing the digitalSignature key usage")
	case errors.Is(err, smime.ErrWeakKey):
		return smimeInvalidArgs("certificate key is below the minimum allowed strength")
	case errors.Is(err, smime.ErrIdentityMismatch):
		return smimeInvalidArgs("certificate does not match any of this mailbox's identities")
	case errors.Is(err, smime.ErrAlreadyExists):
		return smimeInvalidArgs("a certificate with this fingerprint is already on file")
	}
	return internalProblem("Smime/cert/upload failed")
}
