package methods

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/openpgp"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

type fakeOpenpgpSvc struct {
	uploadKey   openpgp.Key
	uploadErr   error
	listKeys    []openpgp.Key
	listErr     error
	deleteErr   error
	ringEntry   openpgp.RingEntry
	ringErr     error
	ringList    []openpgp.RingEntry
	ringListErr error
	ringDeleteE error
}

func (f *fakeOpenpgpSvc) KeyUpload(context.Context, openpgp.KeyUploadInput) (openpgp.Key, error) {
	return f.uploadKey, f.uploadErr
}
func (f *fakeOpenpgpSvc) KeyList(context.Context, uuid.UUID) ([]openpgp.Key, error) {
	return f.listKeys, f.listErr
}
func (f *fakeOpenpgpSvc) KeyDelete(context.Context, uuid.UUID, uuid.UUID) error {
	return f.deleteErr
}
func (f *fakeOpenpgpSvc) RingImport(context.Context, openpgp.RingImportInput) (openpgp.RingEntry, error) {
	return f.ringEntry, f.ringErr
}
func (f *fakeOpenpgpSvc) RingList(context.Context, uuid.UUID) ([]openpgp.RingEntry, error) {
	return f.ringList, f.ringListErr
}
func (f *fakeOpenpgpSvc) RingDelete(context.Context, uuid.UUID, uuid.UUID) error {
	return f.ringDeleteE
}

func TestOpenpgpKeyUploadUnauthenticated(t *testing.T) {
	h := OpenpgpKeyUpload(&fakeOpenpgpSvc{})
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if p, ok := err.(*wmhttp.Problem); !ok || p.Status != 401 {
		t.Fatalf("want 401, got %v", err)
	}
}

func TestOpenpgpKeyUploadBadBase64(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	h := OpenpgpKeyUpload(&fakeOpenpgpSvc{})
	body := `{"private_key_ciphertext_b64":"!!!","private_key_nonce_b64":"AA=="}`
	_, err := h(ctx, json.RawMessage(body))
	if p, ok := err.(*wmhttp.Problem); !ok || p.Status != 400 {
		t.Fatalf("want 400, got %v", err)
	}
}

func TestOpenpgpKeyUploadMapsServiceErrors(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	cases := []struct {
		err     error
		wantDet string
	}{
		{openpgp.ErrInvalidFingerprint, "fingerprint_hex"},
		{openpgp.ErrInvalidKeyID, "key_id"},
		{openpgp.ErrInvalidNonce, "private_key_nonce_b64"},
		{openpgp.ErrInvalidPubkey, "pubkey_armored"},
		{openpgp.ErrInvalidCiphertext, "private_key_ciphertext"},
		{openpgp.ErrInvalidKDFName, "kdf_name"},
		{openpgp.ErrInvalidKDFParams, "kdf_params"},
		{openpgp.ErrAlreadyExists, "already on file"},
	}
	for _, tc := range cases {
		t.Run(tc.err.Error(), func(t *testing.T) {
			h := OpenpgpKeyUpload(&fakeOpenpgpSvc{uploadErr: tc.err})
			body := `{"private_key_ciphertext_b64":"` + base64.StdEncoding.EncodeToString([]byte("x")) +
				`","private_key_nonce_b64":"` + base64.StdEncoding.EncodeToString([]byte("y")) + `"}`
			_, err := h(ctx, json.RawMessage(body))
			p, ok := err.(*wmhttp.Problem)
			if !ok || p.Status != 400 {
				t.Fatalf("want 400, got %v", err)
			}
			if !strings.Contains(p.Detail, tc.wantDet) {
				t.Fatalf("detail %q does not contain %q", p.Detail, tc.wantDet)
			}
		})
	}
}

func TestOpenpgpKeyUploadSuccessRedactsBytes(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	now := openpgp.Key{
		ID:                   uuid.New(),
		EmailAccountID:       accountID,
		KeyID:                "ABCD1234",
		FingerprintHex:       strings.Repeat("a", 40),
		PubkeyArmored:        strings.Repeat("X", 100),
		PrivateKeyCiphertext: []byte{0x01, 0x02},
		PrivateKeyNonce:      []byte{0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b},
		KDFName:              "argon2id",
		KDFParams:            map[string]any{"salt_b64url": "abc"},
	}
	h := OpenpgpKeyUpload(&fakeOpenpgpSvc{uploadKey: now})
	body := `{"private_key_ciphertext_b64":"` + base64.StdEncoding.EncodeToString([]byte("x")) +
		`","private_key_nonce_b64":"` + base64.StdEncoding.EncodeToString([]byte("y")) + `"}`
	out, err := h(ctx, json.RawMessage(body))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got, ok := out.(OpenpgpKeyUploadOut)
	if !ok {
		t.Fatalf("want OpenpgpKeyUploadOut, got %T", out)
	}
	if got.Key.PrivateKeyCiphertext == "" {
		t.Fatal("ciphertext should be base64-encoded, not empty")
	}
	if _, derr := base64.StdEncoding.DecodeString(got.Key.PrivateKeyCiphertext); derr != nil {
		t.Fatalf("ciphertext not valid base64: %v", derr)
	}
	if _, derr := base64.StdEncoding.DecodeString(got.Key.PrivateKeyNonce); derr != nil {
		t.Fatalf("nonce not valid base64: %v", derr)
	}
}

func TestOpenpgpKeyDeleteNotFound(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	h := OpenpgpKeyDelete(&fakeOpenpgpSvc{deleteErr: openpgp.ErrNotFound})
	body := `{"id":"` + uuid.New().String() + `"}`
	_, err := h(ctx, json.RawMessage(body))
	p, ok := err.(*wmhttp.Problem)
	if !ok || p.Status != 404 {
		t.Fatalf("want 404, got %v", err)
	}
}

func TestOpenpgpKeyDeleteMapsInvalidSentinels(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	cases := []error{openpgp.ErrInvalidAccountID, openpgp.ErrInvalidKeyRowID}
	for _, tc := range cases {
		t.Run(tc.Error(), func(t *testing.T) {
			h := OpenpgpKeyDelete(&fakeOpenpgpSvc{deleteErr: tc})
			body := `{"id":"` + uuid.New().String() + `"}`
			_, err := h(ctx, json.RawMessage(body))
			if p, ok := err.(*wmhttp.Problem); !ok || p.Status != 400 {
				t.Fatalf("want 400, got %v", err)
			}
		})
	}
}

func TestOpenpgpKeyDeleteBadID(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	h := OpenpgpKeyDelete(&fakeOpenpgpSvc{})
	_, err := h(ctx, json.RawMessage(`{"id":"not-a-uuid"}`))
	if p, ok := err.(*wmhttp.Problem); !ok || p.Status != 400 {
		t.Fatalf("want 400, got %v", err)
	}
}

func TestOpenpgpRingDeleteMapsServiceErrors(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	cases := []struct {
		name   string
		err    error
		status int
	}{
		{name: "not found", err: openpgp.ErrNotFound, status: 404},
		{name: "bad account", err: openpgp.ErrInvalidAccountID, status: 400},
		{name: "bad row", err: openpgp.ErrInvalidKeyRowID, status: 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := OpenpgpRingDelete(&fakeOpenpgpSvc{ringDeleteE: tc.err})
			body := `{"id":"` + uuid.New().String() + `"}`
			_, err := h(ctx, json.RawMessage(body))
			if p, ok := err.(*wmhttp.Problem); !ok || p.Status != tc.status {
				t.Fatalf("want %d, got %v", tc.status, err)
			}
		})
	}
}

func TestOpenpgpRingImportMapsServiceErrors(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	cases := []struct {
		err     error
		wantDet string
	}{
		{openpgp.ErrInvalidEmail, "recipient_email"},
		{openpgp.ErrInvalidFingerprint, "fingerprint_hex"},
		{openpgp.ErrInvalidKeyID, "key_id"},
		{openpgp.ErrInvalidPubkey, "pubkey_armored"},
		{openpgp.ErrInvalidTrustState, "trust_state"},
		{openpgp.ErrAlreadyExists, "already on file"},
	}
	for _, tc := range cases {
		t.Run(tc.err.Error(), func(t *testing.T) {
			h := OpenpgpRingImport(&fakeOpenpgpSvc{ringErr: tc.err})
			_, err := h(ctx, json.RawMessage(`{"recipient_email":"a@b.test"}`))
			p, ok := err.(*wmhttp.Problem)
			if !ok || p.Status != 400 {
				t.Fatalf("want 400, got %v", err)
			}
			if !strings.Contains(p.Detail, tc.wantDet) {
				t.Fatalf("detail %q does not contain %q", p.Detail, tc.wantDet)
			}
		})
	}
}

func TestOpenpgpListWrapsToWire(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	h := OpenpgpKeyList(&fakeOpenpgpSvc{listKeys: []openpgp.Key{
		{ID: uuid.New(), EmailAccountID: accountID, KeyID: "AAAA1111", FingerprintHex: strings.Repeat("a", 40), KDFName: "argon2id", KDFParams: map[string]any{}, PrivateKeyCiphertext: []byte("c"), PrivateKeyNonce: []byte("n")},
	}})
	out, err := h(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got, ok := out.(OpenpgpKeyListOut)
	if !ok || len(got.Keys) != 1 {
		t.Fatalf("want 1 key, got %+v", got)
	}
	if got.Keys[0].PrivateKeyCiphertext == "" {
		t.Fatal("ciphertext should be base64-encoded")
	}
}

func TestOpenpgpListUnderlyingErrIsInternal(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	h := OpenpgpKeyList(&fakeOpenpgpSvc{listErr: errors.New("boom")})
	_, err := h(ctx, json.RawMessage(`{}`))
	if p, ok := err.(*wmhttp.Problem); !ok || p.Status != 500 {
		t.Fatalf("want 500, got %v", err)
	}
}
