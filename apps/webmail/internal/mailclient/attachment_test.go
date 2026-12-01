package mailclient

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
)

// nestedAttachmentMessage nests a multipart/alternative inside the outer
// multipart/mixed so the leaf numbering crosses a nesting level: 1 and 2
// are the alternative bodies, 3 is the attachment.
const nestedAttachmentMessage = "From: a@example.test\r\n" +
	"To: b@example.test\r\n" +
	"Subject: nested\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=OUTER\r\n\r\n" +
	"--OUTER\r\n" +
	"Content-Type: multipart/alternative; boundary=ALT\r\n\r\n" +
	"--ALT\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n\r\n" +
	"plain body\r\n" +
	"--ALT\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n\r\n" +
	"<p>html body</p>\r\n" +
	"--ALT--\r\n" +
	"--OUTER\r\n" +
	"Content-Type: application/pdf; name=\"report.pdf\"\r\n" +
	"Content-Disposition: attachment; filename=\"report.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n\r\n" +
	"JVBERi0xLjQKJSBmYWtlIHBkZgo=\r\n" +
	"--OUTER--\r\n"

// latin1BodyMessage has an iso-8859-1 text body (leaf 1, "caf\xe9") and a
// PDF attachment (leaf 2). Without a registered charset decoder the body
// part carries an unknown-charset error from the MIME parser; that must
// not cost the message its attachment list or its downloads.
const latin1BodyMessage = "From: a@example.test\r\n" +
	"To: b@example.test\r\n" +
	"Subject: latin-1\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=OUTER\r\n\r\n" +
	"--OUTER\r\n" +
	"Content-Type: text/plain; charset=iso-8859-1\r\n" +
	"Content-Transfer-Encoding: 8bit\r\n\r\n" +
	"caf\xe9\r\n" +
	"--OUTER\r\n" +
	"Content-Type: application/pdf; name=\"report.pdf\"\r\n" +
	"Content-Disposition: attachment; filename=\"report.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n\r\n" +
	"JVBERi0xLjQKJSBmYWtlIHBkZgo=\r\n" +
	"--OUTER--\r\n"

// unknownCharsetAttachmentMessage uses a charset no decoder table knows,
// on both the body and the attachment, so the parser reports it as
// unknown whether or not a charset table is registered. The attachment
// bytes must be served exactly as sent.
const unknownCharsetAttachmentMessage = "From: a@example.test\r\n" +
	"To: b@example.test\r\n" +
	"Subject: unknown charset\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=OUTER\r\n\r\n" +
	"--OUTER\r\n" +
	"Content-Type: text/plain; charset=x-phpanel-unknown\r\n\r\n" +
	"body text\r\n" +
	"--OUTER\r\n" +
	"Content-Type: text/plain; charset=x-phpanel-unknown; name=\"notes.txt\"\r\n" +
	"Content-Disposition: attachment; filename=\"notes.txt\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n\r\n" +
	"bm90ZXMg/yBoZXJlCg==\r\n" +
	"--OUTER--\r\n"

func (f *fetchMessageFixture) uidValidity() uint32 {
	f.t.Helper()
	status, err := f.user.Status(f.mailbox, &imap.StatusOptions{UIDValidity: true})
	if err != nil {
		f.t.Fatalf("Status(%q) = %v", f.mailbox, err)
	}
	if status.UIDValidity == 0 {
		f.t.Fatal("Status returned zero UIDVALIDITY")
	}
	return status.UIDValidity
}

// download streams part partPath of uid and returns it whole, with a nil
// body on error, for tests that compare complete attachment bytes.
func (f *fetchMessageFixture) download(uid uint32, partPath string) (name, contentType string, body []byte, err error) {
	f.t.Helper()
	index, err := strconv.Atoi(partPath)
	if err != nil {
		return "", "", nil, err
	}
	var got streamedAttachment
	if err := f.client.StreamAttachment(context.Background(), f.mailbox, f.uidValidity(), uid, index, got.collect); err != nil {
		return "", "", nil, err
	}
	return got.meta.Filename, got.meta.ContentType, got.body, nil
}

type streamedAttachment struct {
	calls int
	meta  AttachmentMeta
	body  []byte
}

func (s *streamedAttachment) collect(meta AttachmentMeta, body io.Reader) error {
	s.calls++
	s.meta = meta
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	s.body = b
	return nil
}

// TestStreamAttachmentServesThePartEmailGetLists proves the download path
// and the Email/get listing agree on part numbering: the PartPath that
// FetchMessage reports is exactly the index StreamAttachment serves, and
// the bytes are the transfer-decoded attachment body.
func TestStreamAttachmentServesThePartEmailGetLists(t *testing.T) {
	tests := []struct {
		name         string
		raw          []byte
		wantPart     int
		wantFilename string
		wantType     string
		wantBody     string
	}{
		{
			name:         "fixture with base64 text attachment",
			raw:          readMessageFixture(t, "03-multipart-mixed-attachment.eml"),
			wantPart:     3,
			wantFilename: "note.txt",
			wantType:     "text/plain",
			wantBody:     "Hello from a tiny attached text file.\n",
		},
		{
			name:         "attachment after nested alternative",
			raw:          []byte(nestedAttachmentMessage),
			wantPart:     3,
			wantFilename: "report.pdf",
			wantType:     "application/pdf",
			wantBody:     "%PDF-1.4\n% fake pdf\n",
		},
		{
			name:         "attachment after iso-8859-1 body",
			raw:          []byte(latin1BodyMessage),
			wantPart:     2,
			wantFilename: "report.pdf",
			wantType:     "application/pdf",
			wantBody:     "%PDF-1.4\n% fake pdf\n",
		},
		{
			name:         "attachment in an unknown charset",
			raw:          []byte(unknownCharsetAttachmentMessage),
			wantPart:     2,
			wantFilename: "notes.txt",
			wantType:     "text/plain",
			wantBody:     "notes \xff here\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newFetchMessageFixture(t)
			uid := fixture.appendMessage(tt.raw)

			msg, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false)
			if err != nil {
				t.Fatalf("FetchMessage() = %v", err)
			}
			if len(msg.Attachments) != 1 {
				t.Fatalf("Attachments = %+v, want exactly one", msg.Attachments)
			}
			listed := msg.Attachments[0]
			if listed.PartPath != strconv.Itoa(tt.wantPart) {
				t.Fatalf("PartPath = %q, want %d (leaf index after the body parts)", listed.PartPath, tt.wantPart)
			}

			var got streamedAttachment
			if err := fixture.client.StreamAttachment(context.Background(), fixture.mailbox, fixture.uidValidity(), uid, tt.wantPart, got.collect); err != nil {
				t.Fatalf("StreamAttachment() = %v", err)
			}
			if got.calls != 1 {
				t.Fatalf("callback calls = %d, want 1", got.calls)
			}
			if got.meta.Filename != tt.wantFilename || got.meta.Filename != listed.Filename {
				t.Fatalf("Filename = %q, want %q (listed %q)", got.meta.Filename, tt.wantFilename, listed.Filename)
			}
			if got.meta.ContentType != tt.wantType || got.meta.ContentType != listed.ContentType {
				t.Fatalf("ContentType = %q, want %q (listed %q)", got.meta.ContentType, tt.wantType, listed.ContentType)
			}
			if string(got.body) != tt.wantBody {
				t.Fatalf("body = %q, want %q", got.body, tt.wantBody)
			}
			if int64(len(got.body)) != listed.Size {
				t.Fatalf("streamed %d bytes, Email/get listed size %d", len(got.body), listed.Size)
			}
		})
	}
}

// TestFetchMessageKeepsLegacyCharsetMessagesParsed: a text part in a
// charset the parser cannot decode is displayed undecoded instead of
// dropping the whole message to its raw source. The body check holds
// with or without a registered charset table (decoded "café" or raw
// "caf\xe9" both start with "caf"), so it survives that table landing.
func TestFetchMessageKeepsLegacyCharsetMessagesParsed(t *testing.T) {
	for _, raw := range []string{latin1BodyMessage, unknownCharsetAttachmentMessage} {
		fixture := newFetchMessageFixture(t)
		uid := fixture.appendMessage([]byte(raw))

		msg, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false)
		if err != nil {
			t.Fatalf("FetchMessage() = %v", err)
		}
		if strings.Contains(msg.Body, "Content-Type:") {
			t.Fatalf("Body fell back to the raw message source: %q", msg.Body)
		}
		if !strings.HasPrefix(msg.Body, "caf") && !strings.HasPrefix(msg.Body, "body text") {
			t.Fatalf("Body = %q, want the text part", msg.Body)
		}
	}
}

// TestParseDisplayPartsToleratesUnknownCharset covers the parser directly,
// including a single-part message where the unknown charset is reported
// when the reader is created rather than per part.
func TestParseDisplayPartsToleratesUnknownCharset(t *testing.T) {
	parts, err := parseDisplayParts([]byte(unknownCharsetAttachmentMessage))
	if err != nil {
		t.Fatalf("parseDisplayParts(multipart) = %v", err)
	}
	if parts.Body != "body text" {
		t.Fatalf("Body = %q, want the undecoded text part", parts.Body)
	}
	if len(parts.Attachments) != 1 || parts.Attachments[0].PartPath != "2" || parts.Attachments[0].Filename != "notes.txt" {
		t.Fatalf("Attachments = %+v, want notes.txt at part 2", parts.Attachments)
	}

	single := "Content-Type: text/plain; charset=x-phpanel-unknown; name=\"memo.txt\"\r\n" +
		"Content-Disposition: attachment; filename=\"memo.txt\"\r\n\r\n" +
		"memo body\r\n"
	parts, err = parseDisplayParts([]byte(single))
	if err != nil {
		t.Fatalf("parseDisplayParts(single part) = %v", err)
	}
	if len(parts.Attachments) != 1 || parts.Attachments[0].PartPath != "1" || parts.Attachments[0].Filename != "memo.txt" {
		t.Fatalf("Attachments = %+v, want memo.txt at part 1", parts.Attachments)
	}

	var got streamedAttachment
	if err := streamAttachmentPart(strings.NewReader(single), 1, got.collect); err != nil {
		t.Fatalf("streamAttachmentPart(single part) = %v", err)
	}
	// A single-part body is everything after the header, CRLF included.
	if got.meta.Filename != "memo.txt" || string(got.body) != "memo body\r\n" {
		t.Fatalf("streamed %+v %q, want memo.txt with its raw body", got.meta, got.body)
	}
	if int64(len(got.body)) != parts.Attachments[0].Size {
		t.Fatalf("streamed %d bytes, listed size %d", len(got.body), parts.Attachments[0].Size)
	}
}

// TestParseDisplayPartsStillFailsOnUnknownEncoding: only an unknown
// charset is tolerated. An unknown transfer encoding leaves the part
// bytes undecodable, so the message still takes the raw-body fallback.
func TestParseDisplayPartsStillFailsOnUnknownEncoding(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\nContent-Type: text/plain\r\nContent-Transfer-Encoding: x-bogus\r\n\r\nbody\r\n" +
		"--B\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"a.pdf\"\r\n\r\n%PDF-1.4\r\n" +
		"--B--\r\n"
	if _, err := parseDisplayParts([]byte(raw)); err == nil {
		t.Fatal("parseDisplayParts() accepted a part with an unknown transfer encoding")
	}
}

// TestStreamAttachmentDoesNotMarkMessageSeen guards the read-only
// contract: downloading an attachment is not reading the message.
func TestStreamAttachmentDoesNotMarkMessageSeen(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	uid := fixture.appendMessage([]byte(nestedAttachmentMessage))
	fixture.requireUnseen(1)

	var got streamedAttachment
	if err := fixture.client.StreamAttachment(context.Background(), fixture.mailbox, fixture.uidValidity(), uid, 3, got.collect); err != nil {
		t.Fatalf("StreamAttachment() = %v", err)
	}
	fixture.requireUnseen(1)
}

// TestStreamAttachmentOnlyServesListedAttachments checks every way a
// (uid, part) pair can fail to name an attachment Email/get lists. The
// body parts are real leaf parts but are not attachments, so serving
// them would widen the endpoint beyond the attachment list.
func TestStreamAttachmentOnlyServesListedAttachments(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	uid := fixture.appendMessage([]byte(nestedAttachmentMessage))
	uidvalidity := fixture.uidValidity()

	tests := []struct {
		name string
		uid  uint32
		part int
	}{
		{name: "plain body part", uid: uid, part: 1},
		{name: "html body part", uid: uid, part: 2},
		{name: "index past the last part", uid: uid, part: 4},
		{name: "zero index", uid: uid, part: 0},
		{name: "negative index", uid: uid, part: -1},
		{name: "unknown uid", uid: uid + 100, part: 3},
		{name: "zero uid", uid: 0, part: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got streamedAttachment
			err := fixture.client.StreamAttachment(context.Background(), fixture.mailbox, uidvalidity, tt.uid, tt.part, got.collect)
			if !errors.Is(err, ErrAttachmentNotFound) {
				t.Fatalf("err = %v, want ErrAttachmentNotFound", err)
			}
			if got.calls != 0 {
				t.Fatalf("callback ran %d times for a part that is not a listed attachment", got.calls)
			}
		})
	}
}

// TestStreamAttachmentRejectsStaleUIDValidity proves a UID minted under
// an older mailbox generation is refused before any message bytes are
// read, because the same UID may now name a different message.
func TestStreamAttachmentRejectsStaleUIDValidity(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	uid := fixture.appendMessage([]byte(nestedAttachmentMessage))
	uidvalidity := fixture.uidValidity()

	for _, stale := range []uint32{0, uidvalidity + 1} {
		var got streamedAttachment
		err := fixture.client.StreamAttachment(context.Background(), fixture.mailbox, stale, uid, 3, got.collect)
		if !errors.Is(err, ErrUIDValidityMismatch) {
			t.Fatalf("uidvalidity %d: err = %v, want ErrUIDValidityMismatch", stale, err)
		}
		if got.calls != 0 {
			t.Fatalf("uidvalidity %d: callback ran on a stale id", stale)
		}
	}
}

// TestStreamAttachmentKeepsConnectionUsableAfterEarlyStop covers the
// abort path the HTTP handler takes for an oversize part: the callback
// stops reading partway through a large literal. The rest of the FETCH
// response must be drained so the next command on the same connection
// still gets its own response.
func TestStreamAttachmentKeepsConnectionUsableAfterEarlyStop(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	payload := strings.Repeat("0123456789abcdef", 16<<10)
	raw := "From: a@example.test\r\n" +
		"To: b@example.test\r\n" +
		"Subject: large attachment\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\n" +
		"Content-Type: text/plain\r\n\r\n" +
		"body\r\n" +
		"--B\r\n" +
		"Content-Type: application/octet-stream; name=\"big.bin\"\r\n" +
		"Content-Disposition: attachment; filename=\"big.bin\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString([]byte(payload)) + "\r\n" +
		"--B--\r\n"
	uid := fixture.appendMessage([]byte(raw))

	errStop := errors.New("stop after a prefix")
	var prefix []byte
	err := fixture.client.StreamAttachment(context.Background(), fixture.mailbox, fixture.uidValidity(), uid, 2, func(_ AttachmentMeta, body io.Reader) error {
		buf := make([]byte, 16)
		n, readErr := io.ReadFull(body, buf)
		if readErr != nil {
			return readErr
		}
		prefix = buf[:n]
		return errStop
	})
	if !errors.Is(err, errStop) {
		t.Fatalf("err = %v, want the callback error", err)
	}
	if string(prefix) != payload[:16] {
		t.Fatalf("prefix = %q, want %q", prefix, payload[:16])
	}

	msg, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false)
	if err != nil {
		t.Fatalf("FetchMessage after early stop = %v", err)
	}
	if msg.Subject != "large attachment" {
		t.Fatalf("Subject = %q; the connection read a stale response", msg.Subject)
	}
}
