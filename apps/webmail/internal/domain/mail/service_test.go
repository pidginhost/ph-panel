package mail

import (
	"context"
	"testing"
	"time"
	_ "unsafe"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

//go:linkname parseMailclientReferencesHeader github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient.parseReferencesHeader
func parseMailclientReferencesHeader([]byte) []string

//go:linkname extractMailclientMessageID github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient.extractMessageID
func extractMailclientMessageID([]byte) string

type fakeMailClient struct {
	deleteCalled      bool
	deleteUID         uint32
	deleteUIDValidity uint32
	headers           []mailclient.ThreadingHeader
}

func (f *fakeMailClient) FetchHeadersForThreading(context.Context, string, uint32, uint32) ([]mailclient.ThreadingHeader, error) {
	return f.headers, nil
}

func (f *fakeMailClient) AppendDraft(context.Context, []byte) (uint32, uint32, error) {
	return 0, 0, nil
}

func (f *fakeMailClient) DeleteDraftUID(_ context.Context, uid, expectedUIDValidity uint32) error {
	f.deleteCalled = true
	f.deleteUID = uid
	f.deleteUIDValidity = expectedUIDValidity
	return nil
}

func (f *fakeMailClient) CurrentFolder() (string, uint32, bool) {
	return "", 0, false
}

// TestNewHeaderMapping verifies the field-by-field translation done
// by NewHeader. No IMAP server is needed -- this is a pure mapping
// test guarding against silent rename / reorder.
func TestNewHeaderMapping(t *testing.T) {
	h := NewHeader(42, "<id@x>", "<parent@x>", []string{"<a@x>", "<b@x>"}, "Re: hello", "", "from@x")
	if h.UID != 42 {
		t.Fatalf("UID: got %d, want 42", h.UID)
	}
	if h.MessageID != "<id@x>" {
		t.Fatalf("MessageID: got %q", h.MessageID)
	}
	if h.InReplyTo != "<parent@x>" {
		t.Fatalf("InReplyTo: got %q", h.InReplyTo)
	}
	if len(h.References) != 2 || h.References[0] != "<a@x>" || h.References[1] != "<b@x>" {
		t.Fatalf("References: got %+v", h.References)
	}
	if h.Subject != "Re: hello" {
		t.Fatalf("Subject: got %q", h.Subject)
	}
	if h.From != "from@x" {
		t.Fatalf("From: got %q", h.From)
	}
	if !h.Date.IsZero() {
		t.Fatalf("Date: expected zero for empty input, got %v", h.Date)
	}
}

// TestNewHeaderParsesRFC1123Z confirms the date path: a well-formed
// RFC 1123Z string lands in Date; the rest is unchanged.
func TestNewHeaderParsesRFC1123Z(t *testing.T) {
	const ds = "Mon, 02 Jan 2026 15:04:05 +0000"
	h := NewHeader(1, "<id@x>", "", nil, "s", ds, "f@x")
	want, err := time.Parse(time.RFC1123Z, ds)
	if err != nil {
		t.Fatalf("control parse: %v", err)
	}
	if !h.Date.Equal(want) {
		t.Fatalf("Date: got %v, want %v", h.Date, want)
	}
}

// TestNewHeaderBadDateDegradesToZero confirms that an unparseable
// date does not error and instead degrades to the zero time -- date
// is a tie-breaker for threading, not a join key.
func TestNewHeaderBadDateDegradesToZero(t *testing.T) {
	h := NewHeader(1, "<id@x>", "", nil, "s", "not a date", "f@x")
	if !h.Date.IsZero() {
		t.Fatalf("Date: expected zero for bad input, got %v", h.Date)
	}
	if h.MessageID != "<id@x>" {
		t.Fatalf("MessageID corrupted: %q", h.MessageID)
	}
}

func TestHeaderFromClientMapsEveryField(t *testing.T) {
	now := time.Date(2026, 5, 22, 10, 30, 0, 0, time.UTC)
	h := headerFromClient(mailclient.ThreadingHeader{
		UID:        12,
		MessageID:  "<msg@x>",
		InReplyTo:  "<parent@x>",
		References: []string{"<a@x>", "<b@x>"},
		Subject:    "hello",
		Date:       now,
		From:       "Sender <sender@example.com>",
	})
	if h.UID != 12 || h.MessageID != "<msg@x>" || h.InReplyTo != "<parent@x>" {
		t.Fatalf("identity fields: %+v", h)
	}
	if len(h.References) != 2 || h.References[0] != "<a@x>" || h.References[1] != "<b@x>" {
		t.Fatalf("references: %+v", h.References)
	}
	if h.Subject != "hello" || !h.Date.Equal(now) || h.From != "Sender <sender@example.com>" {
		t.Fatalf("display fields: %+v", h)
	}
}

func TestFetchHeadersForThreadingUsesConsistentMessageIDForm(t *testing.T) {
	raw := mailclient.ThreadingHeader{
		UID:        42,
		MessageID:  extractMailclientMessageID([]byte("Message-ID: c@x\r\n\r\nbody")),
		References: parseMailclientReferencesHeader([]byte("References: <a@x> <b@x>\r\n")),
	}
	svc := &Service{mc: &fakeMailClient{headers: []mailclient.ThreadingHeader{raw}}}

	got, err := svc.FetchHeadersForThreading(context.Background(), "INBOX", 1, 10)
	if err != nil {
		t.Fatalf("FetchHeadersForThreading: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("headers: got %d, want 1", len(got))
	}
	h := got[0]
	if h.MessageID != "c@x" {
		t.Fatalf("MessageID: got %q, want %q", h.MessageID, "c@x")
	}
	if len(h.References) != 2 || h.References[0] != "a@x" || h.References[1] != "b@x" {
		t.Fatalf("References: got %+v, want [a@x b@x]", h.References)
	}
}

// TestServiceImplementsClient is a compile-time check that the
// concrete Service type satisfies the Client interface.
func TestServiceImplementsClient(t *testing.T) {
	var _ Client = (*Service)(nil)
}

func TestServiceDeleteDraftUIDForwardsUIDValidity(t *testing.T) {
	fake := &fakeMailClient{}
	svc := &Service{mc: fake}

	if err := svc.DeleteDraftUID(context.Background(), 42, 9001); err != nil {
		t.Fatalf("DeleteDraftUID: %v", err)
	}
	if !fake.deleteCalled {
		t.Fatal("DeleteDraftUID was not called")
	}
	if fake.deleteUID != 42 {
		t.Fatalf("uid: got %d, want 42", fake.deleteUID)
	}
	if fake.deleteUIDValidity != 9001 {
		t.Fatalf("uidvalidity: got %d, want 9001", fake.deleteUIDValidity)
	}
}
