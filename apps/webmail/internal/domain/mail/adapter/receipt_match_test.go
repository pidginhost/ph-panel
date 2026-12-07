package adapter

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/receipts"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

type fakeReceiptMatcher struct {
	mu      sync.Mutex
	calls   int
	gotRaw  []byte
	gotAcct uuid.UUID
	err     error
}

func (f *fakeReceiptMatcher) Match(_ context.Context, accountID uuid.UUID, raw []byte) (receipts.MessageReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.gotRaw = append([]byte(nil), raw...)
	f.gotAcct = accountID
	if f.err != nil {
		return receipts.MessageReceipt{}, f.err
	}
	return receipts.MessageReceipt{}, nil
}

func TestFetcherRunsReceiptMatcherWithRaw(t *testing.T) {
	mc := newFakeMailClient()
	mc.uidValidityByName["INBOX"] = 11
	mc.messagesByName["INBOX"] = []mailclient.MessageSummary{{UID: 1}}
	mc.messageByUID = map[uint32]*mailclient.Message{
		1: {UID: 1, Raw: []byte("RAW MDN BYTES")},
	}
	slugs := buildSlugMap(t, "INBOX")
	matcher := &fakeReceiptMatcher{}
	f := newFetcherWithClient(mc, slugs)
	f.receiptMatcher = matcher

	account := uuid.New()
	if _, err := f.FetchMessage(context.Background(), account, slugFor("INBOX"), 1, 11, nil); err != nil {
		t.Fatal(err)
	}
	if matcher.calls != 1 {
		t.Fatalf("matcher calls=%d, want 1", matcher.calls)
	}
	if string(matcher.gotRaw) != "RAW MDN BYTES" {
		t.Fatalf("matcher raw=%q", matcher.gotRaw)
	}
	if matcher.gotAcct != account {
		t.Fatalf("matcher account=%s want %s", matcher.gotAcct, account)
	}
}

func TestFetcherSwallowsReceiptMatcherNonMDN(t *testing.T) {
	mc := newFakeMailClient()
	mc.uidValidityByName["INBOX"] = 11
	mc.messagesByName["INBOX"] = []mailclient.MessageSummary{{UID: 1}}
	mc.messageByUID = map[uint32]*mailclient.Message{
		1: {UID: 1, Raw: []byte("ordinary mail")},
	}
	slugs := buildSlugMap(t, "INBOX")
	matcher := &fakeReceiptMatcher{err: receipts.ErrNotMDN}
	f := newFetcherWithClient(mc, slugs)
	f.receiptMatcher = matcher

	out, err := f.FetchMessage(context.Background(), uuid.New(), slugFor("INBOX"), 1, 11, nil)
	if err != nil {
		t.Fatalf("ErrNotMDN must not surface: %v", err)
	}
	if out == nil {
		t.Fatal("message should still render")
	}
}

func TestWithReceiptMatcherWiresOption(t *testing.T) {
	matcher := &fakeReceiptMatcher{}
	f := NewFetcher(nil, WithReceiptMatcher(matcher))
	if f.receiptMatcher == nil {
		t.Fatal("WithReceiptMatcher did not set the matcher")
	}
}

// production *receipts.Matcher satisfies the narrow interface.
var _ ReceiptMatcher = (*receipts.Matcher)(nil)

var _ = errors.Is
