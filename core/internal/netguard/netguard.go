// Package netguard resolves a hostname someone else supplied and refuses one
// that points anywhere but the public internet.
//
// The panel connects to hosts it did not choose: the cPanel host an operator
// names for a migration, the URL a tenant registers for event webhooks, and
// the URL an operator gives an alert channel. Without a guard each of these is
// server-side request forgery exposure: the panel can be pointed at its own
// loopback, at a neighbour on the private network, or at a cloud metadata
// endpoint, and the answer read back out of an error message or a delivery
// log. Targets an operator chose can opt out of the address-class rule with
// allowPrivate; a tenant's never do.
//
// The panel host and its fleet nodes usually have public addresses, which the
// address-class rule passes. A guard built with a Deny list refuses those too,
// so a tenant cannot reach a node's services, or anything that trusts the
// panel's address, through the panel. allowPrivate lifts that list as well.
//
// Resolution and dialling are one decision here on purpose. Checking an
// address and then handing the hostname back to the OS to dial leaves a DNS
// rebinding window: a hostile resolver answers with a public address while the
// check runs and with loopback a moment later. DialContext dials the address
// that was actually vetted, and the caller keeps the hostname for TLS by
// setting ServerName, so certificate verification is unaffected.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/idna"
)

// ErrBlockedAddress reports that a host resolved somewhere the panel will not
// connect to. Callers match on it to tell a policy refusal from a name that
// simply does not resolve.
var ErrBlockedAddress = errors.New("address is not publicly routable")

// ErrBlockedPort reports that a client built with a port list was asked for a
// port outside it. Like ErrBlockedAddress it is a policy answer, not a fault.
var ErrBlockedPort = errors.New("port is not allowed")

// LookupFunc resolves a hostname to addresses. It mirrors
// net.Resolver.LookupNetIP so the real resolver drops straight in.
type LookupFunc func(ctx context.Context, network, host string) ([]netip.Addr, error)

// DialFunc opens a connection to an address literal.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// DenyFunc lists addresses refused on top of the address classes. It is
// called once per resolution, so an implementation that reads a database
// caches.
type DenyFunc func(ctx context.Context) ([]netip.Addr, error)

type Options struct {
	Lookup LookupFunc
	Dial   DialFunc
	// Deny, when set, refuses its addresses unless allowPrivate is on. A
	// list that fails to load refuses every target.
	Deny DenyFunc
	// Allow lists destinations the caller vetted by other means, such
	// as the node that hosts an account. They pass whatever their class
	// and whatever Deny says; every other address keeps the full rule.
	Allow []netip.Addr
}

type Guard struct {
	lookup LookupFunc
	dial   DialFunc
	deny   DenyFunc
	allow  []netip.Addr
}

func New(opts Options) *Guard {
	g := &Guard{lookup: opts.Lookup, dial: opts.Dial, deny: opts.Deny, allow: opts.Allow}
	if g.lookup == nil {
		g.lookup = net.DefaultResolver.LookupNetIP
	}
	if g.dial == nil {
		dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
		g.dial = dialer.DialContext
	}
	return g
}

var defaultGuard = New(Options{})

// Resolve turns host into a single vetted address. host may be a literal or a
// name. allowPrivate lifts the address-class rule entirely, for a target an
// operator chose on their own network (a cPanel source, an alert receiver):
// loopback, link-local, and every other class then pass, and only a malformed
// address is refused. It is off by default and is a deliberate choice, never
// a fallback.
func Resolve(ctx context.Context, host string, allowPrivate bool) (netip.Addr, error) {
	return defaultGuard.Resolve(ctx, host, allowPrivate)
}

// DialContext returns a dialer that vets the host before connecting and then
// connects to the vetted address.
func DialContext(allowPrivate bool) DialFunc {
	return defaultGuard.DialContext(allowPrivate)
}

func (g *Guard) Resolve(ctx context.Context, host string, allowPrivate bool) (netip.Addr, error) {
	addrs, err := g.resolveAll(ctx, host, allowPrivate)
	if err != nil {
		return netip.Addr{}, err
	}
	return addrs[0].Unmap(), nil
}

func (g *Guard) resolveAll(ctx context.Context, host string, allowPrivate bool) ([]netip.Addr, error) {
	addrs, err := g.vetClasses(ctx, host, allowPrivate)
	if err != nil || allowPrivate || g.deny == nil {
		return addrs, err
	}
	denied, err := g.deny(ctx)
	if err != nil {
		return nil, fmt.Errorf("netguard: load denied addresses: %w", err)
	}
	for _, addr := range addrs {
		if !g.allowed(addr) && containsAddr(denied, addr) {
			return nil, fmt.Errorf("netguard: %q: %w: panel or fleet address %s", host, ErrBlockedAddress, addr.Unmap().WithZone(""))
		}
	}
	return addrs, nil
}

func (g *Guard) allowed(addr netip.Addr) bool {
	return containsAddr(g.allow, addr)
}

// Address aliases must not bypass either list: mapped IPv4 and well-known
// NAT64 addresses reach the same destination as their embedded IPv4 address.
func containsAddr(list []netip.Addr, addr netip.Addr) bool {
	bare := destinationAddr(addr)
	return slices.ContainsFunc(list, func(a netip.Addr) bool { return destinationAddr(a) == bare })
}

func destinationAddr(addr netip.Addr) netip.Addr {
	addr = addr.Unmap().WithZone("")
	if nat64Prefix.Contains(addr) {
		bytes := addr.As16()
		return netip.AddrFrom4([4]byte(bytes[12:]))
	}
	return addr
}

func (g *Guard) vetClasses(ctx context.Context, host string, allowPrivate bool) ([]netip.Addr, error) {
	if host == "" {
		return nil, errors.New("netguard: host is required")
	}

	// A literal needs no resolver, and going through one would let a
	// search-domain suffix turn a rejected literal into a different host.
	if addr, err := netip.ParseAddr(host); err == nil {
		addr, err = g.check(addr, allowPrivate)
		if err != nil {
			return nil, err
		}
		return []netip.Addr{addr}, nil
	}

	addrs, err := g.lookup(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("netguard: resolve %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("netguard: %q resolved to no addresses", host)
	}

	// Every answer has to pass, not merely one: a name that resolves to both a
	// public address and 127.0.0.1 is a rebinding attempt wearing one answer
	// as cover, and picking the first acceptable one would walk into it.
	for _, addr := range addrs {
		if _, err := g.check(addr, allowPrivate); err != nil {
			return nil, fmt.Errorf("netguard: %q: %w", host, err)
		}
	}
	return addrs, nil
}

// DialContext vets all of addr's answers before dialing any of them. Fallback
// uses only that vetted set, never a second DNS lookup. The port is unchanged.
func (g *Guard) DialContext(allowPrivate bool) DialFunc {
	return g.dialContext(allowPrivate, nil)
}

// dialContext is DialContext that also refuses a port outside ports, when
// ports is not empty. The address is vetted first, so a blocked target reads
// as a blocked address whatever port it names.
func (g *Guard) dialContext(allowPrivate bool, ports []uint16) DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("netguard: split %q: %w", addr, err)
		}
		resolved, err := g.resolveAll(ctx, host, allowPrivate)
		if err != nil {
			return nil, err
		}
		if len(ports) > 0 {
			n, err := strconv.ParseUint(port, 10, 16)
			if err != nil || !slices.Contains(ports, uint16(n)) {
				return nil, fmt.Errorf("netguard: %q: %w", addr, ErrBlockedPort)
			}
		}
		var failures []error
		for i, ip := range resolved {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// Share the remaining deadline so an unreachable first address
			// cannot consume the entire attempt's connection budget.
			deadline, _ := ctx.Deadline()
			dialCtx, dialCancel := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(len(resolved)-i))
			conn, err := g.dial(dialCtx, network, net.JoinHostPort(ip.Unmap().String(), port))
			dialCancel()
			if err == nil {
				return conn, nil
			}
			failures = append(failures, err)
		}
		return nil, fmt.Errorf("netguard: dial %q: %w", addr, errors.Join(failures...))
	}
}

// CheckHost refuses a URL host that is non-public on its face, without a DNS
// lookup: an address literal in a blocked class, a name that is local by
// definition (localhost, a single label that only a search domain can
// complete, a special-use suffix), or a numeric spelling of an address that
// only some resolvers accept. It exists so an API can answer a bad URL with a
// clear error when it is saved. It is not the enforcement: a name that passes
// can still resolve somewhere internal, and DialContext refuses that when the
// connection is made.
//
// A refusal on policy grounds wraps ErrBlockedAddress; a host that is not a
// usable hostname at all returns a plain error. With allowPrivate, as for
// Resolve, only the second kind is refused.
func CheckHost(host string, allowPrivate bool) error {
	name := strings.ToLower(host)
	if name == "" {
		return errors.New("netguard: host is required")
	}
	if addr, err := netip.ParseAddr(strings.TrimSuffix(name, ".")); err == nil {
		_, err := defaultGuard.check(addr, allowPrivate)
		return err
	}
	// Match net/http's IDNA conversion before checking DNS label limits.
	// ASCII names bypass IDNA there, including private names with underscores.
	if strings.ContainsFunc(name, func(r rune) bool { return r > 127 }) {
		ascii, err := idna.Lookup.ToASCII(name)
		if err != nil {
			return fmt.Errorf("netguard: invalid hostname %q: %w", host, err)
		}
		name = ascii
	}
	name = strings.TrimSuffix(name, ".")
	labels := strings.Split(name, ".")
	if len(name) > 253 {
		return fmt.Errorf("netguard: %q is not a hostname or a canonical address", host)
	}
	for _, label := range labels {
		if !validHostLabel(label) {
			return fmt.Errorf("netguard: %q is not a hostname or a canonical address", host)
		}
	}
	// No top-level domain is numeric, so a name ending in a numeric label is
	// an address in disguise (127.1, 0x7f.0.0.1, 2130706433) that the
	// platform resolver may or may not expand. Refuse it rather than guess.
	if isNumericLabel(labels[len(labels)-1]) {
		return fmt.Errorf("netguard: %q is not a hostname or a canonical address", host)
	}
	if allowPrivate {
		return nil
	}
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return fmt.Errorf("%w: %q is a loopback name", ErrBlockedAddress, host)
	}
	if len(labels) == 1 {
		return fmt.Errorf("%w: %q is a single-label name", ErrBlockedAddress, host)
	}
	for _, suffix := range localNameSuffixes {
		if strings.HasSuffix(name, suffix) {
			return fmt.Errorf("%w: %q is a local-use name", ErrBlockedAddress, host)
		}
	}
	return nil
}

func validHostLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for _, c := range label {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// localNameSuffixes are the reserved suffixes for names that exist only on a
// local network: mDNS (RFC 6762), the private-use TLD ICANN reserved in 2024,
// and residential networks (RFC 8375).
var localNameSuffixes = []string{".local", ".internal", ".home.arpa"}

func isNumericLabel(label string) bool {
	digits := label
	if rest, ok := strings.CutPrefix(label, "0x"); ok {
		digits = rest
	}
	if digits == "" {
		return false
	}
	hex := digits != label
	for _, r := range digits {
		switch {
		case r >= '0' && r <= '9':
		case hex && (r >= 'a' && r <= 'f'):
		default:
			return false
		}
	}
	return true
}

func (g *Guard) check(addr netip.Addr, allowPrivate bool) (netip.Addr, error) {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return netip.Addr{}, fmt.Errorf("%w: address is malformed", ErrBlockedAddress)
	}
	if allowPrivate || g.allowed(addr) {
		return addr, nil
	}
	if class := blockedClass(addr); class != "" {
		return netip.Addr{}, fmt.Errorf("%w: %s address %s", ErrBlockedAddress, class, addr)
	}
	return addr, nil
}

// blockedClass names why an address is refused, or "" when it is publicly
// routable. The name goes into the operator-facing error, so a typo reads
// differently from a policy refusal.
func blockedClass(addr netip.Addr) string {
	// Check the destination rather than relying on a NAT64 translator to
	// refuse special-use addresses. Zones must not hide prefix membership.
	addr = destinationAddr(addr)
	switch {
	case addr.IsUnspecified():
		return "unspecified"
	case addr.IsLoopback():
		return "loopback"
	// Multicast is checked before link-local because the two overlap:
	// 224.0.0.0/24 and ff02::/16 are link-local multicast, and calling those
	// "link-local" tells an operator the wrong thing about the address they
	// typed. The refusal is the same either way; only the label differs.
	case addr.IsInterfaceLocalMulticast(), addr.IsLinkLocalMulticast(), addr.IsMulticast():
		return "multicast"
	case addr.IsLinkLocalUnicast():
		return "link-local"
	case addr.IsPrivate():
		return "private"
	}
	// IANA has allocated only 2000::/3 for global unicast. Everything else
	// left after the classes above is reserved space, including the
	// IPv4-compatible ::/96, the deprecated site-local fec0::/10, the
	// discard and dummy prefixes under 100::/8, SRv6 SIDs in 5f00::/16, and
	// the local-use NAT64 prefix 64:ff9b:1::/48.
	if addr.Is6() && !globalUnicast6.Contains(addr) {
		return "reserved"
	}
	for _, prefix := range blockedSpecialUsePrefixes {
		if prefix.Contains(addr) {
			return "reserved"
		}
	}
	return ""
}

var (
	nat64Prefix    = netip.MustParsePrefix("64:ff9b::/96")
	globalUnicast6 = netip.MustParsePrefix("2000::/3")
)

// blockedSpecialUsePrefixes covers the IANA special-purpose ranges the
// netip.Addr predicates and the global unicast rule do not: CGNAT, the
// documentation and benchmarking blocks, the reserved class E space, and the
// IPv6 transition ranges. Teredo (in 2001::/23) and 6to4 embed an IPv4
// address; the whole prefix is refused rather than the embedded address
// checked, since 6to4 is deprecated and neither is how a real receiver is
// reached. Kept deliberately broad, since none of them can host a cPanel
// account worth migrating from.
var blockedSpecialUsePrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}
