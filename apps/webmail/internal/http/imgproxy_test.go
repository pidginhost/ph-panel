package http

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/require"
)

// --- isBlockedIP -----------------------------------------------------

// TestIsBlockedIPLoopback verifies 127.0.0.1 and ::1 are refused.
func TestIsBlockedIPLoopback(t *testing.T) {
	if !isBlockedIP(net.ParseIP("127.0.0.1")) {
		t.Error("127.0.0.1 should be blocked")
	}
	if !isBlockedIP(net.ParseIP("::1")) {
		t.Error("::1 should be blocked")
	}
}

// TestIsBlockedIPPrivateRanges verifies RFC 1918 and RFC 4193 ranges
// are refused. The package's blocklist relies on net.IP.IsPrivate.
func TestIsBlockedIPPrivateRanges(t *testing.T) {
	for _, addr := range []string{
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"fd00::1", // RFC 4193 unique local
	} {
		if !isBlockedIP(net.ParseIP(addr)) {
			t.Errorf("%s should be blocked", addr)
		}
	}
}

// TestIsBlockedIPLinkLocal verifies 169.254/16 and fe80::/10 are
// refused.
func TestIsBlockedIPLinkLocal(t *testing.T) {
	for _, addr := range []string{"169.254.0.1", "fe80::1"} {
		if !isBlockedIP(net.ParseIP(addr)) {
			t.Errorf("%s should be blocked", addr)
		}
	}
}

// TestIsBlockedIPMulticastAndUnspecified verifies multicast and the
// 0.0.0.0/:: addresses are refused.
func TestIsBlockedIPMulticastAndUnspecified(t *testing.T) {
	for _, addr := range []string{
		"0.0.0.0",
		"::",
		"224.0.0.1",
		"ff02::1",
	} {
		if !isBlockedIP(net.ParseIP(addr)) {
			t.Errorf("%s should be blocked", addr)
		}
	}
}

// TestIsBlockedIPv4MappedLoopback verifies the ::ffff:127.0.0.1 form
// is also blocked: a resolver returning the mapped form must not slip
// past the v4 predicate.
func TestIsBlockedIPv4MappedLoopback(t *testing.T) {
	ip := net.ParseIP("::ffff:127.0.0.1")
	if !isBlockedIP(ip) {
		t.Errorf("%s should be blocked", ip)
	}
}

// TestIsBlockedIPPublicAllowed verifies a public address (example.com
// at the time the test was written) is not blocked. We use a literal
// IP rather than calling the resolver so the test is offline.
func TestIsBlockedIPPublicAllowed(t *testing.T) {
	for _, addr := range []string{"93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"} {
		if isBlockedIP(net.ParseIP(addr)) {
			t.Errorf("public IP %s should be allowed", addr)
		}
	}
}

// TestIsBlockedIPSpecialUseRanges verifies non-RFC1918 addresses that
// are still not public Internet destinations are refused for SSRF.
func TestIsBlockedIPSpecialUseRanges(t *testing.T) {
	for _, addr := range []string{
		"100.64.0.1",    // carrier-grade NAT
		"198.18.0.1",    // benchmark network
		"203.0.113.10",  // documentation network
		"2001:db8::123", // IPv6 documentation network
		// IPv6 outside global unicast, and NAT64 spellings of internal
		// IPv4 hosts. These were reachable through the proxy.
		"::127.0.0.1",
		"fec0::1",
		"3fff::1",
		"5f00::1",
		"100:0:0:1::1",
		"64:ff9b::7f00:1",
		"64:ff9b::a9fe:a9fe",
	} {
		if !isBlockedIP(net.ParseIP(addr)) {
			t.Errorf("%s should be blocked", addr)
		}
	}
}

// TestIsBlockedIPNil verifies a nil IP is treated as blocked.
func TestIsBlockedIPNil(t *testing.T) {
	if !isBlockedIP(nil) {
		t.Error("nil IP should be blocked")
	}
}

// --- isPrivateOrLocal (resolver-backed) ------------------------------

// TestIsPrivateOrLocalLoopback verifies the resolver-backed predicate
// blocks "localhost" via DNS lookup. localhost resolves to 127.0.0.1
// on every supported test host.
func TestIsPrivateOrLocalLoopback(t *testing.T) {
	if !isPrivateOrLocal("localhost") {
		t.Fatal("localhost should be blocked")
	}
}

// TestIsPrivateOrLocalEmptyHost verifies an empty host is treated as
// blocked.
func TestIsPrivateOrLocalEmptyHost(t *testing.T) {
	if !isPrivateOrLocal("") {
		t.Fatal("empty host should be blocked")
	}
}

// --- validateImageURL ------------------------------------------------

// TestValidateImageURLAcceptsHTTPS verifies a normal https URL passes
// the pre-flight URL check.
func TestValidateImageURLAcceptsHTTPS(t *testing.T) {
	u, _ := url.Parse("https://example.com/img.png")
	if err := validateImageURL(u); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
}

// TestValidateImageURLRestrictsPorts verifies only the web ports pass. A
// remote image on any port would let a sender, or the reader, use the
// proxy to probe what listens on a host it can reach.
func TestValidateImageURLRestrictsPorts(t *testing.T) {
	for _, raw := range []string{"https://example.com/img.png", "https://example.com:443/img.png", "https://example.com:80/img.png"} {
		u, _ := url.Parse(raw)
		if err := validateImageURL(u); err != nil {
			t.Errorf("%s: unexpected err: %v", raw, err)
		}
	}
	for _, raw := range []string{"https://example.com:22/img.png", "https://example.com:8443/img.png", "https://example.com:0/img.png", "https://example.com:99999/img.png"} {
		u, _ := url.Parse(raw)
		if err := validateImageURL(u); err == nil {
			t.Errorf("%s should be rejected", raw)
		}
	}
}

// TestValidateImageURLRejectsHTTP verifies http:// URLs are refused.
func TestValidateImageURLRejectsHTTP(t *testing.T) {
	u, _ := url.Parse("http://example.com/img.png")
	if err := validateImageURL(u); err == nil {
		t.Fatal("http:// should be refused")
	}
}

// TestValidateImageURLRejectsFile verifies non-http(s) schemes are
// refused.
func TestValidateImageURLRejectsFile(t *testing.T) {
	for _, raw := range []string{
		"file:///etc/passwd",
		"ftp://example.com/x",
		"javascript:alert(1)",
		"data:image/png;base64,AAAA",
	} {
		u, _ := url.Parse(raw)
		if err := validateImageURL(u); err == nil {
			t.Errorf("%s should be refused", raw)
		}
	}
}

// TestValidateImageURLRejectsFragment verifies URLs with a #fragment
// are refused.
func TestValidateImageURLRejectsFragment(t *testing.T) {
	u, _ := url.Parse("https://example.com/img.png#section")
	if err := validateImageURL(u); err == nil {
		t.Fatal("URL with fragment should be refused")
	}
}

// TestValidateImageURLRejectsUserinfo verifies URLs that embed
// userinfo are refused.
func TestValidateImageURLRejectsUserinfo(t *testing.T) {
	u, _ := url.Parse("https://user:pass@example.com/img.png")
	if err := validateImageURL(u); err == nil {
		t.Fatal("URL with userinfo should be refused")
	}
}

// --- Handle (integration with stubbed resolver + dialer) -------------

// stubResolver canned-resolves host names to a fixed list of IPs.
type stubResolver struct {
	table map[string][]net.IP
	err   error
}

func (s *stubResolver) LookupIP(_ context.Context, host string) ([]net.IP, error) {
	if s.err != nil {
		return nil, s.err
	}
	ips, ok := s.table[host]
	if !ok {
		return nil, errors.New("no such host")
	}
	return ips, nil
}

// dialFunc adapts a closure into the Dialer interface.
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func (f dialFunc) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return f(ctx, network, addr)
}

// TestImgProxyRequiresSession verifies the route is session-gated.
func TestImgProxyRequiresSession(t *testing.T) {
	p := NewImgProxy()
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u=https%3A%2F%2Fexample.com%2Fa.png", nil)
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusUnauthorized {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestImgProxyMissingU verifies an empty u= surfaces 400 problem+json.
func TestImgProxyMissingU(t *testing.T) {
	p := NewImgProxy()
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy", nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestImgProxyRejectsHTTPScheme verifies http:// is refused with 403.
func TestImgProxyRejectsHTTPScheme(t *testing.T) {
	p := NewImgProxy()
	target := "http://example.com/a.png"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusForbidden {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestImgProxyRejectsResolvedPrivate verifies a host that resolves to
// a private IP is refused before any TCP connect happens.
func TestImgProxyRejectsResolvedPrivate(t *testing.T) {
	resolver := &stubResolver{
		table: map[string][]net.IP{
			"example.com": {net.ParseIP("10.0.0.1")},
		},
	}
	dialCalled := false
	p := NewImgProxyWith(resolver, dialFunc(func(_ context.Context, _, _ string) (net.Conn, error) {
		dialCalled = true
		return nil, errors.New("should not dial")
	}), "", nil)
	target := "https://example.com/a.png"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusForbidden {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if dialCalled {
		t.Fatal("dialer should not have been called for a blocked host")
	}
}

// TestImgProxyDNSRebindUsesPinnedAddress verifies the dial target is
// the pre-flight-validated IP, not a later resolver answer. We arrange
// the stub to flip from a public IP to loopback; the second answer must
// never be used for this request.
func TestImgProxyDNSRebindUsesPinnedAddress(t *testing.T) {
	calls := 0
	resolver := stubFlipResolver{
		ips: [][]net.IP{
			{net.ParseIP("93.184.216.34")}, // first call (pre-flight): public
			{net.ParseIP("127.0.0.1")},     // would be private if re-resolved
		},
		count: &calls,
	}
	var dialAddr string
	p := NewImgProxyWith(resolver, dialFunc(func(_ context.Context, _, addr string) (net.Conn, error) {
		dialAddr = addr
		return nil, errors.New("dial failed")
	}), "", nil)
	target := "https://example.com/a.png"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusBadGateway {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if calls != 1 {
		t.Fatalf("resolver calls=%d want 1 pinned lookup", calls)
	}
	if !strings.Contains(dialAddr, "93.184.216.34") {
		t.Fatalf("dial address=%q want pinned public address", dialAddr)
	}
}

// stubFlipResolver returns a different list of IPs each call from the
// front of its slice. Tests use it to simulate DNS rebinding.
type stubFlipResolver struct {
	ips   [][]net.IP
	count *int
}

func (s stubFlipResolver) LookupIP(_ context.Context, _ string) ([]net.IP, error) {
	idx := *s.count
	*s.count++
	if idx >= len(s.ips) {
		return s.ips[len(s.ips)-1], nil
	}
	return s.ips[idx], nil
}

// TestImgProxyRejectsNonImageContentType verifies an upstream that
// returns text/html is refused with 415.
func TestImgProxyRejectsNonImageContentType(t *testing.T) {
	p := newImgProxyResponse(nethttp.StatusOK, "text/html", []byte("<h1>not an image</h1>"), nil)
	target := "https://example.com/a.png"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusUnsupportedMediaType {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestImgProxySniffsDisguisedHTML verifies an upstream cannot label
// HTML as image/png and get same-origin active content through.
func TestImgProxySniffsDisguisedHTML(t *testing.T) {
	p := newImgProxyResponse(nethttp.StatusOK, "image/png", []byte("<!doctype html><script>alert(1)</script>"), nil)
	target := "https://example.com/a.png"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusUnsupportedMediaType {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestImgProxyRejectsSVG verifies active XML-backed image types are
// refused even though they live under the image/* top-level type.
func TestImgProxyRejectsSVG(t *testing.T) {
	p := newImgProxyResponse(nethttp.StatusOK, "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), nil)
	target := "https://example.com/a.svg"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusUnsupportedMediaType {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestImgProxyRejectsRedirect verifies upstream 3xx responses are
// refused. CheckRedirect prevents the client from auto-following, and
// the handler converts the lingering 3xx into 502.
func TestImgProxyRejectsRedirect(t *testing.T) {
	p := newImgProxyResponse(nethttp.StatusFound, "", nil, map[string]string{
		"Location": "https://example.com/elsewhere",
	})
	target := "https://example.com/a.png"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusBadGateway {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestImgProxyHappyPath checks the detected type and caching headers.
func TestImgProxyHappyPath(t *testing.T) {
	body := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	p := newImgProxyResponse(nethttp.StatusOK, "image/png", body, nil)
	target := "https://example.com/a.png"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "image/png" {
		t.Errorf("Content-Type=%q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != imgProxyCacheControl {
		t.Errorf("Cache-Control=%q", got)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("nosniff missing: %q", got)
	}
	if !strings.HasPrefix(w.Body.String(), "\x89PNG") {
		t.Errorf("body mismatch")
	}
}

// TestImgProxyRefusesTypeList verifies an upstream cannot smuggle a
// second media type after the image one: browsers take the last type
// of a comma list, so "image/png, text/html" would render as HTML.
func TestImgProxyRefusesTypeList(t *testing.T) {
	for _, ct := range []string{"image/png, text/html", "image/png,text/javascript", "image/png;a=b, text/html"} {
		p := newImgProxyResponse(nethttp.StatusOK, ct, []byte("GIF89a<script>alert(1)</script>"), nil)
		req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape("https://example.com/a.png"), nil)
		req = withSession(req, newTestSession())
		w := httptest.NewRecorder()
		p.Handle(w, req)
		if w.Code != nethttp.StatusUnsupportedMediaType {
			t.Fatalf("%q: status=%d Content-Type=%q", ct, w.Code, w.Header().Get("Content-Type"))
		}
	}
}

func TestImgProxyContentTypeFields(t *testing.T) {
	body := []byte("GIF89a\x01\x00\x01\x00")
	for _, tc := range []struct {
		name   string
		fields []string
		status int
	}{
		{"absent", nil, nethttp.StatusOK},
		{"quoted comma", []string{`image/gif; name="one,two.gif"`}, nethttp.StatusOK},
		{"empty", []string{""}, nethttp.StatusUnsupportedMediaType},
		{"repeated", []string{"image/gif", "image/gif"}, nethttp.StatusUnsupportedMediaType},
		{"conflicting", []string{"image/gif", "text/plain"}, nethttp.StatusUnsupportedMediaType},
		{"empty first", []string{"", "image/gif"}, nethttp.StatusUnsupportedMediaType},
		{"wildcard", []string{"image/*"}, nethttp.StatusUnsupportedMediaType},
		{"wildcard with suffix", []string{"image/*+zip"}, nethttp.StatusUnsupportedMediaType},
		{"invalid HTTP subtype", []string{"image/{gif}"}, nethttp.StatusUnsupportedMediaType},
		{"malformed parameter", []string{"image/gif; name"}, nethttp.StatusUnsupportedMediaType},
		{"non-image", []string{"text/plain"}, nethttp.StatusUnsupportedMediaType},
		{"XML image", []string{"image/svg+xml"}, nethttp.StatusUnsupportedMediaType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := nethttp.Header{"Content-Type": tc.fields}
			p := newImgProxyStream(nethttp.StatusOK, headers, bytes.NewReader(body))
			req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u=https://example.com/a.gif", nil)
			w := httptest.NewRecorder()
			p.Handle(w, withSession(req, newTestSession()))
			require.Equal(t, tc.status, w.Code)
			if tc.status == nethttp.StatusOK {
				require.Equal(t, "image/gif", w.Header().Get("Content-Type"))
				require.Equal(t, body, w.Body.Bytes())
			} else {
				require.Equal(t, "application/problem+json", w.Header().Get("Content-Type"))
				require.Contains(t, w.Body.String(), problemImgNotImage)
			}
		})
	}
}

func TestImgProxyContentTypeBeforeBodyRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields []string
		status int
	}{
		{"non-image", []string{"text/plain"}, nethttp.StatusUnsupportedMediaType},
		{"XML image", []string{"image/svg+xml"}, nethttp.StatusUnsupportedMediaType},
		{"repeated", []string{"image/png", "image/png"}, nethttp.StatusUnsupportedMediaType},
		{"image", []string{"image/png"}, nethttp.StatusBadGateway},
		{"absent", nil, nethttp.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := nethttp.Header{"Content-Type": tc.fields}
			p := newImgProxyStream(nethttp.StatusOK, headers, iotest.ErrReader(errors.New("read failed")))
			req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u=https://example.com/a.png", nil)
			w := httptest.NewRecorder()
			p.Handle(w, withSession(req, newTestSession()))
			require.Equal(t, tc.status, w.Code)
			require.Equal(t, "application/problem+json", w.Header().Get("Content-Type"))
		})
	}
}

func TestImgProxyUnknownBinaryNeedsContentType(t *testing.T) {
	p := newImgProxyResponse(nethttp.StatusOK, "", []byte{0, 1, 2, 3}, nil)
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u=https://example.com/a.bin", nil)
	w := httptest.NewRecorder()
	p.Handle(w, withSession(req, newTestSession()))
	require.Equal(t, nethttp.StatusUnsupportedMediaType, w.Code)
	require.Contains(t, w.Body.String(), problemImgNotImage)
}

// TestImgProxyServesSniffedType verifies the response type comes from
// the bytes, never from the upstream header text.
func TestImgProxyServesSniffedType(t *testing.T) {
	p := newImgProxyResponse(nethttp.StatusOK, "image/png; x=y", []byte("GIF89a\x01\x00\x01\x00"), nil)
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape("https://example.com/a.png"), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "image/gif" {
		t.Errorf("Content-Type=%q, want image/gif", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); got != attachmentCSP {
		t.Errorf("Content-Security-Policy=%q, want %q", got, attachmentCSP)
	}
}

// TestImgProxyUnsniffableImageKeepsParsedType verifies an image format
// the sniffer does not know is served as the single parsed media type.
func TestImgProxyUnsniffableImageKeepsParsedType(t *testing.T) {
	p := newImgProxyResponse(nethttp.StatusOK, "Image/HEIC; q=1", []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c'}, nil)
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape("https://example.com/a.heic"), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Content-Type"); got != "image/heic" {
		t.Errorf("Content-Type=%q, want image/heic", got)
	}
}

// TestImgProxyResolveError verifies a DNS failure surfaces 502 (we
// distinguish "could not resolve" from "blocked address" only in the
// problem detail, not the status — both should be opaque from the
// SPA's perspective).
func TestImgProxyResolveError(t *testing.T) {
	p := NewImgProxyWith(&stubResolver{err: errors.New("dns down")}, dialFunc(func(_ context.Context, _, _ string) (net.Conn, error) {
		return nil, errors.New("should not dial")
	}), "", nil)
	target := "https://example.com/a.png"
	req := httptest.NewRequest(nethttp.MethodGet, "/api/img-proxy?u="+url.QueryEscape(target), nil)
	req = withSession(req, newTestSession())
	w := httptest.NewRecorder()
	p.Handle(w, req)
	if w.Code != nethttp.StatusBadGateway {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// roundTripFunc adapts a closure into http.RoundTripper.
type roundTripFunc func(*nethttp.Request) (*nethttp.Response, error)

func (f roundTripFunc) RoundTrip(req *nethttp.Request) (*nethttp.Response, error) {
	return f(req)
}

// newImgProxyResponse builds an ImgProxy whose resolver still passes
// the production SSRF pre-flight, but whose client returns an in-memory
// response. These tests cover response handling without depending on a
// local TCP listener, which is not available in every test sandbox.
func newImgProxyResponse(status int, contentType string, body []byte, extraHeaders map[string]string) *ImgProxy {
	header := nethttp.Header{}
	if contentType != "" {
		header.Set("Content-Type", contentType)
	}
	for k, v := range extraHeaders {
		header.Set(k, v)
	}
	return newImgProxyStream(status, header, bytes.NewReader(body))
}

func newImgProxyStream(status int, header nethttp.Header, body io.Reader) *ImgProxy {
	resolver := &stubResolver{
		table: map[string][]net.IP{
			"example.com": {net.ParseIP("8.8.8.8")},
		},
	}
	p := NewImgProxyWith(resolver, dialFunc(func(_ context.Context, _, _ string) (net.Conn, error) {
		return nil, errors.New("test RoundTripper should not dial")
	}), "", nil)
	p.client = &nethttp.Client{
		Transport: roundTripFunc(func(req *nethttp.Request) (*nethttp.Response, error) {
			return &nethttp.Response{
				StatusCode: status,
				Header:     header,
				Body:       io.NopCloser(body),
				Request:    req,
			}, nil
		}),
	}
	return p
}

// Compile-time check that the package exposes the IO ReadCloser type
// some tests rely on; this catches accidental imports being deleted.
var _ io.ReadCloser = (io.ReadCloser)(nil)
