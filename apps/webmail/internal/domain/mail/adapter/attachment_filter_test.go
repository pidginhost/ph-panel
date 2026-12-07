package adapter

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// fakeAttachmentFetcher is a tiny stand-in for the real mail client.
// It only knows how to map (folder, uid) -> *mailclient.Message so
// the attachment-filter tests do not pull in the full fake IMAP rig
// that lives in adapter_test.go.
type fakeAttachmentFetcher struct {
	byUID    map[uint32]*mailclient.Message
	errByUID map[uint32]error
	calls    int
}

func (f *fakeAttachmentFetcher) FetchMessage(ctx context.Context, folder string, uid uint32, markSeen bool) (*mailclient.Message, error) {
	f.calls++
	if markSeen {
		return nil, errors.New("test: search must not mark messages seen")
	}
	if err, ok := f.errByUID[uid]; ok {
		return nil, err
	}
	msg, ok := f.byUID[uid]
	if !ok {
		return nil, errors.New("test: no fixture for uid")
	}
	return msg, nil
}

func TestApplyAttachmentFilter_KeepsOnlyMatchingTrue(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{
		byUID: map[uint32]*mailclient.Message{
			10: {Attachments: []mailclient.Attachment{{Filename: "x.pdf"}}},
			11: {Attachments: nil},
			12: {Attachments: []mailclient.Attachment{{Filename: "y.pdf"}, {Filename: "z.pdf"}}},
		},
	}
	got, err := applyAttachmentFilter(context.Background(), fetcher, "INBOX", []uint32{10, 11, 12}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []uint32{10, 12}; !reflect.DeepEqual(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestApplyAttachmentFilter_KeepsOnlyMatchingFalse(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{
		byUID: map[uint32]*mailclient.Message{
			10: {Attachments: []mailclient.Attachment{{Filename: "x.pdf"}}},
			11: {Attachments: nil},
			12: {Attachments: []mailclient.Attachment{}},
		},
	}
	got, err := applyAttachmentFilter(context.Background(), fetcher, "INBOX", []uint32{10, 11, 12}, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []uint32{11, 12}; !reflect.DeepEqual(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestApplyAttachmentFilter_PreservesOrder(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{
		byUID: map[uint32]*mailclient.Message{
			100: {Attachments: []mailclient.Attachment{{Filename: "a"}}},
			50:  {Attachments: []mailclient.Attachment{{Filename: "b"}}},
			200: {Attachments: []mailclient.Attachment{{Filename: "c"}}},
			75:  {Attachments: nil},
		},
	}
	got, err := applyAttachmentFilter(context.Background(), fetcher, "INBOX", []uint32{100, 50, 200, 75}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []uint32{100, 50, 200}; !reflect.DeepEqual(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}

func TestApplyAttachmentFilter_BubblesFetchError(t *testing.T) {
	want := errors.New("imap upstream blew up")
	fetcher := &fakeAttachmentFetcher{
		byUID: map[uint32]*mailclient.Message{
			10: {Attachments: nil},
		},
		errByUID: map[uint32]error{
			11: want,
		},
	}
	_, err := applyAttachmentFilter(context.Background(), fetcher, "INBOX", []uint32{10, 11, 12}, true)
	if err == nil {
		t.Fatal("expected fetch error to bubble")
	}
	if !errors.Is(err, want) {
		t.Fatalf("expected wrapped fetch error, got %v", err)
	}
	// The filter must stop on the first failure rather than keep
	// fetching past a broken UID; otherwise a hostile IMAP server
	// could time-amplify the request.
	if fetcher.calls != 2 {
		t.Fatalf("expected 2 fetch calls (uid 10, uid 11), got %d", fetcher.calls)
	}
}

func TestApplyAttachmentFilter_HonorsContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before any fetch
	fetcher := &fakeAttachmentFetcher{
		byUID: map[uint32]*mailclient.Message{1: {}},
	}
	_, err := applyAttachmentFilter(ctx, fetcher, "INBOX", []uint32{1, 2, 3}, true)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if fetcher.calls != 0 {
		t.Fatalf("expected no fetches when context already cancelled, got %d", fetcher.calls)
	}
}

func TestApplyAttachmentFilter_EmptyUIDsReturnsEmpty(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{}
	got, err := applyAttachmentFilter(context.Background(), fetcher, "INBOX", nil, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("want empty, got %v", got)
	}
	if fetcher.calls != 0 {
		t.Fatalf("expected no fetches on empty input, got %d", fetcher.calls)
	}
}

func TestApplyAttachmentFilter_NilFetcherErrors(t *testing.T) {
	_, err := applyAttachmentFilter(context.Background(), nil, "INBOX", []uint32{1}, true)
	if err == nil {
		t.Fatal("expected error on nil fetcher")
	}
}

func TestApplyAttachmentFilter_TolerantOfNilMessage(t *testing.T) {
	// Defensive: if a future fake (or buggy adapter) returns
	// (nil, nil), the filter must treat that as "no attachment"
	// rather than panic on a nil pointer.
	fetcher := &fakeAttachmentFetcher{
		byUID: map[uint32]*mailclient.Message{
			10: nil,
			11: {Attachments: []mailclient.Attachment{{Filename: "a"}}},
		},
	}
	got, err := applyAttachmentFilter(context.Background(), fetcher, "INBOX", []uint32{10, 11}, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []uint32{11}; !reflect.DeepEqual(got, want) {
		t.Fatalf("want %v, got %v", want, got)
	}
}
