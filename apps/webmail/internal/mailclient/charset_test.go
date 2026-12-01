package mailclient

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseDisplayPartsDecodesLegacyCharsets covers mail in the
// non-UTF-8 charsets common in the field. Without charset support the
// parser fails and the whole raw MIME source is shown as the body.
func TestParseDisplayPartsDecodesLegacyCharsets(t *testing.T) {
	cases := []struct {
		name, raw, want string
	}{
		{
			name: "iso-8859-2 single part",
			raw:  "From: a@example.com\r\nContent-Type: text/plain; charset=iso-8859-2\r\n\r\nMul\xfeumesc\r\n",
			want: "Mulţumesc\r\n",
		},
		{
			name: "windows-1252 inside multipart",
			raw: "From: a@example.com\r\nContent-Type: multipart/alternative; boundary=b\r\n\r\n" +
				"--b\r\nContent-Type: text/plain; charset=windows-1252\r\n\r\ncaf\xe9\r\n--b--\r\n",
			want: "café",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parts, err := parseDisplayParts([]byte(c.raw))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if parts.Body != c.want {
				t.Fatalf("body = %q, want %q", parts.Body, c.want)
			}
		})
	}
}

func TestLegacyCharsetAttachmentBytes(t *testing.T) {
	for _, disposition := range []string{"attachment", "inline"} {
		for _, encoding := range []string{"8bit", "quoted-printable", "base64"} {
			t.Run(disposition+"/"+encoding, func(t *testing.T) {
				want := []byte("price;\x80\r\ncaf\xe9;1\r\n")
				encoded := string(want)
				switch encoding {
				case "quoted-printable":
					encoded = "price;=80\r\ncaf=E9;1\r\n"
				case "base64":
					encoded = base64.StdEncoding.EncodeToString(want)
				}
				raw := []byte("From: a@example.test\r\n" +
					"Content-Type: multipart/mixed; boundary=outer\r\n\r\n" +
					"--outer\r\nContent-Type: multipart/alternative; boundary=inner\r\n\r\n" +
					"--inner\r\nContent-Type: text/plain; charset=windows-1252\r\n\r\ncaf\xe9\r\n" +
					"--inner\r\nContent-Type: text/html; charset=windows-1252\r\n\r\n<p>caf\xe9</p>\r\n--inner--\r\n" +
					"--outer\r\nContent-Type: text/csv; charset=windows-1252\r\n" +
					fmt.Sprintf("Content-Disposition: %s; filename=prices.csv\r\nContent-Transfer-Encoding: %s\r\n\r\n", disposition, encoding) +
					encoded + "\r\n--outer--\r\n")
				fixture := newFetchMessageFixture(t)
				uid := fixture.appendMessage(raw)
				msg, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false)
				require.NoError(t, err)
				assert.Equal(t, "café", msg.Body)
				assert.Equal(t, "<p>café</p>", msg.HTML)
				assert.Equal(t, raw, msg.Raw)
				require.Len(t, msg.Attachments, 1)
				att := msg.Attachments[0]
				assert.Equal(t, "3", att.PartPath)
				assert.Equal(t, int64(len(want)), att.Size)
				name, contentType, got, err := fixture.download(uid, att.PartPath)
				require.NoError(t, err)
				assert.Equal(t, "prices.csv", name)
				assert.Equal(t, "text/csv", contentType)
				assert.Equal(t, want, got)
			})
		}
	}
}

func TestDownloadLegacyAttachmentRejectsReadError(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	uid := fixture.appendMessage([]byte("From: a@example.test\r\n" +
		"Content-Type: text/plain; charset=windows-1252\r\n" +
		"Content-Disposition: attachment; filename=note.txt\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\nY2Fm6Q==!!!!"))
	_, _, body, err := fixture.download(uid, "1")
	require.Error(t, err)
	assert.Nil(t, body, "a corrupt attachment must not be returned as a successful partial download")
}

func TestSinglePartAttachmentPreservesCharset(t *testing.T) {
	for _, charset := range []string{"windows-1252", "iso-8859-1", "utf-16le", "x-unknown"} {
		t.Run(charset, func(t *testing.T) {
			want := []byte{0xff, 0xfe, 0xe9, 0, 0x81}
			raw := []byte("From: a@example.test\r\nContent-Type: text/plain; charset=" + charset +
				"; name=note.txt\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(want))
			fixture := newFetchMessageFixture(t)
			uid := fixture.appendMessage(raw)
			msg, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false)
			require.NoError(t, err)
			assert.Empty(t, msg.Body)
			require.Len(t, msg.Attachments, 1)
			assert.Equal(t, int64(len(want)), msg.Attachments[0].Size)
			name, contentType, got, err := fixture.download(uid, msg.Attachments[0].PartPath)
			require.NoError(t, err)
			assert.Equal(t, "note.txt", name)
			assert.Equal(t, "text/plain", contentType)
			assert.Equal(t, want, got)
		})
	}
}

func TestMIMEReaderRejectsInvalidDisplayParts(t *testing.T) {
	for _, tt := range []struct{ name, raw string }{
		{"large header", "Subject: " + strings.Repeat("a", 1<<20) + "\r\n\r\nbody"},
		{"unknown transfer encoding", "Content-Type: text/plain; charset=windows-1252\r\nContent-Transfer-Encoding: x-unknown\r\n\r\nbody"},
		{"truncated multipart", "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain; charset=windows-1252\r\n\r\nbody"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseDisplayParts([]byte(tt.raw))
			require.Error(t, err)
		})
	}
}

func TestDownloadAttachmentRejectsEarlierPartReadError(t *testing.T) {
	fixture := newFetchMessageFixture(t)
	uid := fixture.appendMessage([]byte("From: a@example.test\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain; charset=windows-1252\r\nContent-Transfer-Encoding: base64\r\n\r\nY2Fm6Q==!!!!\r\n" +
		"--b\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=file.bin\r\n\r\nbytes\r\n--b--\r\n"))
	_, _, body, err := fixture.download(uid, "2")
	require.Error(t, err)
	assert.Nil(t, body)
}
