// Remote image proxy for the webmail SPA.
//
// HTML mail commonly references external images via <img src="https://...">.
// The SPA never lets the browser fetch those URLs directly because:
//   - the request would leak the user's IP and User-Agent to the
//     sender's tracking pixel server;
//   - cookies for third-party origins could ride along on the request,
//     widening the cross-site tracking surface;
//   - the response could be a redirect chain into an attacker-
//     controlled internal address (DNS rebinding / SSRF).
//
// Instead, the SPA rewrites every external image to
// /api/img-proxy?u=<encoded url> and this handler fetches the URL
// server-side under tight constraints. The handler is session-gated at
// the router level (read-only GET, so no CSRF token required).
//
// Hardening posture:
//   - HTTPS only; http://, ftp://, file://, data:, and bare-host URLs
//     are rejected before any DNS lookup.
//   - URLs with a fragment are rejected because fragments would never
//     reach the origin server and almost certainly indicate the SPA
//     re-encoded a URL incorrectly.
//   - The hostname is resolved once via net.LookupIP and every
//     returned address is checked against the private/local/loopback
//     blocklist. The same IP set is then pinned in a custom
//     DialContext so the actual TCP connect cannot rebind to a private
//     address between the pre-check and the dial.
//   - 5 second total timeout, 5 MiB response cap, no redirects
//     followed (any 3xx is treated as failure: a redirect could be the
//     attacker's escape hatch around the address-block list).
//   - The upstream Content-Type must be exactly one "image/" type;
//     anything else (text/html, application/*, a list of types) is
//     rejected. The response carries the sniffed type and a sandbox
//     CSP, never the upstream header text.
//   - Cache-Control: private, max-age=86400 so the browser caches the
//     proxied image per-user for a day; a longer TTL would risk
//     showing one user another user's image if a CDN sat in front.
package http

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

// Public limits and timeouts. Both are conservative on purpose: the
// SPA only displays small inline images, and a slower / larger image
// is preferable to be missing rather than risk a slow-loris-style
// hold-open against our outbound connection pool.
const (
	MaxImageBytes        int64 = 5 * 1024 * 1024
	ImgProxyTimeout            = 5 * time.Second
	imgProxyCacheControl       = "private, max-age=86400"
)

// Problem URN sentinels for the image proxy. Kept distinct from the
// upload sentinels so the SPA can surface a precise error per route.
const (
	problemImgUnauthenticated = "urn:phpanel:webmail:problem:unauthenticated"
	problemImgBadRequest      = "urn:phpanel:webmail:problem:badRequest"
	problemImgBlockedHost     = "urn:phpanel:webmail:problem:blockedHost"
	problemImgBlockedScheme   = "urn:phpanel:webmail:problem:blockedScheme"
	problemImgUpstream        = "urn:phpanel:webmail:problem:upstreamFailed"
	problemImgNotImage        = "urn:phpanel:webmail:problem:notImage"
)

// ImgProxy proxies third-party images for inbound HTML mail. One
// instance is created at process startup and shared across handlers;
// the embedded http.Client is goroutine-safe.
type ImgProxy struct {
	client *http.Client
	// resolver is the IP resolver used both for the pre-flight host
	// check and for pinning addresses in the custom DialContext. Tests
	// override it with a stub so the resolver doesn't hit real DNS.
	resolver Resolver
	// dialer is the underlying network dialer used after the IP-pin
	// check passes. Exposed so tests can inject a synthetic dialer
	// that connects to a local httptest server.
	dialer Dialer
	// dialNetwork forces all outbound dials to a specific network
	// (e.g. "tcp4") in tests; production leaves it empty so the
	// dialer chooses the best family per address.
	dialNetwork string
}

// Resolver is the small DNS interface the proxy depends on. The
// production implementation wraps net.DefaultResolver; tests inject a
// canned map of name->[]IP so the SSRF protections can be exercised
// without depending on the test host's DNS state.
type Resolver interface {
	LookupIP(ctx context.Context, host string) ([]net.IP, error)
}

// Dialer is the small dial interface the proxy depends on. The
// production implementation is a *net.Dialer; tests substitute a
// closure that hands back a connection to a local httptest server.
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

type imgProxyPinnedIPs struct {
	host string
	ips  []net.IP
}

type imgProxyPinnedIPsKey struct{}

// defaultResolver wraps net.DefaultResolver so it satisfies Resolver.
type defaultResolver struct{}

func (defaultResolver) LookupIP(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.IP)
	}
	return out, nil
}

// NewImgProxy returns a production ImgProxy that uses the system
// resolver and a *net.Dialer with the package-level timeout.
func NewImgProxy() *ImgProxy {
	return NewImgProxyWith(defaultResolver{}, &net.Dialer{Timeout: ImgProxyTimeout}, "", nil)
}

// NewImgProxyWith returns an ImgProxy with custom resolver and dialer.
// dialNetwork pins the outbound dial network (empty in production).
// tlsCfg, if non-nil, overrides the http.Transport's TLSClientConfig so
// tests can target an httptest.NewTLSServer without disabling
// verification in production code. Tests use this constructor to wire
// in deterministic resolution and dialing.
func NewImgProxyWith(resolver Resolver, dialer Dialer, dialNetwork string, tlsCfg *tls.Config) *ImgProxy {
	p := &ImgProxy{
		resolver:    resolver,
		dialer:      dialer,
		dialNetwork: dialNetwork,
	}
	transport := &http.Transport{
		DialContext: p.dialContext,
	}
	if tlsCfg != nil {
		transport.TLSClientConfig = tlsCfg
	}
	p.client = &http.Client{
		Timeout: ImgProxyTimeout,
		// CheckRedirect MUST refuse to follow any redirect: a 3xx with
		// a Location pointing at an internal address is precisely the
		// SSRF escape hatch we are guarding against. Returning
		// http.ErrUseLastResponse keeps the 3xx response object so the
		// handler can inspect StatusCode and reject it explicitly.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: transport,
	}
	return p
}

// Handle is the GET /api/img-proxy?u=... entry point.
func (p *ImgProxy) Handle(w http.ResponseWriter, r *http.Request) {
	if _, ok := SessionFromContext(r.Context()); !ok {
		writeProblem(w, http.StatusUnauthorized, problemImgUnauthenticated, "unauthenticated", "missing session")
		return
	}
	raw := r.URL.Query().Get("u")
	if raw == "" {
		writeProblem(w, http.StatusBadRequest, problemImgBadRequest, "missing u", "u query parameter is required")
		return
	}
	u, err := url.Parse(raw)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, problemImgBadRequest, "bad url", "u is not a parseable URL")
		return
	}
	if err := validateImageURL(u); err != nil {
		writeProblem(w, http.StatusForbidden, problemImgBlockedScheme, "blocked url", err.Error())
		return
	}

	host := u.Hostname()
	if host == "" {
		writeProblem(w, http.StatusBadRequest, problemImgBadRequest, "bad host", "url has no host")
		return
	}

	// Pre-flight resolution. The same set is later checked inside
	// dialContext so DNS rebinding between this lookup and the actual
	// dial cannot succeed.
	ctx, cancel := context.WithTimeout(r.Context(), ImgProxyTimeout)
	defer cancel()
	ips, err := p.resolver.LookupIP(ctx, host)
	if err != nil || len(ips) == 0 {
		writeProblem(w, http.StatusBadGateway, problemImgBlockedHost, "blocked host", "could not resolve host")
		return
	}
	for _, ip := range ips {
		if isBlockedIP(ip) {
			writeProblem(w, http.StatusForbidden, problemImgBlockedHost, "blocked host", "host resolves to a private or local address")
			return
		}
	}
	ctx = context.WithValue(ctx, imgProxyPinnedIPsKey{}, imgProxyPinnedIPs{
		host: host,
		ips:  cloneIPs(ips),
	})

	// #nosec G704 -- URL host validated and IPs blocked against private/loopback above (L195-214).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		writeProblem(w, http.StatusBadRequest, problemImgBadRequest, "bad request", "could not build outbound request")
		return
	}
	// Strip any inbound Cookie/Authorization so we never leak the
	// user's panel session to the third-party image host. We also do
	// not forward Accept-Language to reduce passive fingerprinting.
	req.Header.Set("User-Agent", "phpanel-webmail-img-proxy/1")
	req.Header.Set("Accept", "image/*")

	// #nosec G704 -- IPs pinned via context to allowlisted public addresses.
	resp, err := p.client.Do(req)
	if err != nil {
		writeProblem(w, http.StatusBadGateway, problemImgUpstream, "fetch failed", "upstream image fetch failed")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 || resp.StatusCode < 200 {
		// Any non-2xx response (including the 3xx redirects we
		// intentionally don't follow) is treated as failure to avoid
		// proxying error pages or chasing the redirect server-side.
		writeProblem(w, http.StatusBadGateway, problemImgUpstream, "upstream status",
			fmt.Sprintf("upstream returned status %d", resp.StatusCode))
		return
	}
	prefix, body, err := sniffPrefix(io.LimitReader(resp.Body, MaxImageBytes))
	if err != nil {
		writeProblem(w, http.StatusBadGateway, problemImgUpstream, "fetch failed", "could not read upstream image")
		return
	}
	// The upstream header is never echoed: browsers take the last type
	// of a list such as "image/png, text/html", so anything that is not
	// exactly one media type is refused.
	declared := ""
	if raw := resp.Header.Get("Content-Type"); raw != "" {
		mt, _, err := mime.ParseMediaType(raw)
		if err != nil {
			writeProblem(w, http.StatusUnsupportedMediaType, problemImgNotImage, "not an image",
				"upstream returned a malformed Content-Type")
			return
		}
		declared = mt
	}
	sniffed := sniffedMIME(prefix)
	effectiveType := declared
	if effectiveType == "" {
		effectiveType = sniffed
	}
	if !proxyImageMIMEAllowed(effectiveType, sniffed) {
		writeProblem(w, http.StatusUnsupportedMediaType, problemImgNotImage, "not an image",
			fmt.Sprintf("upstream returned %q, sniffed as %q, not a safe image", declared, sniffed))
		return
	}

	// Serve the type the bytes show; only a format the sniffer does not
	// know keeps the single parsed upstream type.
	contentType := sniffed
	if !strings.HasPrefix(sniffed, "image/") {
		contentType = effectiveType
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Security-Policy", attachmentCSP)
	w.Header().Set("Cache-Control", imgProxyCacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// The body reader was wrapped before sniffing, so the copy still
	// emits the sniffed prefix and never exceeds MaxImageBytes.
	_, _ = io.Copy(w, body)
}

// validateImageURL enforces the URL-shape pre-checks. Returns nil iff
// every check passes.
func validateImageURL(u *url.URL) error {
	if u.Scheme != "https" {
		return errors.New("only https URLs are allowed")
	}
	if u.Host == "" {
		return errors.New("url has no host")
	}
	if u.Fragment != "" {
		return errors.New("fragments are not allowed")
	}
	if u.User != nil {
		return errors.New("userinfo is not allowed")
	}
	// Only the web ports: on any other a remote image is a way to probe
	// what listens on a host the proxy can reach.
	if port := u.Port(); port != "" && port != "443" && port != "80" {
		return errors.New("only ports 80 and 443 are allowed")
	}
	return nil
}

// dialContext is wired into the http.Transport so every TCP connect
// goes through one more IP block-list check against the pre-flight
// pinned addresses. Pinning the dial target to an already-validated IP
// prevents the address from drifting (DNS rebinding) between resolution
// and dial.
func (p *ImgProxy) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	if pinned, ok := ctx.Value(imgProxyPinnedIPsKey{}).(imgProxyPinnedIPs); ok && pinned.host == host {
		ips = cloneIPs(pinned.ips)
	} else {
		ips, err = p.resolver.LookupIP(ctx, host)
	}
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("img-proxy: blocked host: %s", host)
	}
	for _, ip := range ips {
		if isBlockedIP(ip) {
			return nil, fmt.Errorf("img-proxy: blocked host: %s", host)
		}
	}
	net4or6 := network
	if p.dialNetwork != "" {
		net4or6 = p.dialNetwork
	}
	targetIP, ok := firstDialableIP(ips, net4or6)
	if !ok {
		return nil, fmt.Errorf("img-proxy: no dialable address for host: %s", host)
	}
	// Pin the dial target to an already-validated IP so even if DNS
	// changes after pre-flight, this request cannot land on the new
	// address.
	target := net.JoinHostPort(targetIP.String(), port)
	return p.dialer.DialContext(ctx, net4or6, target)
}

func cloneIPs(in []net.IP) []net.IP {
	out := make([]net.IP, 0, len(in))
	for _, ip := range in {
		out = append(out, append(net.IP(nil), ip...))
	}
	return out
}

func firstDialableIP(ips []net.IP, network string) (net.IP, bool) {
	want4 := strings.HasSuffix(network, "4")
	want6 := strings.HasSuffix(network, "6")
	for _, ip := range ips {
		if want4 && ip.To4() == nil {
			continue
		}
		if want6 && ip.To4() != nil {
			continue
		}
		return ip, true
	}
	return nil, false
}

func proxyImageMIMEAllowed(declared, sniffed string) bool {
	declared = canonicalMIME(declared)
	sniffed = canonicalMIME(sniffed)
	if !strings.HasPrefix(declared, "image/") || activeImageMIME(declared) {
		return false
	}
	if sniffed == "" {
		return false
	}
	if activeImageMIME(sniffed) {
		return false
	}
	if sniffed != defaultUploadMIME && !strings.HasPrefix(sniffed, "image/") {
		return false
	}
	return true
}

func activeImageMIME(ct string) bool {
	ct = canonicalMIME(ct)
	return ct == "image/svg+xml" || strings.HasSuffix(ct, "+xml")
}

// isPrivateOrLocal is the host-level predicate used by the handler-
// only path (no transport wiring yet). It resolves the host once via
// the package-level DNS resolver and reports true iff any returned IP
// is blocked. Kept as a free function so unit tests can exercise it
// directly without standing up an ImgProxy.
func isPrivateOrLocal(host string) bool {
	if host == "" {
		return true
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return true
	}
	for _, ip := range ips {
		if isBlockedIP(ip) {
			return true
		}
	}
	return false
}

// isBlockedIP reports whether ip is anything but a public address, by
// the same policy push delivery uses.
func isBlockedIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	return !ok || !push.IsPublicAddr(addr)
}
