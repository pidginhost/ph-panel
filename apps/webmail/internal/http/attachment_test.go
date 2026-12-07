package http

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	nethttp "net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
)

const testAttachmentMailbox = "mbox-AbCdEf012_-9"

// wantAttachmentCSP is spelled out rather than referencing the package
// constant so a weakened policy fails here instead of passing silently.
const wantAttachmentCSP = "sandbox; default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

type attachmentFetchCall struct {
	accountID   uuid.UUID
	mailboxID   string
	uidvalidity uint32
	uid         uint32
	part        int
}

// fakeAttachmentFetcher serves one canned part. body is wrapped in a
// counting reader so tests can assert how much of the source the handler
// consumed.
type fakeAttachmentFetcher struct {
	mu    sync.Mutex
	meta  mailclient.AttachmentMeta
	body  func() io.Reader
	err   error
	calls []attachmentFetchCall
	read  int64
	fnErr error
	done  chan struct{}
}

func (f *fakeAttachmentFetcher) StreamAttachment(_ context.Context, accountID uuid.UUID, mailboxID string, uidvalidity, uid uint32, part int, fn func(mailclient.AttachmentMeta, io.Reader) error) error {
	f.mu.Lock()
	f.calls = append(f.calls, attachmentFetchCall{accountID: accountID, mailboxID: mailboxID, uidvalidity: uidvalidity, uid: uid, part: part})
	f.mu.Unlock()
	if f.done != nil {
		defer close(f.done)
	}
	if f.err != nil {
		return f.err
	}
	src := &countingReader{r: f.body()}
	err := fn(f.meta, src)
	f.mu.Lock()
	f.read = src.n
	f.fnErr = err
	f.mu.Unlock()
	return err
}

func (f *fakeAttachmentFetcher) snapshot() ([]attachmentFetchCall, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]attachmentFetchCall(nil), f.calls...), f.read, f.fnErr
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func staticBody(b []byte) func() io.Reader {
	return func() io.Reader { return bytes.NewReader(b) }
}

func injectSession(s session.Session) func(nethttp.Handler) nethttp.Handler {
	return func(next nethttp.Handler) nethttp.Handler {
		return nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
			next.ServeHTTP(w, withSession(r, s))
		})
	}
}

func attachmentTestRouter(f AttachmentFetcher, s session.Session, securityMW func(nethttp.Handler) nethttp.Handler) nethttp.Handler {
	return NewRouter(RouterDeps{
		SecurityMW: securityMW,
		SessionMW:  injectSession(s),
		CSRFMW:     CSRFMiddleware(),
		Attachment: HandleAttachment(AttachmentHandlerConfig{
			Fetcher:          f,
			MaxBytes:         MaxAttachmentDownloadBytes,
			WriteIdleTimeout: attachmentWriteIdleTimeout,
		}),
	})
}

// TestHandleAttachmentServesActiveContentAsInertDownload is the stored-XSS
// guard. HTML, SVG and XML attachments come from untrusted senders and
// would run script on the webmail origin if rendered, so the response
// carries exactly the safe header set: octet-stream, a forced download,
// nosniff, a sandboxing CSP and no caching.
func TestHandleAttachmentServesActiveContentAsInertDownload(t *testing.T) {
	tests := []struct {
		name            string
		meta            mailclient.AttachmentMeta
		body            string
		wantDisposition string
	}{
		{
			name:            "html attachment",
			meta:            mailclient.AttachmentMeta{Filename: "invoice.html", ContentType: "text/html"},
			body:            "<!DOCTYPE html><html><script>fetch('/api/rpc')</script></html>",
			wantDisposition: `attachment; filename="invoice.html"; filename*=UTF-8''invoice.html`,
		},
		{
			name:            "svg attachment",
			meta:            mailclient.AttachmentMeta{Filename: "logo.svg", ContentType: "image/svg+xml"},
			body:            `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(document.cookie)"></svg>`,
			wantDisposition: `attachment; filename="logo.svg"; filename*=UTF-8''logo.svg`,
		},
		{
			name:            "xhtml attachment",
			meta:            mailclient.AttachmentMeta{Filename: "page.xhtml", ContentType: "application/xhtml+xml"},
			body:            `<html xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></html>`,
			wantDisposition: `attachment; filename="page.xhtml"; filename*=UTF-8''page.xhtml`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sess := newTestSession()
			fetcher := &fakeAttachmentFetcher{meta: tt.meta, body: staticBody([]byte(tt.body))}
			router := attachmentTestRouter(fetcher, sess, nil)

			req := httptest.NewRequest(nethttp.MethodGet, "/api/attachment/"+testAttachmentMailbox+"/42/7/3", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != nethttp.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			want := nethttp.Header{
				"Content-Type":            {"application/octet-stream"},
				"Content-Disposition":     {tt.wantDisposition},
				"X-Content-Type-Options":  {"nosniff"},
				"Content-Security-Policy": {wantAttachmentCSP},
				"Cache-Control":           {"private, no-store"},
			}
			assertExactHeaders(t, rec.Result().Header, want)
			if rec.Body.String() != tt.body {
				t.Fatalf("body = %q, want the attachment bytes unchanged", rec.Body.String())
			}
			calls, _, _ := fetcher.snapshot()
			if len(calls) != 1 {
				t.Fatalf("fetcher calls = %d, want 1", len(calls))
			}
			wantCall := attachmentFetchCall{accountID: sess.EmailAccountID, mailboxID: testAttachmentMailbox, uidvalidity: 42, uid: 7, part: 3}
			if calls[0] != wantCall {
				t.Fatalf("fetch call = %+v, want %+v", calls[0], wantCall)
			}
		})
	}
}

func assertExactHeaders(t *testing.T, got, want nethttp.Header) {
	t.Helper()
	for key, values := range want {
		if g := got.Values(key); len(g) != len(values) || strings.Join(g, "\n") != strings.Join(values, "\n") {
			t.Errorf("header %s = %q, want %q", key, g, values)
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("unexpected header %s = %q", key, got.Values(key))
		}
	}
}

// TestHandleAttachmentReplacesSPASecurityPolicy mounts the production
// security middleware in front of the handler. The SPA policy it sets
// must be replaced, not joined, so the download carries exactly one CSP
// and it is the sandboxing one.
func TestHandleAttachmentReplacesSPASecurityPolicy(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{
		meta: mailclient.AttachmentMeta{Filename: "a.html", ContentType: "text/html"},
		body: staticBody([]byte("<script>alert(1)</script>")),
	}
	router := attachmentTestRouter(fetcher, newTestSession(), SecurityHeaders("https://panel.example.test"))

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(nethttp.MethodGet, "/api/attachment/"+testAttachmentMailbox+"/42/7/3", nil))

	if rec.Code != nethttp.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	h := rec.Result().Header
	if got := h.Values("Content-Security-Policy"); len(got) != 1 || got[0] != wantAttachmentCSP {
		t.Fatalf("Content-Security-Policy = %q, want only %q", got, wantAttachmentCSP)
	}
	if got := h.Values("X-Content-Type-Options"); len(got) != 1 || got[0] != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := h.Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
		t.Fatalf("Cross-Origin-Resource-Policy = %q, want same-origin", got)
	}
	if got := h.Get("Content-Type"); got != "application/octet-stream" {
		t.Fatalf("Content-Type = %q", got)
	}
}

// TestAttachmentContentTypeAllowlist pins the labelling policy: only a
// short list of passive types keeps its label, and only when the bytes
// sniff as that type. Everything else, including every markup or script
// type, is served as application/octet-stream.
func TestAttachmentContentTypeAllowlist(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	jpeg := []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00")
	gif := []byte("GIF89a\x01\x00\x01\x00")
	webp := []byte("RIFF\x24\x00\x00\x00WEBPVP8 ")
	pdf := []byte("%PDF-1.7\n")
	html := []byte("<!DOCTYPE html><html><body><script>alert(1)</script>")
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)

	tests := []struct {
		declared string
		body     []byte
		want     string
	}{
		{"image/png", png, "image/png"},
		{"IMAGE/PNG", png, "image/png"},
		{"image/jpeg", jpeg, "image/jpeg"},
		{"image/gif", gif, "image/gif"},
		{"image/webp", webp, "image/webp"},
		{"application/pdf", pdf, "application/pdf"},
		{"text/plain", []byte("hello\n"), "text/plain"},
		{"text/plain; charset=iso-8859-1", []byte("caf\xe9\n"), "text/plain"},

		{"image/png", html, "application/octet-stream"},
		{"application/pdf", png, "application/octet-stream"},
		{"text/plain", html, "application/octet-stream"},
		{"text/plain", nil, "application/octet-stream"},

		{"text/html", html, "application/octet-stream"},
		{"application/xhtml+xml", html, "application/octet-stream"},
		{"image/svg+xml", svg, "application/octet-stream"},
		{"text/xml", svg, "application/octet-stream"},
		{"application/xml", svg, "application/octet-stream"},
		{"application/rss+xml", svg, "application/octet-stream"},
		{"text/javascript", []byte("alert(1)"), "application/octet-stream"},
		{"application/javascript", []byte("alert(1)"), "application/octet-stream"},
		{"application/x-msdownload", []byte("MZ\x90\x00"), "application/octet-stream"},
		{"multipart/x-mixed-replace", html, "application/octet-stream"},
		{"application/octet-stream", png, "application/octet-stream"},
		{"", png, "application/octet-stream"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/%q", tt.declared, tt.body), func(t *testing.T) {
			if got := attachmentContentType(tt.declared, tt.body); got != tt.want {
				t.Fatalf("attachmentContentType(%q) = %q, want %q", tt.declared, got, tt.want)
			}
		})
	}
}

// TestAttachmentContentDisposition pins the RFC 6266 header built from
// the untrusted filename: always "attachment", an ASCII fallback with no
// quote or escape hazards, and an RFC 8187 filename* that round-trips the
// sanitised UTF-8 name.
func TestAttachmentContentDisposition(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "report.pdf", `attachment; filename="report.pdf"; filename*=UTF-8''report.pdf`},
		{"utf-8", "Résumé 2026.pdf", `attachment; filename="R_sum_ 2026.pdf"; filename*=UTF-8''R%C3%A9sum%C3%A9%202026.pdf`},
		{"quote", `quote"d.txt`, `attachment; filename="quote_d.txt"; filename*=UTF-8''quote%22d.txt`},
		{"percent", "100%.txt", `attachment; filename="100_.txt"; filename*=UTF-8''100%25.txt`},
		{"semicolon", "semi;colon.txt", `attachment; filename="semi_colon.txt"; filename*=UTF-8''semi%3Bcolon.txt`},
		{"unix path", "../../etc/passwd", `attachment; filename="passwd"; filename*=UTF-8''passwd`},
		{"windows path", `C:\Users\x\evil.exe`, `attachment; filename="evil.exe"; filename*=UTF-8''evil.exe`},
		{"header injection", "a\r\nSet-Cookie: x=y.txt", `attachment; filename="a__Set-Cookie: x=y.txt"; filename*=UTF-8''a__Set-Cookie%3A%20x%3Dy.txt`},
		{"bidi override", "invoice\u202etxt.exe", `attachment; filename="invoice_txt.exe"; filename*=UTF-8''invoice_txt.exe`},
		{"invalid utf-8", "\xff\xfe.txt", `attachment; filename="__.txt"; filename*=UTF-8''__.txt`},
		{"padding", "  name.txt. ", `attachment; filename="name.txt"; filename*=UTF-8''name.txt`},
		{"hidden file", ".bashrc", `attachment; filename="bashrc"; filename*=UTF-8''bashrc`},
		{"empty", "", `attachment; filename="attachment"; filename*=UTF-8''attachment`},
		{"dot-dot", "..", `attachment; filename="attachment"; filename*=UTF-8''attachment`},
		{"only separators", "/", `attachment; filename="attachment"; filename*=UTF-8''attachment`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := attachmentContentDisposition(tt.in); got != tt.want {
				t.Fatalf("attachmentContentDisposition(%q)\n got %s\nwant %s", tt.in, got, tt.want)
			}
		})
	}
}

// TestSanitiseAttachmentFilenameCapsLength keeps long names within the
// 255-byte limit common filesystems enforce, without splitting a UTF-8
// sequence and without losing the extension the OS opens the file by.
func TestSanitiseAttachmentFilenameCapsLength(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		wantExt string
	}{
		{"ascii", strings.Repeat("a", 300) + ".pdf", ".pdf"},
		{"multibyte", strings.Repeat("é", 200) + ".txt", ".txt"},
		{"no extension", strings.Repeat("ü", 300), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sanitiseAttachmentFilename(tt.in)
			if len(got) > maxAttachmentFilenameBytes {
				t.Fatalf("len = %d bytes, want <= %d", len(got), maxAttachmentFilenameBytes)
			}
			if len(got) < maxAttachmentFilenameBytes-utf8.UTFMax {
				t.Fatalf("len = %d bytes, truncated far more than needed", len(got))
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result %q is not valid UTF-8", got)
			}
			if !strings.HasSuffix(got, tt.wantExt) {
				t.Fatalf("result %q lost extension %q", got, tt.wantExt)
			}
		})
	}
}

// TestHandleAttachmentRejectsBadPaths covers every path segment. A value
// that is not the exact shape Email/get emits is refused before the
// session's mailbox is touched.
func TestHandleAttachmentRejectsBadPaths(t *testing.T) {
	good := map[string]string{"mailbox": testAttachmentMailbox, "uv": "42", "uid": "7", "part": "3"}
	tests := []struct {
		field string
		value string
	}{
		{"part", "0"},
		{"part", "01"},
		{"part", "1.2"},
		{"part", "-1"},
		{"part", "+1"},
		{"part", "a"},
		{"part", "1a"},
		{"part", "1000000"},
		{"part", "%201"},
		{"uid", "0"},
		{"uid", "007"},
		{"uid", "abc"},
		{"uid", "4294967296"},
		{"uid", "-1"},
		{"uv", "0"},
		{"uv", "4294967296"},
		{"uv", "1e3"},
		{"mailbox", "INBOX"},
		{"mailbox", "mbox-short"},
		{"mailbox", "mbox-AbCdEf012_-9x"},
		{"mailbox", "mbox-AbCdEf012.-9"},
		{"mailbox", "mbox-AbCdEf012%2F9"},
		{"mailbox", "%2e%2e"},
	}
	for _, tt := range tests {
		t.Run(tt.field+"="+tt.value, func(t *testing.T) {
			seg := map[string]string{}
			for k, v := range good {
				seg[k] = v
			}
			seg[tt.field] = tt.value
			fetcher := &fakeAttachmentFetcher{body: staticBody(nil)}
			router := attachmentTestRouter(fetcher, newTestSession(), nil)
			path := "/api/attachment/" + seg["mailbox"] + "/" + seg["uv"] + "/" + seg["uid"] + "/" + seg["part"]

			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(nethttp.MethodGet, path, nil))

			if rec.Code != nethttp.StatusBadRequest {
				t.Fatalf("GET %s status = %d, want 400", path, rec.Code)
			}
			if got := rec.Header().Get("Content-Disposition"); got != "" {
				t.Fatalf("error response carried Content-Disposition %q", got)
			}
			if calls, _, _ := fetcher.snapshot(); len(calls) != 0 {
				t.Fatalf("fetcher called %d times for a rejected path", len(calls))
			}
		})
	}
}

// TestHandleAttachmentMapsNotFound: any tuple the session's own mailbox
// cannot resolve is a plain 404 with no attachment headers.
func TestHandleAttachmentMapsNotFound(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{err: fmt.Errorf("mail/adapter: %w: unknown mailbox", ErrAttachmentNotFound)}
	router := attachmentTestRouter(fetcher, newTestSession(), nil)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(nethttp.MethodGet, "/api/attachment/"+testAttachmentMailbox+"/42/7/3", nil))

	if rec.Code != nethttp.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/problem+json" {
		t.Fatalf("Content-Type = %q, want problem+json", got)
	}
	if got := rec.Header().Get("Content-Disposition"); got != "" {
		t.Fatalf("404 carried Content-Disposition %q", got)
	}
	if strings.Contains(rec.Body.String(), "unknown mailbox") {
		t.Fatalf("404 body leaks the internal cause: %s", rec.Body.String())
	}
}

// TestHandleAttachmentMapsUpstreamFailure: an IMAP failure before any
// byte is sent becomes a generic 502 that does not echo the error, which
// can carry folder names.
func TestHandleAttachmentMapsUpstreamFailure(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{err: errors.New(`imap select "Private/Board": connection reset`)}
	router := attachmentTestRouter(fetcher, newTestSession(), nil)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(nethttp.MethodGet, "/api/attachment/"+testAttachmentMailbox+"/42/7/3", nil))

	if rec.Code != nethttp.StatusBadGateway {
		t.Fatalf("status = %d, want 502", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "Private/Board") {
		t.Fatalf("502 body leaks the upstream error: %s", rec.Body.String())
	}
}

// TestHandleAttachmentRequiresSession: without a session there is no
// mailbox to read, so the handler refuses before calling the fetcher.
func TestHandleAttachmentRequiresSession(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{body: staticBody([]byte("x"))}
	h := HandleAttachment(AttachmentHandlerConfig{Fetcher: fetcher, MaxBytes: 1024, WriteIdleTimeout: time.Second})
	router := NewRouter(RouterDeps{Attachment: h})

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(nethttp.MethodGet, "/api/attachment/"+testAttachmentMailbox+"/42/7/3", nil))

	if rec.Code != nethttp.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if calls, _, _ := fetcher.snapshot(); len(calls) != 0 {
		t.Fatalf("fetcher called without a session")
	}
}

// TestAttachmentDownloadPathMatchesRoute proves the URL Email/get hands
// the SPA is the URL the router serves, with every segment arriving at
// the fetcher intact.
func TestAttachmentDownloadPathMatchesRoute(t *testing.T) {
	path := AttachmentDownloadPath(testAttachmentMailbox, 4294967295, 12, "3")
	if want := "/api/attachment/" + testAttachmentMailbox + "/4294967295/12/3"; path != want {
		t.Fatalf("AttachmentDownloadPath = %q, want %q", path, want)
	}
	sess := newTestSession()
	fetcher := &fakeAttachmentFetcher{
		meta: mailclient.AttachmentMeta{Filename: "a.pdf", ContentType: "application/pdf"},
		body: staticBody([]byte("%PDF-1.7\n")),
	}
	router := attachmentTestRouter(fetcher, sess, nil)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(nethttp.MethodGet, path, nil))

	if rec.Code != nethttp.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	calls, _, _ := fetcher.snapshot()
	want := attachmentFetchCall{accountID: sess.EmailAccountID, mailboxID: testAttachmentMailbox, uidvalidity: 4294967295, uid: 12, part: 3}
	if len(calls) != 1 || calls[0] != want {
		t.Fatalf("fetch calls = %+v, want [%+v]", calls, want)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/pdf" {
		t.Fatalf("Content-Type = %q, want application/pdf", got)
	}
}

func attachmentTestServer(t *testing.T, fetcher AttachmentFetcher, maxBytes int64, idle time.Duration) *httptest.Server {
	t.Helper()
	h := HandleAttachment(AttachmentHandlerConfig{Fetcher: fetcher, MaxBytes: maxBytes, WriteIdleTimeout: idle})
	router := NewRouter(RouterDeps{SessionMW: injectSession(newTestSession()), Attachment: h})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)
	return srv
}

// TestHandleAttachmentBoundsOversizeParts: a part larger than the cap is
// cut off at the cap and the response is aborted, so the browser reports
// a failed download instead of saving a silently truncated file. The
// handler also stops reading the source one byte past the cap rather
// than draining the whole oversize part.
func TestHandleAttachmentBoundsOversizeParts(t *testing.T) {
	const maxBytes = 4096
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	for _, size := range []int{maxBytes + 1, len(payload)} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			fetcher := &fakeAttachmentFetcher{
				meta: mailclient.AttachmentMeta{Filename: "big.bin", ContentType: "application/octet-stream"},
				body: staticBody(payload[:size]),
				done: make(chan struct{}),
			}
			srv := attachmentTestServer(t, fetcher, maxBytes, 5*time.Second)

			resp, err := srv.Client().Get(srv.URL + "/api/attachment/" + testAttachmentMailbox + "/42/7/3")
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			got, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr == nil {
				t.Fatalf("read %d bytes with no error; an oversize download must be aborted", len(got))
			}
			if len(got) > maxBytes {
				t.Fatalf("client received %d bytes, cap is %d", len(got), maxBytes)
			}
			if !bytes.Equal(got, payload[:len(got)]) {
				t.Fatal("received bytes are not a prefix of the attachment")
			}
			<-fetcher.done
			_, read, fnErr := fetcher.snapshot()
			if read > maxBytes+1 {
				t.Fatalf("handler read %d source bytes, want at most cap+1 (%d)", read, maxBytes+1)
			}
			if !errors.Is(fnErr, errAttachmentTooLarge) {
				t.Fatalf("callback error = %v, want errAttachmentTooLarge", fnErr)
			}
		})
	}
}

// TestHandleAttachmentServesPartAtExactCap is the boundary twin of the
// oversize test: a part of exactly the cap is delivered whole.
func TestHandleAttachmentServesPartAtExactCap(t *testing.T) {
	const maxBytes = 4096
	payload := bytes.Repeat([]byte("x"), maxBytes)
	fetcher := &fakeAttachmentFetcher{
		meta: mailclient.AttachmentMeta{Filename: "exact.bin", ContentType: "application/octet-stream"},
		body: staticBody(payload),
	}
	srv := attachmentTestServer(t, fetcher, maxBytes, 5*time.Second)

	resp, err := srv.Client().Get(srv.URL + "/api/attachment/" + testAttachmentMailbox + "/42/7/3")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	got, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if resp.StatusCode != nethttp.StatusOK || !bytes.Equal(got, payload) {
		t.Fatalf("status = %d, got %d bytes, want the %d-byte part", resp.StatusCode, len(got), len(payload))
	}
}

// endlessReader yields bytes forever; the handler must stop on its own.
type endlessReader struct{}

func (endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'z'
	}
	return len(p), nil
}

// TestHandleAttachmentGivesUpOnStalledClient: the download holds the
// session's IMAP connection while it streams, so a client that stops
// reading must not pin it. Once writes stall past the idle timeout the
// handler returns and releases the connection.
func TestHandleAttachmentGivesUpOnStalledClient(t *testing.T) {
	fetcher := &fakeAttachmentFetcher{
		meta: mailclient.AttachmentMeta{Filename: "stall.bin", ContentType: "application/octet-stream"},
		body: func() io.Reader { return endlessReader{} },
		done: make(chan struct{}),
	}
	srv := attachmentTestServer(t, fetcher, 1<<40, 200*time.Millisecond)

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close() //nolint:errcheck // test cleanup
	if _, err := fmt.Fprintf(conn, "GET /api/attachment/%s/42/7/3 HTTP/1.1\r\nHost: test\r\n\r\n", testAttachmentMailbox); err != nil {
		t.Fatalf("write request: %v", err)
	}
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(status, "200") {
		t.Fatalf("status line = %q, err = %v", status, err)
	}
	// Stop reading. The server fills the socket buffers, then stalls.

	select {
	case <-fetcher.done:
	case <-time.After(20 * time.Second):
		t.Fatal("handler still streaming to a client that stopped reading")
	}
	_, _, fnErr := fetcher.snapshot()
	if fnErr == nil || errors.Is(fnErr, errAttachmentTooLarge) {
		t.Fatalf("callback error = %v, want a write timeout", fnErr)
	}
}
