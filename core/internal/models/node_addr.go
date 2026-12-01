package models

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// ValidateNodeIPv6 checks an operator-entered node IPv6 address and
// returns its canonical form. "" means the node has none. Only a global
// unicast IPv6 address is accepted: the value ends up in DNS transfer
// ACLs, where a loopback, link-local or mapped IPv4 address is wrong.
func ValidateNodeIPv6(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", fmt.Errorf("parse IPv6 address %q: %w", s, err)
	}
	switch {
	case !addr.Is6():
		return "", fmt.Errorf("%q is not an IPv6 address", s)
	case addr.Is4In6():
		return "", errors.New("an IPv4-mapped address belongs in the IPv4 field")
	case addr.Zone() != "":
		return "", fmt.Errorf("%q has a zone", s)
	case !addr.IsGlobalUnicast():
		return "", fmt.Errorf("%q is not a global unicast address", s)
	}
	return addr.String(), nil
}

// ValidateNodeIPv4 checks an operator-entered node IPv4 address and
// returns its canonical form. "" means the node has none. A mapped
// address is accepted as its IPv4 form. Private ranges pass so lab
// fleets work; addresses no peer could reach do not, because the value
// ends up in DNS transfer ACLs and firewall rules.
func ValidateNodeIPv4(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return "", fmt.Errorf("parse IPv4 address %q: %w", s, err)
	}
	// Unmap discards the zone, which must not turn an invalid entered
	// address into an accepted transfer peer.
	if addr.Zone() != "" {
		return "", fmt.Errorf("%q has a zone", s)
	}
	addr = addr.Unmap()
	switch {
	case !addr.Is4():
		return "", fmt.Errorf("%q is not an IPv4 address", s)
	case addr.IsLoopback(), addr.IsLinkLocalUnicast(), addr.IsMulticast(), addr.IsUnspecified(),
		addr == netip.AddrFrom4([4]byte{255, 255, 255, 255}):
		return "", fmt.Errorf("%q is not a unicast host address", s)
	}
	return addr.String(), nil
}
