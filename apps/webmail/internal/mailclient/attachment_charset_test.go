package mailclient

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnknownCharsetDoesNotHideUnknownTransferEncoding(t *testing.T) {
	badBody := "Content-Type: text/plain; charset=x-phpanel-unknown\r\n" +
		"Content-Transfer-Encoding: x-bogus\r\n\r\nencoded body\r\n"
	badAttachment := "Content-Disposition: attachment; filename=notes.txt\r\n" + badBody
	goodAttachment := "Content-Type: application/pdf\r\n" +
		"Content-Disposition: attachment; filename=report.pdf\r\n\r\n%PDF-1.4\r\n"
	tests := []struct {
		name string
		raw  string
		part int
	}{
		{"single attachment", badAttachment, 1},
		{"multipart attachment", "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
			"--B\r\n" + badAttachment + "--B--\r\n", 1},
		{"body before attachment", "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
			"--B\r\n" + badBody + "--B\r\n" + goodAttachment + "--B--\r\n", 2},
		{"nested body before attachment", "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
			"--B\r\nContent-Type: multipart/alternative; boundary=A\r\n\r\n" +
			"--A\r\n" + badBody + "--A--\r\n" +
			"--B\r\n" + goodAttachment + "--B--\r\n", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseDisplayParts([]byte(tt.raw))
			assert.Error(t, err, "undecodable parts must trigger the raw-body fallback")

			var got streamedAttachment
			err = streamAttachmentPart(strings.NewReader(tt.raw), tt.part, got.collect)
			assert.Error(t, err, "an unknown charset must not make an unknown encoding usable")
			assert.Zero(t, got.calls, "reject the encoding before exposing any attachment bytes")

			fixture := newFetchMessageFixture(t)
			uid := fixture.appendMessage([]byte(tt.raw))
			msg, err := fixture.client.FetchMessage(context.Background(), fixture.mailbox, uid, false)
			require.NoError(t, err)
			assert.Equal(t, tt.raw, msg.Body, "retain the raw-body fallback for undecodable mail")
			assert.Empty(t, msg.Attachments)

			got = streamedAttachment{}
			err = fixture.client.StreamAttachment(context.Background(), fixture.mailbox, fixture.uidValidity(), uid, tt.part, got.collect)
			assert.Error(t, err)
			assert.Zero(t, got.calls)
			fixture.requireUnseen(1)
		})
	}
}

func TestUnknownCharsetPreservesTransferDecodedAttachment(t *testing.T) {
	tests := []struct {
		encoding string
		body     string
	}{
		{"", "notes \xff here\n"},
		{"7bit", "notes \xff here\n"},
		{"8bit", "notes \xff here\n"},
		{"binary", "notes \xff here\n"},
		{"BaSe64", "bm90ZXMg/yBoZXJlCg=="},
		{"QuOtEd-PrInTaBlE", "notes =FF here=0A"},
	}
	for _, tt := range tests {
		t.Run(tt.encoding, func(t *testing.T) {
			header := "Content-Type: text/plain; charset=x-phpanel-unknown\r\n" +
				"Content-Disposition: attachment; filename=notes.txt\r\n"
			if tt.encoding != "" {
				header += "Content-Transfer-Encoding: " + tt.encoding + "\r\n"
			}
			for _, multipart := range []bool{false, true} {
				raw := header + "\r\n" + tt.body
				if multipart {
					raw = "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
						"--B\r\n" + raw + "\r\n--B--\r\n"
				}
				parts, err := parseDisplayParts([]byte(raw))
				require.NoError(t, err)
				require.Len(t, parts.Attachments, 1)
				assert.Equal(t, "1", parts.Attachments[0].PartPath)
				assert.Equal(t, "notes.txt", parts.Attachments[0].Filename)

				var got streamedAttachment
				require.NoError(t, streamAttachmentPart(strings.NewReader(raw), 1, got.collect))
				assert.Equal(t, 1, got.calls)
				assert.Equal(t, "notes \xff here\n", string(got.body))
				assert.Equal(t, int64(len(got.body)), parts.Attachments[0].Size)
			}
		})
	}
}

func TestUnknownCharsetRejectsPaddedTransferEncoding(t *testing.T) {
	for _, encoding := range []string{"\vbase64", "base64\f", "\u00a0base64", "base64\u00a0", "\v", "\u00a0"} {
		t.Run(strconv.QuoteToASCII(encoding), func(t *testing.T) {
			badBody := "Content-Type: text/plain; charset=x-phpanel-unknown\r\n" +
				"Content-Transfer-Encoding: " + encoding + "\r\n\r\nYm9keQ=="
			attachment := "Content-Disposition: attachment; filename=file.bin\r\n\r\nbytes"
			for _, tt := range []struct {
				name string
				raw  string
				part int
			}{
				{"single body", badBody, 1},
				{"body before attachment", "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
					"--B\r\n" + badBody + "\r\n--B\r\n" + attachment + "\r\n--B--\r\n", 2},
				{"multipart container", "Content-Type: multipart/mixed; boundary=B\r\n" +
					"Content-Transfer-Encoding: " + encoding + "\r\n\r\n" +
					"--B\r\n" + attachment + "\r\n--B--\r\n", 1},
			} {
				t.Run(tt.name, func(t *testing.T) {
					_, err := parseDisplayParts([]byte(tt.raw))
					assert.Error(t, err, "reject encodings the transfer decoder does not recognize")
					var got streamedAttachment
					err = streamAttachmentPart(strings.NewReader(tt.raw), tt.part, got.collect)
					assert.Error(t, err)
					assert.Zero(t, got.calls, "reject the invalid encoding before exposing attachment bytes")
				})
			}
		})
	}
}

func TestUnknownCharsetDecodesDisplayTransferEncoding(t *testing.T) {
	for _, tt := range []struct {
		name, encoding, body string
	}{
		{"base64 with spaces and tabs", " \tBaSe64\t ", "Ym9keSD/"},
		{"folded quoted-printable", "\r\n\tQuOtEd-PrInTaBlE \t", "body =FF"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
				"--B\r\nContent-Type: text/plain; charset=x-phpanel-unknown\r\n" +
				"Content-Transfer-Encoding: " + tt.encoding + "\r\n\r\n" + tt.body +
				"\r\n--B\r\nContent-Disposition: attachment; filename=file.bin\r\n\r\nbytes\r\n--B--\r\n"
			parts, err := parseDisplayParts([]byte(raw))
			require.NoError(t, err)
			assert.Equal(t, "body \xff", parts.Body, "transfer decoding must run even when the charset is unknown")
			require.Len(t, parts.Attachments, 1)
			assert.Equal(t, "2", parts.Attachments[0].PartPath)
			var got streamedAttachment
			require.NoError(t, streamAttachmentPart(strings.NewReader(raw), 2, got.collect))
			assert.Equal(t, 1, got.calls)
			assert.Equal(t, "bytes", string(got.body))
			assert.Equal(t, int64(len(got.body)), parts.Attachments[0].Size)
		})
	}
}
