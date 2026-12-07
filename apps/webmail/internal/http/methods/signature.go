// Signature/get RPC handler.
//
// Phase 7-C4. The SPA reads webmail_signature_record rows to render
// the per-message S/MIME badge. The handler returns a strict subset
// of the row (no raw fingerprint bytes, no signature_sha256 bytes)
// so the wire shape stays small and stable; the caller renders
// status + signer_email + verified_at.

package methods

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/smime"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

// SignatureLookupService is the narrow surface this handler consumes.
type SignatureLookupService interface {
	Lookup(ctx context.Context, accountID uuid.UUID, mailbox string, uidvalidity, uid uint32) (smime.SignatureRecord, bool, error)
}

// SignatureGetIn locates one signature_record by mailbox + UID. The
// (mailbox, uidvalidity, uid) tuple is the same key the IMAP fetch
// path uses, so the SPA can pass through what it already has on the
// message view.
type SignatureGetIn struct {
	Mailbox     string `json:"mailbox"`
	UIDValidity uint32 `json:"uidvalidity"`
	UID         uint32 `json:"uid"`
}

// SignatureRecordWire is the SPA-facing shape. SignatureSHA256 +
// SignerFingerprintSHA256 are hex-encoded; raw bytes never reach the
// browser.
type SignatureRecordWire struct {
	ID                         uuid.UUID `json:"id"`
	Mailbox                    string    `json:"mailbox"`
	UIDValidity                uint32    `json:"uidvalidity"`
	UID                        uint32    `json:"uid"`
	RFC5322MessageID           string    `json:"rfc5322_message_id,omitempty"`
	SignerEmail                string    `json:"signer_email,omitempty"`
	SignerSubject              string    `json:"signer_subject,omitempty"`
	Issuer                     string    `json:"issuer,omitempty"`
	SignerFingerprintSHA256Hex string    `json:"signer_fingerprint_sha256_hex,omitempty"`
	SignatureSHA256Hex         string    `json:"signature_sha256_hex"`
	Status                     string    `json:"status"`
	ReasonCode                 string    `json:"reason_code"`
	VerifiedAt                 time.Time `json:"verified_at"`
}

// SignatureGetOut returns the record (if found) plus a present flag
// so the SPA can branch on "no record" vs "record with status=invalid".
type SignatureGetOut struct {
	Found  bool                 `json:"found"`
	Record *SignatureRecordWire `json:"record,omitempty"`
}

// SignatureGet registers Signature/get. Missing or zero-valued UIDs
// are an invalidArgs failure; a real "no record" outcome returns
// {found: false}.
func SignatureGet(svc SignatureLookupService) wmhttp.Handler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		s, ok := SessionFromContext(ctx)
		if !ok {
			return nil, notAuthenticatedProblem()
		}
		if s.EmailAccountID == uuid.Nil {
			return nil, internalProblem("session has no account id")
		}
		if svc == nil {
			return nil, internalProblem("Signature/get is not wired")
		}
		var in SignatureGetIn
		if len(raw) > 0 && !looksLikeEmptyObject(raw) {
			if err := json.Unmarshal(raw, &in); err != nil {
				return nil, smimeInvalidArgs("Signature/get: invalid JSON payload")
			}
		}
		mailbox := strings.TrimSpace(in.Mailbox)
		if mailbox == "" {
			return nil, smimeInvalidArgs("mailbox is required")
		}
		if in.UIDValidity == 0 {
			return nil, smimeInvalidArgs("uidvalidity must be non-zero")
		}
		if in.UID == 0 {
			return nil, smimeInvalidArgs("uid must be non-zero")
		}
		rec, found, err := svc.Lookup(ctx, s.EmailAccountID, mailbox, in.UIDValidity, in.UID)
		if err != nil {
			return nil, internalProblem("Signature/get failed: " + strconv.Itoa(int(in.UID)))
		}
		if !found {
			return SignatureGetOut{Found: false}, nil
		}
		wire := signatureRecordToWire(rec)
		return SignatureGetOut{Found: true, Record: &wire}, nil
	}
}

func signatureRecordToWire(in smime.SignatureRecord) SignatureRecordWire {
	out := SignatureRecordWire{
		ID:                 in.ID,
		Mailbox:            in.Mailbox,
		UIDValidity:        in.UIDValidity,
		UID:                in.UID,
		RFC5322MessageID:   in.RFC5322MessageID,
		SignerEmail:        in.SignerEmail,
		SignerSubject:      in.SignerSubject,
		Issuer:             in.Issuer,
		SignatureSHA256Hex: hex.EncodeToString(in.SignatureSHA256),
		Status:             string(in.Status),
		ReasonCode:         in.ReasonCode,
		VerifiedAt:         in.VerifiedAt,
	}
	if len(in.SignerFingerprintSHA256) > 0 {
		out.SignerFingerprintSHA256Hex = hex.EncodeToString(in.SignerFingerprintSHA256)
	}
	return out
}
