package push

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrBlockedAddress reports that a push endpoint led to an address or
// port the server will not connect to.
var ErrBlockedAddress = errors.New("push: endpoint address is not publicly routable")

// endpointTimeout bounds one delivery attempt, dial to last byte.
const endpointTimeout = 10 * time.Second

// endpointPort is the only port a push endpoint may use. Registration
// enforces the same rule; the dial check covers rows saved before it.
const endpointPort = 443

type endpointClientConfig struct {
	// checkDial vets every address the dialer is about to connect to.
	checkDial func(network, address string) error
	// tls overrides the TLS client configuration; nil uses the system
	// roots.
	tls *tls.Config
}

// newEndpointClient returns the HTTP client deliveries use. Endpoints
// are tenant-supplied (PushSubscription/upsert), so the server must not
// be steerable into its own network:
//
//   - Every connection is vetted when it is made, on the resolved
//     address the socket is about to connect to. A name that resolves,
//     or re-resolves after registration, to a loopback, private,
//     link-local, or other non-public address is refused, as is any
//     port but 443. A pooled connection was vetted when it was opened,
//     so reuse is safe.
//   - Environment proxies are ignored: a proxy would resolve and
//     connect on the server's behalf, out of reach of the check.
//   - Redirects are not followed. The 3xx comes back to the caller and
//     is classified, so a push service cannot bounce the signed request
//     to another host.
func newEndpointClient(cfg endpointClientConfig) *http.Client {
	dialer := &net.Dialer{
		Timeout:   endpointTimeout,
		KeepAlive: 30 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			return cfg.checkDial(network, address)
		},
	}
	return &http.Client{
		Timeout: endpointTimeout,
		Transport: &http.Transport{
			Proxy:                  nil,
			DialContext:            dialer.DialContext,
			TLSClientConfig:        cfg.tls,
			TLSHandshakeTimeout:    endpointTimeout,
			ResponseHeaderTimeout:  endpointTimeout,
			MaxResponseHeaderBytes: 64 << 10,
			MaxIdleConns:           100,
			IdleConnTimeout:        90 * time.Second,
			ForceAttemptHTTP2:      true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// checkPublicDial refuses a connection unless it is TCP to port 443 on
// a publicly routable address. address is the resolved "ip:port" the
// dialer hands to its Control hook.
func checkPublicDial(network, address string) error {
	if network != "tcp4" && network != "tcp6" {
		return fmt.Errorf("%w: network %q", ErrBlockedAddress, network)
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %q is not an address", ErrBlockedAddress, address)
	}
	if ap.Port() != endpointPort {
		return fmt.Errorf("%w: port %d", ErrBlockedAddress, ap.Port())
	}
	if !IsPublicAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrBlockedAddress, ap.Addr())
	}
	return nil
}

// IsPublicAddr reports whether addr is publicly routable. It is the one
// address policy for fetches webmail makes on someone else's behalf:
// push registration applies it to address literals, and the push
// delivery client and the remote image proxy apply it to every resolved
// address they connect to.
func IsPublicAddr(addr netip.Addr) bool {
	// Scoped addresses are not public endpoints, and Prefix.Contains
	// deliberately never matches an address carrying a zone.
	if addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() || addr.IsMulticast() || addr.IsPrivate() {
		return false
	}
	// IANA has allocated only 2000::/3 for global unicast; the rest of the
	// IPv6 space is reserved, including IPv4-compatible ::/96, NAT64,
	// deprecated site-local fec0::/10, and SRv6 SIDs in 5f00::/16.
	if addr.Is6() && !globalUnicast.Contains(addr) {
		return false
	}
	for _, pfx := range nonPublicPrefixes {
		if pfx.Contains(addr) {
			return false
		}
	}
	return true
}

var globalUnicast = netip.MustParsePrefix("2000::/3")

// nonPublicPrefixes covers the IANA special-purpose ranges the netip
// predicates and the global unicast rule do not: this-network, CGNAT,
// IETF protocol assignments, the documentation and benchmarking blocks,
// 6to4 relay anycast, the reserved class E space, TEREDO and other IETF
// IPv6 assignments, 6to4, and the IPv6 documentation blocks.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}
