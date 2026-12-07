package methods

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/smime"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
)

type fakeSignatureSvc struct {
	rec   smime.SignatureRecord
	found bool
	err   error
}

func (f fakeSignatureSvc) Lookup(_ context.Context, _ uuid.UUID, _ string, _ uint32, _ uint32) (smime.SignatureRecord, bool, error) {
	return f.rec, f.found, f.err
}

func TestSignatureGetUnauthenticated(t *testing.T) {
	h := SignatureGet(fakeSignatureSvc{})
	_, err := h(context.Background(), json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected unauthenticated problem")
	}
	if p, ok := err.(*wmhttp.Problem); !ok || p.Status != 401 {
		t.Fatalf("want 401, got %v", err)
	}
}

func TestSignatureGetInvalidArgs(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	cases := []struct {
		name string
		body string
	}{
		{"missing mailbox", `{"uidvalidity": 1, "uid": 2}`},
		{"zero uidvalidity", `{"mailbox": "INBOX", "uid": 2}`},
		{"zero uid", `{"mailbox": "INBOX", "uidvalidity": 1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := SignatureGet(fakeSignatureSvc{})
			_, err := h(ctx, json.RawMessage(tc.body))
			if err == nil {
				t.Fatal("expected invalid args")
			}
			p, ok := err.(*wmhttp.Problem)
			if !ok || p.Status != 400 {
				t.Fatalf("want 400, got %v", err)
			}
		})
	}
}

func TestSignatureGetNotFound(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	h := SignatureGet(fakeSignatureSvc{found: false})
	out, err := h(ctx, json.RawMessage(`{"mailbox":"INBOX","uidvalidity":1,"uid":2}`))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got, ok := out.(SignatureGetOut)
	if !ok {
		t.Fatalf("want SignatureGetOut, got %T", out)
	}
	if got.Found || got.Record != nil {
		t.Fatalf("want not-found, got %+v", got)
	}
}

func TestSignatureGetFoundRedactsBytes(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	rec := smime.SignatureRecord{
		ID:                      uuid.New(),
		EmailAccountID:          accountID,
		Mailbox:                 "INBOX",
		UIDValidity:             10,
		UID:                     42,
		RFC5322MessageID:        "abc@example",
		SignerEmail:             "alice@example",
		SignerFingerprintSHA256: []byte{0x01, 0x02, 0x03, 0x04},
		SignatureSHA256:         []byte{0x10, 0x20, 0x30, 0x40},
		Status:                  smime.StatusValid,
		ReasonCode:              "ok",
		VerifiedAt:              time.Now().UTC(),
	}
	h := SignatureGet(fakeSignatureSvc{rec: rec, found: true})
	out, err := h(ctx, json.RawMessage(`{"mailbox":"INBOX","uidvalidity":10,"uid":42}`))
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got, ok := out.(SignatureGetOut)
	if !ok || !got.Found || got.Record == nil {
		t.Fatalf("want found record, got %+v", got)
	}
	if got.Record.SignerFingerprintSHA256Hex != hex.EncodeToString(rec.SignerFingerprintSHA256) {
		t.Fatalf("fingerprint not hex-encoded: %q", got.Record.SignerFingerprintSHA256Hex)
	}
	if got.Record.SignatureSHA256Hex != hex.EncodeToString(rec.SignatureSHA256) {
		t.Fatalf("signature hash not hex-encoded: %q", got.Record.SignatureSHA256Hex)
	}
	if got.Record.Status != string(smime.StatusValid) {
		t.Fatalf("status mismatch: %q", got.Record.Status)
	}
}

func TestSignatureGetSvcError(t *testing.T) {
	accountID := uuid.New()
	ctx := contextWithSession(t, session.Session{EmailAccountID: accountID})
	h := SignatureGet(fakeSignatureSvc{err: errors.New("boom")})
	_, err := h(ctx, json.RawMessage(`{"mailbox":"INBOX","uidvalidity":1,"uid":2}`))
	if err == nil {
		t.Fatal("expected error")
	}
	if p, ok := err.(*wmhttp.Problem); !ok || p.Status != 500 {
		t.Fatalf("want 500, got %v", err)
	}
}
