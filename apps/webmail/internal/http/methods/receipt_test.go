package methods

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/receipts"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
)

type fakeReceiptLister struct {
	mu          sync.Mutex
	rows        []receipts.MessageReceipt
	err         error
	lastAccount uuid.UUID
}

func (f *fakeReceiptLister) ListReceipts(_ context.Context, accountID uuid.UUID) ([]receipts.MessageReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAccount = accountID
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func TestReceiptListReturnsRowsForAccount(t *testing.T) {
	acct := uuid.New()
	svc := &fakeReceiptLister{rows: []receipts.MessageReceipt{
		{ID: uuid.New(), OriginatingMessageID: "<a@x>", ReportingFrom: "alice@x", ReceiptStatus: receipts.StatusDisplayed, Matched: true},
	}}
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: acct})

	out, err := ReceiptList(svc)(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("ReceiptList: %v", err)
	}
	got := out.(ReceiptListOut)
	if len(got.List) != 1 || got.List[0].ReportingFrom != "alice@x" {
		t.Fatalf("unexpected list: %+v", got.List)
	}
	if svc.lastAccount != acct {
		t.Fatalf("account not forwarded: got %s want %s", svc.lastAccount, acct)
	}
}

func TestReceiptListEmptyIsNeverNil(t *testing.T) {
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: uuid.New()})
	out, err := ReceiptList(&fakeReceiptLister{})(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("ReceiptList: %v", err)
	}
	if out.(ReceiptListOut).List == nil {
		t.Fatal("List must be an empty slice, never nil")
	}
}

func TestReceiptListRejectsMissingSession(t *testing.T) {
	if _, err := ReceiptList(&fakeReceiptLister{})(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error for missing session")
	}
}

func TestReceiptListSurfacesListError(t *testing.T) {
	ctx := contextWithSession(t, session.Session{ID: uuid.New(), EmailAccountID: uuid.New()})
	_, err := ReceiptList(&fakeReceiptLister{err: errors.New("db down")})(ctx, json.RawMessage(`{}`))
	if err == nil {
		t.Fatal("expected error when ListReceipts fails")
	}
}

var _ ReceiptLister = (*receipts.Repo)(nil)
