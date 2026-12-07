package netguard_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

// The operator names the cPanel host and the panel then connects to it. Without
// this guard that is server-side request forgery: an operator can point a
// migration at the panel's own loopback, at a neighbour on the private network,
// or at a cloud metadata endpoint, and read the answer back out of the job's
// error text.
func TestResolveRejectsNonPublicAddresses(t *testing.T) {
	for _, tc := range []struct {
		addr  string
		class string
	}{
		{"127.0.0.1", "loopback"},
		{"::1", "loopback"},
		{"10.0.0.1", "private"},
		{"192.168.1.1", "private"},
		{"172.16.0.1", "private"},
		{"fd00::1", "private"},
		{"169.254.169.254", "link-local"},
		{"fe80::1", "link-local"},
		{"100.64.0.1", "reserved"},
		{"224.0.0.1", "multicast"},
		{"ff02::1", "multicast"},
		{"0.0.0.0", "unspecified"},
		{"::", "unspecified"},
		{"255.255.255.255", "reserved"},
		// An IPv4-mapped IPv6 literal is the same host by another spelling,
		// so it must not slip past a v4-only check.
		{"::ffff:127.0.0.1", "loopback"},
		{"64:ff9b::7f00:1", "loopback"},
		{"64:ff9b::a00:1", "private"},
		{"64:ff9b::a9fe:a9fe", "link-local"},
		{"64:ff9b::6440:1", "reserved"},
		// IANA special-purpose blocks the netip predicates do not cover.
		{"192.0.0.8", "reserved"},
		{"192.0.2.1", "reserved"},
		{"192.88.99.1", "reserved"},
		{"198.18.0.1", "reserved"},
		{"198.51.100.1", "reserved"},
		{"203.0.113.1", "reserved"},
		{"240.0.0.1", "reserved"},
		{"64:ff9b:1::1", "reserved"},
		{"100::1", "reserved"},
		{"100:0:0:1::1", "reserved"},
		{"2001::1", "reserved"},
		{"2001:2::1", "reserved"},
		{"2001:db8::1", "reserved"},
		{"2002:7f00:1::1", "reserved"},
		{"2002:5db8:d822::1", "reserved"},
		{"3fff::1", "reserved"},
		{"5f00::1", "reserved"},
		// IPv4-compatible (::/96) and deprecated site-local (fec0::/10)
		// spellings are outside the IPv6 global unicast space; a stack
		// that still honours them would route the first to the embedded
		// IPv4 host.
		{"::127.0.0.1", "reserved"},
		{"::10.0.0.1", "reserved"},
		{"::93.184.216.34", "reserved"},
		{"fec0::1", "reserved"},
		{"4000::1", "reserved"},
	} {
		t.Run(tc.addr, func(t *testing.T) {
			_, err := netguard.Resolve(t.Context(), tc.addr, false)
			require.Error(t, err)
			require.ErrorIs(t, err, netguard.ErrBlockedAddress)
			require.Contains(t, err.Error(), tc.class,
				"the error must name the class, so an operator can tell a typo from a policy refusal")

			// The same address is reachable when the fleet has opted in.
			got, err := netguard.Resolve(t.Context(), tc.addr, true)
			require.NoError(t, err)
			require.Equal(t, netip.MustParseAddr(tc.addr).Unmap(), got)
		})
	}
}

func TestResolveAllowsAPublicAddress(t *testing.T) {
	for _, addr := range []string{"93.184.216.34", "64:ff9b::5db8:d822", "2606:2800:21f:cb07:6820:80da:af6b:8b2c"} {
		got, err := netguard.Resolve(t.Context(), addr, false)
		require.NoError(t, err)
		require.Equal(t, netip.MustParseAddr(addr), got)
	}
}

func TestResolveRejectsAnEmptyHost(t *testing.T) {
	_, err := netguard.Resolve(t.Context(), "", false)
	require.Error(t, err)
}

// TestResolveRejectsAHostnameResolvingToAPrivateAddress covers the ordinary
// case: the operator types a name, not a literal.
func TestResolveRejectsAHostnameResolvingToAPrivateAddress(t *testing.T) {
	g := netguard.New(netguard.Options{
		Lookup: staticLookup("10.1.2.3"),
	})
	_, err := g.Resolve(t.Context(), "cpanel.internal.test", false)
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)
}

// TestDialPinsTheFirstResolution is the rebinding case. A hostile DNS server
// answers with a public address while the guard checks, then with loopback a
// moment later when the dial happens. The dialer must connect to the address
// that was actually vetted, so it has to dial the resolved literal rather than
// hand the hostname to the OS a second time.
func TestDialPinsTheFirstResolution(t *testing.T) {
	answers := []string{"93.184.216.34", "127.0.0.1"}
	calls := 0
	var dialed string

	g := netguard.New(netguard.Options{
		Lookup: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			addr := netip.MustParseAddr(answers[min(calls, len(answers)-1)])
			calls++
			return []netip.Addr{addr}, nil
		},
		Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = addr
			return nil, nil //nolint:nilnil // the test asserts the target, not the connection
		},
	})

	_, err := g.DialContext(false)(t.Context(), "tcp", "cpanel.example.test:2083")
	require.NoError(t, err)
	require.Equal(t, "93.184.216.34:2083", dialed,
		"the dial must target the vetted address, not a second DNS answer")
	require.Equal(t, 1, calls, "a second resolution is what rebinding needs; there must not be one")
}

func TestDialRejectsABlockedHost(t *testing.T) {
	dialed := false
	g := netguard.New(netguard.Options{
		Lookup: staticLookup("169.254.169.254"),
		Dial: func(context.Context, string, string) (net.Conn, error) {
			dialed = true
			return nil, nil //nolint:nilnil // unreachable in this test
		},
	})

	_, err := g.DialContext(false)(t.Context(), "tcp", "metadata.example.test:80")
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)
	require.False(t, dialed, "a blocked host must never reach the dialer")
}

func TestDialRequiresAPort(t *testing.T) {
	g := netguard.New(netguard.Options{Lookup: staticLookup("93.184.216.34")})
	_, err := g.DialContext(false)(t.Context(), "tcp", "cpanel.example.test")
	require.Error(t, err)
}

func TestDialVetsAllAddressesBeforeTryingAny(t *testing.T) {
	var calls int
	g := netguard.New(netguard.Options{
		Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("127.0.0.1")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			calls++
			return nil, netguard.ErrBlockedAddress
		},
	})
	_, err := g.DialContext(false)(t.Context(), "tcp", "mixed.example.test:443")
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)
	require.Zero(t, calls, "even the public address must not be dialed when another answer is blocked")
}

func staticLookup(addr string) func(context.Context, string, string) ([]netip.Addr, error) {
	return func(context.Context, string, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
}

// TestResolveRejectsAMixedAnswer: a name answering with both a public address
// and loopback is a rebinding attempt wearing one good answer as cover.
// Accepting the first acceptable address would walk straight into it, so every
// answer has to pass.
func TestResolveRejectsAMixedAnswer(t *testing.T) {
	g := netguard.New(netguard.Options{
		Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("127.0.0.1"),
			}, nil
		},
	})
	_, err := g.Resolve(t.Context(), "cpanel.example.test", false)
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)
	require.Contains(t, err.Error(), "loopback")
}

// The panel host's own addresses and its fleet's are public, so the
// address-class rule passes them. A tenant must still not reach them through
// the panel: services there trust the panel's address. A guard built with a
// deny list refuses them however they are spelled or reached.
func TestResolveRejectsADeniedAddress(t *testing.T) {
	deny := func(context.Context) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.10"), netip.MustParseAddr("2606:2800:220:1::10")}, nil
	}
	for _, tc := range []struct {
		name   string
		host   string
		lookup string
	}{
		{"literal", "93.184.216.10", ""},
		{"mapped literal", "::ffff:93.184.216.10", ""},
		{"zoned literal", "2606:2800:220:1::10%eth0", ""},
		{"name", "node.example.test", "93.184.216.10"},
		{"ipv6 name", "node6.example.test", "2606:2800:220:1::10"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := netguard.Options{Deny: deny}
			if tc.lookup != "" {
				opts.Lookup = staticLookup(tc.lookup)
			}
			_, err := netguard.New(opts).Resolve(t.Context(), tc.host, false)
			require.ErrorIs(t, err, netguard.ErrBlockedAddress)
			require.Contains(t, err.Error(), "panel or fleet")
		})
	}

	t.Run("other public addresses pass", func(t *testing.T) {
		g := netguard.New(netguard.Options{Lookup: staticLookup("93.184.216.34"), Deny: deny})
		got, err := g.Resolve(t.Context(), "hooks.example.test", false)
		require.NoError(t, err)
		require.Equal(t, netip.MustParseAddr("93.184.216.34"), got)
	})
}

// Every answer is checked against the deny list, as for the address classes:
// one denied answer among public ones is still a way onto the fleet.
func TestDialRejectsAMixedAnswerWithADeniedAddress(t *testing.T) {
	dialed := false
	g := netguard.New(netguard.Options{
		Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("93.184.216.10")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			dialed = true
			return nil, nil //nolint:nilnil // unreachable in this test
		},
		Deny: func(context.Context) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.10")}, nil
		},
	})
	_, err := g.DialContext(false)(t.Context(), "tcp", "mixed.example.test:443")
	require.ErrorIs(t, err, netguard.ErrBlockedAddress)
	require.False(t, dialed)
}

// allowPrivate is the operator's switch and lifts the deny list with the
// address classes: an alert channel may point at a fleet node. The list is
// not even consulted, so an operator target does not depend on it loading.
func TestResolveSkipsTheDenyListWhenPrivateIsAllowed(t *testing.T) {
	var calls atomic.Int32
	g := netguard.New(netguard.Options{Deny: func(context.Context) ([]netip.Addr, error) {
		calls.Add(1)
		return []netip.Addr{netip.MustParseAddr("93.184.216.10")}, nil
	}})
	got, err := g.Resolve(t.Context(), "93.184.216.10", true)
	require.NoError(t, err)
	require.Equal(t, netip.MustParseAddr("93.184.216.10"), got)
	require.Zero(t, calls.Load())
}

// A deny list that cannot be loaded fails closed: the guard cannot tell a
// fleet address from any other, so it connects to none.
func TestDialFailsClosedWhenTheDenyListFails(t *testing.T) {
	dialed := false
	g := netguard.New(netguard.Options{
		Lookup: staticLookup("93.184.216.34"),
		Dial: func(context.Context, string, string) (net.Conn, error) {
			dialed = true
			return nil, nil //nolint:nilnil // unreachable in this test
		},
		Deny: func(context.Context) ([]netip.Addr, error) {
			return nil, errors.New("database unavailable")
		},
	})
	_, err := g.DialContext(false)(t.Context(), "tcp", "hooks.example.test:443")
	require.Error(t, err)
	require.False(t, dialed)
}

// Allow names exact addresses a caller has already vetted by other means,
// such as the node that hosts an account. They pass whatever their class and
// whatever the deny list says; every other address keeps the full rule.
func TestResolveAcceptsAnAllowedAddressOfAnyClass(t *testing.T) {
	answers := map[string][]netip.Addr{
		"node.example.test":  {netip.MustParseAddr("10.0.0.5")},
		"mixed.example.test": {netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("127.0.0.1")},
		"other.example.test": {netip.MustParseAddr("10.0.0.6")},
	}
	g := netguard.New(netguard.Options{
		Lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) { return answers[host], nil },
		Deny: func(context.Context) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("93.184.216.10")}, nil
		},
		Allow: []netip.Addr{netip.MustParseAddr("10.0.0.5"), netip.MustParseAddr("93.184.216.10")},
	})

	for _, host := range []string{"10.0.0.5", "::ffff:10.0.0.5", "node.example.test", "93.184.216.10"} {
		_, err := g.Resolve(t.Context(), host, false)
		require.NoError(t, err, host)
	}
	for _, host := range []string{"10.0.0.6", "other.example.test", "mixed.example.test", "127.0.0.1"} {
		_, err := g.Resolve(t.Context(), host, false)
		require.ErrorIs(t, err, netguard.ErrBlockedAddress, host)
	}
}
