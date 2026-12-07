// Received-attachment download.
//
// GET /api/attachment/{mailbox_id}/{uidvalidity}/{uid}/{part} streams one
// attachment part of a message in the session's own mailbox. It is a
// plain GET rather than an RPC method so the SPA can link to it and the
// browser saves the file natively; there is no JSON envelope to base64
// through. The route sits in the router's session group, so a request
// without a valid session cookie never reaches the handler. It is not
// CSRF-gated: the read is side-effect free (BODY.PEEK from a read-only
// selection) and a plain link cannot carry the double-submit header.
//
// Isolation comes from the session's IMAP connection, not from checking
// ids: every lookup runs on the connection opened with the session
// owner's credentials. The same tuple may exist in another account,
// but it can only retrieve the requesting account's own attachment.
//
// Attachments are untrusted, sender-controlled bytes served from the
// webmail origin. Every response is a forced download that no browser
// renders: Content-Disposition attachment, nosniff, a sandboxing CSP,
// and application/octet-stream unless the declared type is on a short
// passive allowlist and the bytes sniff as that same type. Markup and
// script types (HTML, XHTML, SVG, XML, JavaScript) are never on it.
package http

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

// MaxAttachmentDownloadBytes caps one decoded attachment download. It
// matches the largest attachment the send path accepts, and the part is
// streamed rather than buffered. Exceeding the cap cancels the IMAP
// fetch instead of draining the rest of the oversized message.
const MaxAttachmentDownloadBytes int64 = 100 << 20

// attachmentWriteIdleTimeout is how long one write to the client may
// stall. The download holds the session's IMAP connection while it
// streams, so a client that stops reading must not pin it indefinitely.
const attachmentWriteIdleTimeout = 30 * time.Second

// attachmentRoutePattern is the chi pattern NewRouter mounts. It and
// AttachmentDownloadPath must describe the same shape.
const attachmentRoutePattern = "/api/attachment/{mailbox_id}/{uidvalidity}/{uid}/{part}"

// attachmentCSP applies if a browser ever renders the response despite
// the attachment disposition: no script, no subresources, no forms, no
// framing, and a unique opaque origin.
const attachmentCSP = "sandbox; default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

const (
	problemAttachmentNotFound = "urn:phpanel:webmail:problem:notFound"
	problemAttachmentUpstream = "urn:phpanel:webmail:problem:upstreamFailed"
	problemUnauthenticated    = "urn:phpanel:webmail:problem:unauthenticated"
)

// ErrAttachmentNotFound is the error AttachmentFetcher implementations
// wrap when the requested tuple does not name an attachment in the
// session's mailbox (unknown mailbox, stale UIDVALIDITY, missing UID,
// or a part that is not a listed attachment). The handler maps it to
// 404; every other error is an upstream failure.
var ErrAttachmentNotFound = errors.New("webmail/http: attachment not found")

// errAttachmentTooLarge ends a download whose part exceeds the cap.
var errAttachmentTooLarge = errors.New("webmail/http: attachment exceeds download cap")

// AttachmentFetcher streams one attachment part from the mailbox of the
// session carried by ctx. fn receives the part's metadata and decoded
// body; its error is returned unchanged so the handler can tell a failed
// write from a failed fetch.
type AttachmentFetcher interface {
	StreamAttachment(ctx context.Context, accountID uuid.UUID, mailboxID string, uidvalidity, uid uint32, part int, fn func(mailclient.AttachmentMeta, io.Reader) error) error
}

// AttachmentHandlerConfig is HandleAttachment's collaborator bundle.
type AttachmentHandlerConfig struct {
	Fetcher AttachmentFetcher
	// MaxBytes caps the decoded part size. Production passes
	// MaxAttachmentDownloadBytes.
	MaxBytes int64
	// WriteIdleTimeout bounds each stalled write to the client.
	// Production passes attachmentWriteIdleTimeout via
	// NewAttachmentHandler.
	WriteIdleTimeout time.Duration
}

// NewAttachmentHandler returns the production download handler.
func NewAttachmentHandler(f AttachmentFetcher) http.HandlerFunc {
	return HandleAttachment(AttachmentHandlerConfig{
		Fetcher:          f,
		MaxBytes:         MaxAttachmentDownloadBytes,
		WriteIdleTimeout: attachmentWriteIdleTimeout,
	})
}

// AttachmentDownloadPath returns the same-origin path the SPA links to
// for one attachment. The mailbox id is a URL-safe slug and the other
// segments are decimal, but the id is escaped anyway so the path shape
// never depends on that invariant.
func AttachmentDownloadPath(mailboxID string, uidvalidity, uid uint32, part string) string {
	return "/api/attachment/" + url.PathEscape(mailboxID) +
		"/" + strconv.FormatUint(uint64(uidvalidity), 10) +
		"/" + strconv.FormatUint(uint64(uid), 10) +
		"/" + url.PathEscape(part)
}

// HandleAttachment returns the GET handler for attachmentRoutePattern.
// It panics on an incomplete config so a wiring mistake fails at startup.
func HandleAttachment(cfg AttachmentHandlerConfig) http.HandlerFunc {
	if cfg.Fetcher == nil {
		panic("webmail/http: HandleAttachment requires a Fetcher")
	}
	if cfg.MaxBytes <= 0 || cfg.WriteIdleTimeout <= 0 {
		panic("webmail/http: HandleAttachment requires a positive MaxBytes and WriteIdleTimeout")
	}
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := SessionFromContext(r.Context())
		if !ok {
			writeProblem(w, http.StatusUnauthorized, problemUnauthenticated, "unauthorized", "missing session")
			return
		}
		target, ok := parseAttachmentTarget(r)
		if !ok {
			writeProblem(w, http.StatusBadRequest, ProblemBadRequest, "bad attachment path", "expected /api/attachment/{mailbox_id}/{uidvalidity}/{uid}/{part} as issued by Email/get")
			return
		}

		resp := attachmentResponse{w: w, maxBytes: cfg.MaxBytes, idle: cfg.WriteIdleTimeout}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		var serveErr error
		err := cfg.Fetcher.StreamAttachment(ctx, sess.EmailAccountID, target.mailboxID, target.uidvalidity, target.uid, target.part, func(meta mailclient.AttachmentMeta, body io.Reader) error {
			serveErr = resp.serve(meta, body)
			if serveErr != nil {
				// FETCH cleanup drains the remaining literal while holding
				// the session lock. Close it now when a download fails, so
				// an oversized or stalled source cannot delay that cleanup.
				cancel()
			}
			return serveErr
		})
		err = errors.Join(err, serveErr)
		switch {
		case err == nil:
			return
		case resp.wroteHeader:
			// The status line is already out, so the only honest signal
			// left is a broken transfer: the browser marks the download
			// failed instead of saving a truncated file as complete.
			if r.Context().Err() == nil {
				slog.WarnContext(r.Context(), "webmail: attachment download aborted", "mailbox_id", target.mailboxID, "uid", target.uid, "part", target.part, "error", err)
			}
			panic(http.ErrAbortHandler)
		case errors.Is(err, ErrAttachmentNotFound):
			writeProblem(w, http.StatusNotFound, problemAttachmentNotFound, "not found", "attachment not found")
		case r.Context().Err() != nil:
			// The client went away before anything was sent.
			return
		default:
			slog.WarnContext(r.Context(), "webmail: attachment fetch failed", "mailbox_id", target.mailboxID, "uid", target.uid, "part", target.part, "error", err)
			writeProblem(w, http.StatusBadGateway, problemAttachmentUpstream, "mail server error", "could not read the attachment from the mail server")
		}
	}
}

type attachmentTarget struct {
	mailboxID   string
	uidvalidity uint32
	uid         uint32
	part        int
}

// parseAttachmentTarget accepts only the exact shapes Email/get emits: a
// canonical mailbox slug, UIDVALIDITY and UID as positive decimal uint32
// without leading zeros, and a positive leaf-part index.
func parseAttachmentTarget(r *http.Request) (attachmentTarget, bool) {
	mailboxID := chi.URLParam(r, "mailbox_id")
	if !isMailboxSlug(mailboxID) {
		return attachmentTarget{}, false
	}
	uidvalidity, ok := parseUint32Segment(chi.URLParam(r, "uidvalidity"))
	if !ok {
		return attachmentTarget{}, false
	}
	uid, ok := parseUint32Segment(chi.URLParam(r, "uid"))
	if !ok {
		return attachmentTarget{}, false
	}
	partSegment := chi.URLParam(r, "part")
	if len(partSegment) > maxAttachmentPartDigits || !isCanonicalPositiveDecimal(partSegment) {
		return attachmentTarget{}, false
	}
	part, err := strconv.Atoi(partSegment)
	if err != nil {
		return attachmentTarget{}, false
	}
	return attachmentTarget{mailboxID: mailboxID, uidvalidity: uidvalidity, uid: uid, part: part}, true
}

// maxAttachmentPartDigits bounds the part index. A message with a
// million leaf parts is not one a mail server would accept.
const maxAttachmentPartDigits = 6

// mailboxSlugDigestLen is the digest length of methods.MailboxSlug and
// the adapter's slugFor ("mbox-" + 12 base64url characters).
const mailboxSlugDigestLen = 12

func isMailboxSlug(s string) bool {
	digest, ok := strings.CutPrefix(s, "mbox-")
	if !ok || len(digest) != mailboxSlugDigestLen {
		return false
	}
	for i := 0; i < len(digest); i++ {
		c := digest[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// parseUint32Segment parses a non-zero uint32 written in canonical
// decimal form.
func parseUint32Segment(s string) (uint32, bool) {
	if !isCanonicalPositiveDecimal(s) {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, false
	}
	return uint32(v), true
}

// isCanonicalPositiveDecimal reports whether s is ASCII digits with no
// sign and no leading zero, so each value has exactly one spelling.
func isCanonicalPositiveDecimal(s string) bool {
	if s == "" || s[0] == '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// attachmentResponse writes one download. wroteHeader records whether
// the status line was committed, which decides how a later failure is
// reported.
type attachmentResponse struct {
	w           http.ResponseWriter
	maxBytes    int64
	idle        time.Duration
	wroteHeader bool
}

func (a *attachmentResponse) serve(meta mailclient.AttachmentMeta, body io.Reader) error {
	prefix, body, err := sniffPrefix(body)
	if err != nil {
		return err
	}
	h := a.w.Header()
	h.Set("Content-Type", attachmentContentType(meta.ContentType, prefix))
	h.Set("Content-Disposition", attachmentContentDisposition(meta.Filename))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", attachmentCSP)
	h.Set("Cache-Control", "private, no-store")
	a.w.WriteHeader(http.StatusOK)
	a.wroteHeader = true

	rc := http.NewResponseController(a.w)
	// Deadlines stick to the connection, so clear ours before a
	// keep-alive request reuses it.
	defer func() {
		if err := rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			slog.Debug("webmail: clear attachment write deadline", "error", err)
		}
	}()
	out := &idleDeadlineWriter{w: a.w, rc: rc, idle: a.idle}
	if _, err := io.Copy(out, io.LimitReader(body, a.maxBytes)); err != nil {
		return err
	}
	// The cap is exact: a part of maxBytes bytes is served whole, and
	// one more byte means the part is over it.
	var probe [1]byte
	n, err := io.ReadFull(body, probe[:])
	switch {
	case n > 0:
		return errAttachmentTooLarge
	case errors.Is(err, io.EOF):
		return nil
	default:
		return err
	}
}

// idleDeadlineWriter pushes the write deadline out before every write,
// so a slow but moving download continues while a stalled one fails
// after idle. A writer without deadline support (a test recorder) is
// written to without one.
type idleDeadlineWriter struct {
	w    io.Writer
	rc   *http.ResponseController
	idle time.Duration
}

func (d *idleDeadlineWriter) Write(p []byte) (int, error) {
	if err := d.rc.SetWriteDeadline(time.Now().Add(d.idle)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return 0, err
	}
	return d.w.Write(p)
}

// safeAttachmentTypes lists the only media types a download keeps as its
// Content-Type. Each is passive (no script, no markup) and has a byte
// signature http.DetectContentType recognises, so the declared label is
// kept only when the bytes agree with it.
var safeAttachmentTypes = map[string]struct{}{
	"application/pdf": {},
	"image/gif":       {},
	"image/jpeg":      {},
	"image/png":       {},
	"image/webp":      {},
	"text/plain":      {},
}

// attachmentContentType returns the declared type when it is on the
// allowlist and prefix sniffs as that type, else application/octet-stream.
func attachmentContentType(declared string, prefix []byte) string {
	want := canonicalMIME(declared)
	if _, ok := safeAttachmentTypes[want]; !ok {
		return defaultUploadMIME
	}
	if sniffedMIME(prefix) != want {
		return defaultUploadMIME
	}
	return want
}

// maxAttachmentFilenameBytes is the common filesystem name limit.
const maxAttachmentFilenameBytes = 255

// maxKeptExtensionBytes bounds the extension truncation preserves; a
// longer "extension" is just part of the name.
const maxKeptExtensionBytes = 16

// attachmentContentDisposition builds the RFC 6266 header for an
// untrusted filename: always "attachment", an ASCII filename= fallback
// with no quoting hazards, and an RFC 8187 filename* carrying the
// sanitised UTF-8 name.
func attachmentContentDisposition(filename string) string {
	name := sanitiseAttachmentFilename(filename)
	return `attachment; filename="` + asciiFilenameFallback(name) + `"; filename*=UTF-8''` + encodeRFC8187(name)
}

// sanitiseAttachmentFilename reduces a sender-supplied name to a single
// path component the browser can save as-is. It drops any directory
// part, replaces invalid UTF-8, control characters and invisible format
// characters (including bidi overrides that disguise an extension) with
// "_", trims the spaces and dots that hide or mangle a name, and caps the
// length without splitting a UTF-8 sequence or losing the extension.
func sanitiseAttachmentFilename(filename string) string {
	if i := strings.LastIndexAny(filename, `/\`); i >= 0 {
		filename = filename[i+1:]
	}
	var b strings.Builder
	b.Grow(len(filename))
	for i := 0; i < len(filename); {
		r, size := utf8.DecodeRuneInString(filename[i:])
		i += size
		switch {
		case r == utf8.RuneError && size == 1:
			// An invalid byte, not a literal U+FFFD.
			b.WriteByte('_')
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	name := strings.Trim(b.String(), " .")
	if name == "" {
		return "attachment"
	}
	if len(name) <= maxAttachmentFilenameBytes {
		return name
	}
	ext := path.Ext(name)
	if len(ext) > maxKeptExtensionBytes {
		ext = ""
	}
	return truncateUTF8(strings.TrimSuffix(name, ext), maxAttachmentFilenameBytes-len(ext)) + ext
}

// truncateUTF8 cuts s to at most n bytes on a rune boundary.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// asciiFilenameFallback renders name for the quoted filename= parameter
// older clients read. Non-ASCII bytes and the characters that break or
// change a quoted-string (quote, backslash) or that some browsers decode
// (percent) or split on (semicolon) become "_".
func asciiFilenameFallback(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' || r == '%' || r == ';' {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// encodeRFC8187 percent-encodes s as an RFC 8187 ext-value body: every
// byte outside attr-char is written as %XX.
func encodeRFC8187(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s) * 3)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isRFC8187AttrChar(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

func isRFC8187AttrChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$&+-.^_`|~", c) >= 0
}
