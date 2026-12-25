package mailclient

import (
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeHeaderReadsLegacyCharsets(t *testing.T) {
	for in, want := range map[string]string{
		"=?windows-1250?Q?Factur=E3?=":            "Factur\u0103",
		"=?iso-8859-2?B?RmFjdHVy4w==?=":           "Factur\u0103",
		"=?GB2312?B?xOO6ww==?=":                   "\u4f60\u597d",
		"=?iso-8859-1?Q?caf=E9?=":                 "caf\u00e9",
		"=?x-unknown?Q?caf=E9?=":                  "=?x-unknown?Q?caf=E9?=",
		"=?windows-1250?Q?a?= =?utf-8?Q?=C4=83?=": "a\u0103",
	} {
		assert.Equal(t, want, decodeHeader(in), in)
	}
}

func TestBuildMIMEAttachmentNamesSurvive(t *testing.T) {
	for _, tc := range []struct{ filename, contentType, wantType string }{
		{`a "q".txt`, "text/plain", "text/plain"},
		{`back\slash.txt`, "text/plain; charset=utf-8", "text/plain"},
		{"factur\u0103 2026.pdf", "application/pdf", "application/pdf"},
		{"a\r\nBcc: x@example.net", "application/pdf\r\nBcc: x@example.net", "application/octet-stream"},
		{"plain.bin", "", "application/octet-stream"},
	} {
		raw := string(buildMIME("a@example.net", SendOptions{
			To:          []string{"b@example.net"},
			Attachments: []SendAttachment{{Filename: tc.filename, ContentType: tc.contentType, Body: []byte("x")}},
		}))
		msg, err := mail.ReadMessage(strings.NewReader(raw))
		require.NoError(t, err)
		_, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
		require.NoError(t, err)
		parts := multipart.NewReader(msg.Body, params["boundary"])
		_, err = parts.NextPart()
		require.NoError(t, err)
		part, err := parts.NextPart()
		require.NoError(t, err)
		assert.Empty(t, part.Header.Get("Bcc"))

		mediaType, params, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
		require.NoError(t, err, tc.filename)
		assert.Equal(t, tc.wantType, mediaType)
		assert.Equal(t, tc.filename, params["name"])
		_, params, err = mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		require.NoError(t, err, tc.filename)
		assert.Equal(t, tc.filename, params["filename"])
		_, err = io.Copy(io.Discard, part)
		require.NoError(t, err)
	}
}

func TestBuildMIMEIdentityHeaders(t *testing.T) {
	header := func(opts SendOptions) mail.Header {
		opts.To = []string{"b@example.net"}
		msg, err := mail.ReadMessage(strings.NewReader(string(buildMIME("a@example.net", opts))))
		require.NoError(t, err)
		return msg.Header
	}
	plain := header(SendOptions{})
	assert.Equal(t, "a@example.net", plain.Get("From"))
	assert.Empty(t, plain.Get("Reply-To"))

	for _, name := range []string{"Jane Doe", "Popescu, Ion", `The "Team"`, "\u0218tefan", "x\r\nBcc: c@example.net", "evil@example.org <"} {
		h := header(SendOptions{FromName: name, ReplyTo: "team@example.net"})
		assert.Empty(t, h.Get("Bcc"), name)
		from, err := h.AddressList("From")
		require.NoError(t, err, name)
		require.Len(t, from, 1)
		assert.Equal(t, name, from[0].Name)
		assert.Equal(t, "a@example.net", from[0].Address)
		replyTo, err := h.AddressList("Reply-To")
		require.NoError(t, err)
		assert.Equal(t, "team@example.net", replyTo[0].Address)
	}
}

func TestSendRejectsUnsafeReplyTo(t *testing.T) {
	for _, replyTo := range []string{"a@example.net\r\nBcc: c@example.net", "a@example.net, b@example.net", "nobody"} {
		_, err := (&MailClient{}).Send(t.Context(), SendOptions{To: []string{"b@example.net"}, ReplyTo: replyTo})
		assert.ErrorContains(t, err, "reply-to", replyTo)
	}
}

// Message ids reach the browser without angle brackets, so replies send them
// back that way.
func TestBuildMIMEWritesThreadingIDsInBrackets(t *testing.T) {
	raw := string(buildMIME("a@example.net", SendOptions{
		InReplyTo:  "m2@example.org",
		References: []string{"<m0@example.org>", "m1@example.org m2@example.org"},
	}))
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	require.NoError(t, err)
	assert.Equal(t, "<m2@example.org>", msg.Header.Get("In-Reply-To"))
	assert.Equal(t, "<m0@example.org> <m1@example.org> <m2@example.org>", msg.Header.Get("References"))
}
