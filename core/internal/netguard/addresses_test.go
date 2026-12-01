package netguard

import (
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"
)

// Exercise the list policy separately from the class policy so the fixture
// addresses can stay in documentation ranges. Those ranges would otherwise
// be refused before the deny list is consulted.
func TestAddressListsRecognizeNAT64Destinations(t *testing.T) {
	ipv4 := netip.MustParseAddr("192.0.2.7")
	ipv6 := netip.MustParseAddr("2001:db8::7")
	translated := nat64Prefix.Addr().As16()
	v4 := ipv4.As4()
	copy(translated[12:], v4[:])
	nat64 := netip.AddrFrom16(translated)
	mapped := netip.AddrFrom16(ipv4.As16())
	for _, entry := range []netip.Addr{ipv4, mapped, nat64, nat64.WithZone("eth0")} {
		for _, target := range []netip.Addr{ipv4, mapped, nat64, nat64.WithZone("eth0")} {
			require.True(t, containsAddr([]netip.Addr{entry}, target), "%s must match %s", entry, target)
		}
		require.False(t, containsAddr([]netip.Addr{entry}, netip.MustParseAddr("192.0.2.8")))
		require.False(t, containsAddr([]netip.Addr{entry}, ipv6))
	}
	require.True(t, containsAddr([]netip.Addr{ipv6}, ipv6.WithZone("eth0")))
	require.False(t, containsAddr(nil, ipv4))
}

func TestAddressClassesIgnoreZones(t *testing.T) {
	for _, addr := range []netip.Addr{
		netip.MustParseAddr("2001:db8::1"),
		nat64Prefix.Addr(),
	} {
		require.Equal(t, blockedClass(addr), blockedClass(addr.WithZone("eth0")))
	}
}
