package mailclient

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamAttachmentRejectsMalformedTail(t *testing.T) {
	first := "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\nContent-Disposition: attachment; filename=first.bin\r\n\r\nfirst\r\n--B\r\n"
	for _, tail := range []string{
		"",
		"Content-Type: text/plain\r\nContent-Transfer-Encoding: base64\r\n\r\n!!!!\r\n--B--\r\n",
		"Content-Type: text/plain; charset=x-unknown\r\nContent-Transfer-Encoding: x-bogus\r\n\r\nbody\r\n--B--\r\n",
		"Content-Type: text/plain\r\n\r\nunterminated",
		string(nestedMultipart(maxMIMENesting)) + "\r\n--B--\r\n",
	} {
		raw := first + tail
		_, err := parseDisplayParts([]byte(raw))
		require.Error(t, err, "the listing falls back to raw source with no attachments")
		var got streamedAttachment
		err = streamAttachmentPart(strings.NewReader(raw), 1, got.collect)
		assert.Error(t, err, "a part absent from the listing cannot complete a download")
		assert.Equal(t, "first", string(got.body), "the failure is after streaming the target")
	}
}

func TestMIMEReaderRejectsUnknownMultipartEncoding(t *testing.T) {
	bad := "Content-Type: multipart/mixed; boundary=B\r\nContent-Transfer-Encoding: x-bogus\r\n\r\n" +
		"--B\r\nContent-Disposition: attachment; filename=file.bin\r\n\r\ndata\r\n--B--\r\n"
	for _, raw := range []string{bad, "Content-Type: multipart/mixed; boundary=A\r\n\r\n--A\r\n" + bad + "--A--\r\n"} {
		_, err := parseDisplayParts([]byte(raw))
		assert.Error(t, err)
		var got streamedAttachment
		assert.Error(t, streamAttachmentPart(strings.NewReader(raw), 1, got.collect))
		assert.Zero(t, got.calls, "reject an unknown container encoding before exposing bytes")
	}
}

func TestMIMEStreamCapsPartHeaders(t *testing.T) {
	part := "Content-Disposition: attachment; filename=file.bin\r\nX-Large: " + strings.Repeat("x", 1<<20) + "\r\n\r\ndata"
	for _, raw := range []string{part, "Content-Type: multipart/mixed; boundary=B\r\n\r\n--B\r\n" + part + "\r\n--B--\r\n"} {
		var got streamedAttachment
		assert.Error(t, streamAttachmentPart(strings.NewReader(raw), 1, got.collect))
		assert.Zero(t, got.calls)
		_, err := parseDisplayParts([]byte(raw))
		assert.Error(t, err, "listing and download must use the same header limit")
	}
}

func TestMIMEStreamHeaderLimitBoundary(t *testing.T) {
	for _, size := range []int{maxMIMEHeaderBytes - 1, maxMIMEHeaderBytes, maxMIMEHeaderBytes + 1} {
		for _, nested := range []bool{false, true} {
			t.Run(strconv.Itoa(size)+"/nested="+strconv.FormatBool(nested), func(t *testing.T) {
				header := "Content-Disposition: attachment; filename=file.bin\r\nX-Padding: "
				header += strings.Repeat("x", size-len(header)-4) + "\r\n\r\n"
				raw := header + "payload"
				if nested {
					raw = "Content-Type: multipart/mixed; boundary=B\r\n\r\n--B\r\n" + raw + "\r\n--B--\r\n"
				}
				var got streamedAttachment
				err := streamAttachmentPart(strings.NewReader(raw), 1, got.collect)
				if size > maxMIMEHeaderBytes {
					require.ErrorIs(t, err, errMIMEHeaderTooLarge)
					assert.Zero(t, got.calls)
				} else {
					require.NoError(t, err)
					assert.Equal(t, "payload", string(got.body))
				}
			})
		}
	}
}

func TestMIMEStreamBoundsHeaderReads(t *testing.T) {
	for _, prefix := range []string{
		"Content-Disposition: attachment; filename=file.bin\r\nX-Padding: ",
		"Content-Type: multipart/mixed; boundary=B\r\n\r\n--B\r\nContent-Disposition: attachment; filename=file.bin\r\nX-Padding: ",
		"Content-Type: multipart/mixed; boundary=B\r\n\r\n",
	} {
		// Folded whitespace also counts: an unfolded header-size check
		// alone would let these bytes consume the entire literal.
		r := &countedMIMEReader{Reader: io.MultiReader(strings.NewReader(prefix), strings.NewReader(strings.Repeat(" \r\n", 2<<20)))}
		var got streamedAttachment
		require.Error(t, streamAttachmentPart(r, 1, got.collect))
		assert.Zero(t, got.calls)
		assert.Less(t, r.n, maxMIMEHeaderBytes+16<<10, "stop at the header/framing budget with bounded read-ahead")
	}
}

func TestMIMEStreamKeepsAttachedMessageAsOneLeaf(t *testing.T) {
	eml := "From: sender@example.test\r\nContent-Type: multipart/mixed; boundary=E\r\n\r\n" +
		"--E\r\nContent-Type: text/plain; charset=windows-1252\r\n\r\ncaf\xe9\r\n--E--\r\n"
	raw := "Content-Type: multipart/mixed; boundary=B\r\n\r\n" +
		"--B\r\nContent-Type: message/rfc822\r\nContent-Disposition: attachment; filename=mail.eml\r\n\r\n" + eml +
		"\r\n--B\r\nContent-Type: text/plain; charset=windows-1252\r\nContent-Disposition: attachment; filename=last.txt\r\n\r\ncaf\xe9\r\n--B--\r\n"
	parts, err := parseDisplayParts([]byte(raw))
	require.NoError(t, err)
	require.Len(t, parts.Attachments, 2)
	for i, want := range []string{eml, "caf\xe9"} {
		assert.Equal(t, strconv.Itoa(i+1), parts.Attachments[i].PartPath)
		var got streamedAttachment
		require.NoError(t, streamAttachmentPart(strings.NewReader(raw), i+1, got.collect))
		assert.Equal(t, want, string(got.body))
		assert.Equal(t, int64(len(want)), parts.Attachments[i].Size)
	}
}

func TestMIMEStreamDoesNotBufferLiteral(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 4<<20)
	for _, prefix := range []string{
		"",
		"Content-Type: multipart/mixed; boundary=B\r\n\r\n--B\r\nContent-Type: text/plain\r\n\r\n" + string(body) + "\r\n--B\r\n",
	} {
		part := 1
		tail := ""
		if prefix != "" {
			part = 2
			tail = "\r\n--B\r\nContent-Type: text/plain\r\n\r\nafter\r\n--B--\r\n"
		}
		raw := io.MultiReader(strings.NewReader(prefix+"Content-Disposition: attachment; filename=large.bin\r\n\r\n"), bytes.NewReader(body), strings.NewReader(tail))
		r := &countedMIMEReader{Reader: raw}
		called := false
		require.NoError(t, streamAttachmentPart(r, part, func(_ AttachmentMeta, src io.Reader) error {
			called = true
			assert.Less(t, r.n, len(prefix)+len(body), "the callback must begin before buffering the literal")
			n, err := io.Copy(io.Discard, src)
			assert.Equal(t, int64(len(body)), n)
			return err
		}))
		assert.True(t, called)
	}
}

type countedMIMEReader struct {
	io.Reader
	n int
}

func (r *countedMIMEReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.n += n
	return n, err
}
