package adapter

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/identity"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/receipts"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

type fakeReceiptRecorder struct {
	mu      sync.Mutex
	created []receipts.ReceiptRequest
	err     error
}

func (f *fakeReceiptRecorder) RequestCreate(_ context.Context, in receipts.ReceiptRequest) (receipts.ReceiptRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, in)
	if f.err != nil {
		return receipts.ReceiptRequest{}, f.err
	}
	return in, nil
}

func TestSenderRequestReceiptStampsHeaderAndRecordsRequest(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{
		ID:        uuid.New(),
		FromEmail: "sender@example.test",
	}}
	rec := &fakeReceiptRecorder{}

	s := newSenderWithClient(mc, slugs, ids)
	s.receipts = rec

	account := uuid.New()
	if _, _, err := s.Send(context.Background(), account, ids.row.ID, methods.SendMessage{
		To:             []string{"to@x"},
		Cc:             []string{"cc@x"},
		Subject:        "hi",
		BodyText:       "body",
		RequestReceipt: true,
	}); err != nil {
		t.Fatal(err)
	}

	if len(mc.sentInvocations) != 1 {
		t.Fatalf("sent=%d", len(mc.sentInvocations))
	}
	opts := mc.sentInvocations[0]
	if !opts.RequestReceipt {
		t.Fatal("RequestReceipt did not propagate to SendOptions")
	}
	if opts.MessageID == "" {
		t.Fatal("expected a stamped Message-ID for receipt correlation")
	}
	if opts.ReceiptTo != "sender@example.test" {
		t.Fatalf("ReceiptTo=%q want sender@example.test", opts.ReceiptTo)
	}
	if len(rec.created) != 1 {
		t.Fatalf("recorded=%d", len(rec.created))
	}
	got := rec.created[0]
	if got.EmailAccountID != account {
		t.Fatalf("account=%s want %s", got.EmailAccountID, account)
	}
	if got.OriginatingMessageID != opts.MessageID {
		t.Fatalf("recorded id %q != stamped %q", got.OriginatingMessageID, opts.MessageID)
	}
	if len(got.RequestedTo) != 2 {
		t.Fatalf("RequestedTo=%v", got.RequestedTo)
	}
}

func TestSenderNoReceiptByDefault(t *testing.T) {
	mc := newFakeMailClient()
	mc.folders = []mailclient.Folder{{Name: "Sent", SpecialUse: "sent", Messages: 0}}
	mc.specialSent = "Sent"
	mc.uidValidityByName["Sent"] = 7
	slugs := buildSlugMap(t, "Sent")
	ids := &fakeIdentityRepo{row: identity.Identity{ID: uuid.New()}}
	rec := &fakeReceiptRecorder{}

	s := newSenderWithClient(mc, slugs, ids)
	s.receipts = rec

	if _, _, err := s.Send(context.Background(), uuid.New(), ids.row.ID, methods.SendMessage{
		To:       []string{"to@x"},
		Subject:  "hi",
		BodyText: "body",
	}); err != nil {
		t.Fatal(err)
	}
	if mc.sentInvocations[0].RequestReceipt {
		t.Fatal("RequestReceipt should be false by default")
	}
	if len(rec.created) != 0 {
		t.Fatalf("did not expect a recorded request, got %d", len(rec.created))
	}
}
