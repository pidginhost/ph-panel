// Openpgp/{key,ring}/* RPC method handlers.
//
// Phase 7-D1. The handlers translate the JMAP-shape RPC payload to
// the domain/openpgp service and back. The panel sees only the
// AES-GCM ciphertext + nonce + Argon2id KDF parameters; the
// plaintext private key never leaves the browser.
//
// Sentinel-error mapping converts service-level validation failures
// to typed `invalidArgs` problems so the SPA can render a stable
// error code instead of parsing free-form detail text.

package methods

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/openpgp"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// OpenpgpService is the narrow surface the methods package consumes;
// production wires *openpgp.Service.
type OpenpgpService interface {
	KeyUpload(ctx context.Context, in openpgp.KeyUploadInput) (openpgp.Key, error)
	KeyList(ctx context.Context, accountID uuid.UUID) ([]openpgp.Key, error)
	KeyDelete(ctx context.Context, accountID, id uuid.UUID) error
	RingImport(ctx context.Context, in openpgp.RingImportInput) (openpgp.RingEntry, error)
	RingList(ctx context.Context, accountID uuid.UUID) ([]openpgp.RingEntry, error)
	RingDelete(ctx context.Context, accountID, id uuid.UUID) error
}

// OpenpgpKeyUploadIn is the Openpgp/key/upload payload. The
// ciphertext + nonce arrive base64-encoded so JSON encoding does not
// fight binary bytes.
type OpenpgpKeyUploadIn struct {
	KeyID                   string         `json:"key_id"`
	FingerprintHex          string         `json:"fingerprint_hex"`
	PubkeyArmored           string         `json:"pubkey_armored"`
	PrivateKeyCiphertextB64 string         `json:"private_key_ciphertext_b64"`
	PrivateKeyNonceB64      string         `json:"private_key_nonce_b64"`
	KDFParams               map[string]any `json:"kdf_params"`
}

// OpenpgpKeyUploadOut returns the wire shape of the inserted row.
type OpenpgpKeyUploadOut struct {
	Key openpgp.KeyWire `json:"key"`
}

// OpenpgpKeyListOut returns every key (including revoked) for the
// session's mailbox.
type OpenpgpKeyListOut struct {
	Keys []openpgp.KeyWire `json:"keys"`
}

// OpenpgpKeyDeleteIn is the Openpgp/key/delete payload.
type OpenpgpKeyDeleteIn struct {
	ID string `json:"id"`
}

// OpenpgpKeyDeleteOut is the empty response body on idempotent revoke.
type OpenpgpKeyDeleteOut struct{}

// OpenpgpKeyUpload registers Openpgp/key/upload.
func OpenpgpKeyUpload(svc OpenpgpService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Openpgp/key/upload is not wired")
		}
		var in OpenpgpKeyUploadIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, openpgpInvalidArgs("Openpgp/key/upload: invalid JSON payload")
			}
		}
		ciphertext, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.PrivateKeyCiphertextB64))
		if err != nil {
			return nil, openpgpInvalidArgs("private_key_ciphertext_b64 must be valid base64")
		}
		nonce, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.PrivateKeyNonceB64))
		if err != nil {
			return nil, openpgpInvalidArgs("private_key_nonce_b64 must be valid base64")
		}
		key, err := svc.KeyUpload(ctx, openpgp.KeyUploadInput{
			EmailAccountID:       s.EmailAccountID,
			KeyID:                in.KeyID,
			FingerprintHex:       in.FingerprintHex,
			PubkeyArmored:        in.PubkeyArmored,
			PrivateKeyCiphertext: ciphertext,
			PrivateKeyNonce:      nonce,
			KDFParams:            in.KDFParams,
		})
		if err != nil {
			return nil, openpgpKeyUploadProblem(err)
		}
		return OpenpgpKeyUploadOut{Key: key.ToWire()}, nil
	}
}

// OpenpgpKeyList registers Openpgp/key/list.
func OpenpgpKeyList(svc OpenpgpService) wmhttp.Handler {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Openpgp/key/list is not wired")
		}
		out, err := svc.KeyList(ctx, s.EmailAccountID)
		if err != nil {
			return nil, internalProblem("Openpgp/key/list failed")
		}
		wire := make([]openpgp.KeyWire, 0, len(out))
		for _, k := range out {
			wire = append(wire, k.ToWire())
		}
		return OpenpgpKeyListOut{Keys: wire}, nil
	}
}

// OpenpgpKeyDelete registers Openpgp/key/delete.
func OpenpgpKeyDelete(svc OpenpgpService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Openpgp/key/delete is not wired")
		}
		var in OpenpgpKeyDeleteIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, openpgpInvalidArgs("Openpgp/key/delete: invalid JSON payload")
			}
		}
		id, err := uuid.Parse(strings.TrimSpace(in.ID))
		if err != nil || id == uuid.Nil {
			return nil, openpgpInvalidArgs("id must be a valid UUID")
		}
		if err := svc.KeyDelete(ctx, s.EmailAccountID, id); err != nil {
			return nil, openpgpDeleteProblem("key", id, err)
		}
		return OpenpgpKeyDeleteOut{}, nil
	}
}

// OpenpgpRingImportIn is the Openpgp/ring/import payload.
type OpenpgpRingImportIn struct {
	RecipientEmail string             `json:"recipient_email"`
	FingerprintHex string             `json:"fingerprint_hex"`
	KeyID          string             `json:"key_id"`
	PubkeyArmored  string             `json:"pubkey_armored"`
	TrustState     openpgp.TrustState `json:"trust_state,omitempty"`
}

// OpenpgpRingImportOut returns the wire shape of the inserted row.
type OpenpgpRingImportOut struct {
	Entry openpgp.RingEntryWire `json:"entry"`
}

// OpenpgpRingListOut returns every ring row for the session's mailbox.
type OpenpgpRingListOut struct {
	Entries []openpgp.RingEntryWire `json:"entries"`
}

// OpenpgpRingDeleteIn is the Openpgp/ring/delete payload.
type OpenpgpRingDeleteIn struct {
	ID string `json:"id"`
}

// OpenpgpRingDeleteOut is the empty response body on idempotent revoke.
type OpenpgpRingDeleteOut struct{}

// OpenpgpRingImport registers Openpgp/ring/import.
func OpenpgpRingImport(svc OpenpgpService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Openpgp/ring/import is not wired")
		}
		var in OpenpgpRingImportIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, openpgpInvalidArgs("Openpgp/ring/import: invalid JSON payload")
			}
		}
		entry, err := svc.RingImport(ctx, openpgp.RingImportInput{
			EmailAccountID: s.EmailAccountID,
			RecipientEmail: in.RecipientEmail,
			FingerprintHex: in.FingerprintHex,
			KeyID:          in.KeyID,
			PubkeyArmored:  in.PubkeyArmored,
			TrustState:     in.TrustState,
		})
		if err != nil {
			return nil, openpgpRingImportProblem(err)
		}
		return OpenpgpRingImportOut{Entry: entry.ToWire()}, nil
	}
}

// OpenpgpRingList registers Openpgp/ring/list.
func OpenpgpRingList(svc OpenpgpService) wmhttp.Handler {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Openpgp/ring/list is not wired")
		}
		out, err := svc.RingList(ctx, s.EmailAccountID)
		if err != nil {
			return nil, internalProblem("Openpgp/ring/list failed")
		}
		wire := make([]openpgp.RingEntryWire, 0, len(out))
		for _, r := range out {
			wire = append(wire, r.ToWire())
		}
		return OpenpgpRingListOut{Entries: wire}, nil
	}
}

// OpenpgpRingDelete registers Openpgp/ring/delete.
func OpenpgpRingDelete(svc OpenpgpService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Openpgp/ring/delete is not wired")
		}
		var in OpenpgpRingDeleteIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, openpgpInvalidArgs("Openpgp/ring/delete: invalid JSON payload")
			}
		}
		id, err := uuid.Parse(strings.TrimSpace(in.ID))
		if err != nil || id == uuid.Nil {
			return nil, openpgpInvalidArgs("id must be a valid UUID")
		}
		if err := svc.RingDelete(ctx, s.EmailAccountID, id); err != nil {
			return nil, openpgpDeleteProblem("ring", id, err)
		}
		return OpenpgpRingDeleteOut{}, nil
	}
}

// openpgpInvalidArgs mirrors smimeInvalidArgs for openpgp handlers.
func openpgpInvalidArgs(detail string) *wmhttp.Problem {
	return &wmhttp.Problem{
		Type:   wmhttp.ProblemInvalidArgs,
		Title:  "invalid arguments",
		Status: 400,
		Detail: detail,
	}
}

// openpgpKeyUploadProblem maps service-level Upload errors to typed
// problems. The wire format pins one detail string per sentinel so
// the SPA can render a stable code; the raw internal err message
// never leaks.
func openpgpKeyUploadProblem(err error) *wmhttp.Problem {
	switch {
	case errors.Is(err, openpgp.ErrInvalidFingerprint):
		return openpgpInvalidArgs("fingerprint_hex must be 40-64 lowercase hex characters")
	case errors.Is(err, openpgp.ErrInvalidKeyID):
		return openpgpInvalidArgs("key_id must be 8-16 hex characters")
	case errors.Is(err, openpgp.ErrInvalidNonce):
		return openpgpInvalidArgs("private_key_nonce_b64 must decode to exactly 12 bytes")
	case errors.Is(err, openpgp.ErrInvalidPubkey):
		return openpgpInvalidArgs("pubkey_armored must be 64..65536 bytes")
	case errors.Is(err, openpgp.ErrInvalidCiphertext):
		return openpgpInvalidArgs("private_key_ciphertext must be 64..524288 bytes")
	case errors.Is(err, openpgp.ErrInvalidKDFName):
		return openpgpInvalidArgs("kdf_name must be 'argon2id'")
	case errors.Is(err, openpgp.ErrInvalidKDFParams):
		return openpgpInvalidArgs("kdf_params violate Argon2id minimum parameters (salt_b64url + memory_kib>=65536 + iterations>=3 + parallelism>=1 + version=19)")
	case errors.Is(err, openpgp.ErrAlreadyExists):
		return openpgpInvalidArgs("a key with this fingerprint is already on file")
	}
	return internalProblem("Openpgp/key/upload failed")
}

// openpgpRingImportProblem maps service-level Ring import errors to
// typed problems.
func openpgpRingImportProblem(err error) *wmhttp.Problem {
	switch {
	case errors.Is(err, openpgp.ErrInvalidEmail):
		return openpgpInvalidArgs("recipient_email must be a valid mailbox address")
	case errors.Is(err, openpgp.ErrInvalidFingerprint):
		return openpgpInvalidArgs("fingerprint_hex must be 40-64 lowercase hex characters")
	case errors.Is(err, openpgp.ErrInvalidKeyID):
		return openpgpInvalidArgs("key_id must be 8-16 hex characters")
	case errors.Is(err, openpgp.ErrInvalidPubkey):
		return openpgpInvalidArgs("pubkey_armored must be 64..65536 bytes")
	case errors.Is(err, openpgp.ErrInvalidTrustState):
		return openpgpInvalidArgs("trust_state must be 'trusted', 'untrusted', or 'revoked'")
	case errors.Is(err, openpgp.ErrAlreadyExists):
		return openpgpInvalidArgs("a ring entry with this fingerprint is already on file for this recipient")
	}
	return internalProblem("Openpgp/ring/import failed")
}

func openpgpDeleteProblem(kind string, id uuid.UUID, err error) *wmhttp.Problem {
	switch {
	case errors.Is(err, openpgp.ErrNotFound):
		return &wmhttp.Problem{
			Type:   wmhttp.ProblemInvalidArgs,
			Title:  "Openpgp/" + kind + " not found",
			Status: 404,
			Detail: id.String(),
		}
	case errors.Is(err, openpgp.ErrInvalidAccountID):
		return openpgpInvalidArgs("account id is invalid")
	case errors.Is(err, openpgp.ErrInvalidKeyRowID):
		return openpgpInvalidArgs("id must be a valid UUID")
	default:
		return internalProblem("Openpgp/" + kind + "/delete failed")
	}
}
