package mailclient

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"strings"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/textproto"
)

// mimeReader visits leaves in the same order as go-message/mail.Reader,
// but only display parts undergo charset conversion. Attachments must keep
// their original bytes after transfer decoding, including text attachments.
type mimeReader struct {
	Header  message.Header
	root    *mimePart
	readers []*mimeMultipartReader
}

// maxMIMENesting matches Postfix's default mime_nesting_limit. Each
// level keeps a buffered reader and adds a layer to every read below
// it, so the sender must not choose the depth.
const maxMIMENesting = 100

var errMIMENestingTooDeep = errors.New("mime: multipart nesting too deep")

const maxMIMEHeaderBytes = 1 << 20

var errMIMEHeaderTooLarge = errors.New("mime: header exceeds maximum size")

// EOF is a valid end of headers to go-message. A byte budget must return
// a distinct error or the remainder of an oversized header becomes body.
type mimeHeaderReader struct {
	io.LimitedReader
	exceeded bool
}

func (r *mimeHeaderReader) Read(p []byte) (int, error) {
	if r.N <= 0 {
		r.exceeded = true
		return 0, errMIMEHeaderTooLarge
	}
	return r.LimitedReader.Read(p)
}

// Bound reads while go-message scans a boundary and parses the next
// header. Body reads run without that budget. Drain the previous raw part
// first because NextPart otherwise drains it under the header budget.
type mimeMultipartReader struct {
	reader *textproto.MultipartReader
	source *mimeHeaderReader
	part   *textproto.Part
	budget int64
}

func newMIMEMultipartReader(src io.Reader, boundary string) *mimeMultipartReader {
	lr := &mimeHeaderReader{LimitedReader: io.LimitedReader{R: src, N: math.MaxInt64}}
	return &mimeMultipartReader{
		reader: textproto.NewMultipartReader(lr, boundary),
		source: lr,
		// Allow framing and go-message's 4096-byte read-ahead buffer;
		// check the actual header size separately after parsing it.
		budget: maxMIMEHeaderBytes + int64(len(boundary)) + 8 + 4096,
	}
}

func (r *mimeMultipartReader) NextPart() (*textproto.Part, error) {
	if r.part != nil {
		if _, err := io.Copy(io.Discard, r.part); err != nil {
			return nil, err
		}
	}
	r.source.N = r.budget
	r.source.exceeded = false
	defer func() { r.source.N = math.MaxInt64 }()
	p, err := r.reader.NextPart()
	if r.source.exceeded {
		return nil, errMIMEHeaderTooLarge
	}
	if err != nil {
		return nil, err
	}
	headerBytes := 2 // terminating CRLF
	for fields := p.Header.Fields(); fields.Next(); {
		raw, err := fields.Raw()
		if err != nil {
			return nil, fmt.Errorf("mime header: %w", err)
		}
		headerBytes += len(raw)
	}
	if headerBytes > maxMIMEHeaderBytes {
		return nil, errMIMEHeaderTooLarge
	}
	r.part = p
	return p, nil
}

type mimePart struct {
	Header message.Header
	Body   io.Reader
}

func newMIMEReader(raw []byte) (*mimeReader, error) {
	return newMIMEStreamReader(bytes.NewReader(raw))
}

// newMIMEStreamReader parses a message as it is read from r, so an
// attachment download never buffers the whole literal.
func newMIMEStreamReader(r io.Reader) (*mimeReader, error) {
	// Keep go-message's 1 MiB top-level header limit while reading headers
	// separately, before it can apply charset conversion to a single part.
	lr := &mimeHeaderReader{LimitedReader: io.LimitedReader{R: r, N: maxMIMEHeaderBytes}}
	br := bufio.NewReader(lr)
	h, err := textproto.ReadHeader(br)
	if lr.exceeded {
		return nil, errMIMEHeaderTooLarge
	}
	if err != nil {
		return nil, err
	}
	lr.N = math.MaxInt64
	header := message.Header{Header: h}
	return &mimeReader{Header: header, root: &mimePart{Header: header, Body: br}}, nil
}

func (r *mimeReader) NextPart() (*mimePart, error) {
	part := r.root
	r.root = nil
	for {
		if part == nil {
			if len(r.readers) == 0 {
				return nil, io.EOF
			}
			p, err := r.readers[len(r.readers)-1].NextPart()
			if err == io.EOF {
				r.readers = r.readers[:len(r.readers)-1]
				continue
			}
			if err != nil {
				return nil, err
			}
			part = &mimePart{Header: message.Header{Header: p.Header}, Body: p}
		}
		if cte := part.Header.Get("Content-Transfer-Encoding"); !knownTransferEncoding(cte) {
			return nil, fmt.Errorf("mime: unsupported transfer encoding %q", cte)
		}
		cType, params, _ := part.Header.ContentType()
		if strings.HasPrefix(cType, "multipart/") {
			if len(r.readers) >= maxMIMENesting {
				return nil, errMIMENestingTooDeep
			}
			r.readers = append(r.readers, newMIMEMultipartReader(part.Body, params["boundary"]))
			part = nil
			continue
		}

		header := part.Header
		disp, dispParams, _ := mime.ParseMediaType(header.Get("Content-Disposition"))
		// Match the display attachment heuristic using the original parameters.
		originalType, originalParams, _ := mime.ParseMediaType(header.Get("Content-Type"))
		if isUserVisibleAttachmentPart(originalType, originalParams, disp, dispParams, header.Get("Content-ID")) {
			header = message.Header{Header: header.Header.Copy()}
			header.Set("Content-Type", "application/octet-stream")
		}
		decoded, err := message.New(header, part.Body)
		if err != nil {
			// An unknown charset leaves a display part in its original
			// bytes, which is better than losing the message's attachments
			// to the raw-source fallback. Transfer encodings are checked
			// above because a charset error can mask an encoding error.
			if !message.IsUnknownCharset(err) {
				return nil, err
			}
		}
		// Header metadata still describes the original attachment. The temporary
		// type only stops message.New from also transcoding its body.
		return &mimePart{Header: part.Header, Body: decoded.Body}, nil
	}
}

// knownTransferEncoding reports whether go-message decodes cte.
func knownTransferEncoding(cte string) bool {
	// Header parsing already unfolds MIME whitespace. Do not trim other
	// whitespace here: go-message treats it as part of the encoding name.
	switch strings.ToLower(cte) {
	case "", "7bit", "8bit", "binary", "base64", "quoted-printable":
		return true
	}
	return false
}
