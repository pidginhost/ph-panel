// Package netguardtest builds guards for tests that need the production
// client's policy to run against local listeners.
package netguardtest

import (
	"context"
	"net"
	"net/netip"

	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

// Route sends a name to a local listener while the guard sees Addr as the
// name's resolved address, so the policy check runs on Addr.
type Route struct {
	Addr   netip.Addr
	Target string
}

// Routed returns a guard that resolves each name in routes to a distinct
// public address and dials the matching local listener address. The policy
// check runs on the public address, so a guard built with allowPrivate false
// still reaches the listener, while an address literal or an unknown name
// gets the same treatment it would in production.
func Routed(routes map[string]string) *netguard.Guard {
	at := make(map[string]Route, len(routes))
	next := netip.MustParseAddr("93.184.216.1")
	for name, target := range routes {
		at[name] = Route{Addr: next, Target: target}
		next = next.Next()
	}
	return RoutedAt(at)
}

// RoutedAt is Routed with the resolved address chosen by the caller, for a
// test that needs a name to resolve somewhere private.
func RoutedAt(routes map[string]Route) *netguard.Guard {
	targets := make(map[netip.Addr]string, len(routes))
	for _, route := range routes {
		targets[route.Addr] = route.Target
	}
	return netguard.New(netguard.Options{
		Lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) {
			route, ok := routes[host]
			if !ok {
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			return []netip.Addr{route.Addr}, nil
		},
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			ap, err := netip.ParseAddrPort(addr)
			if err != nil {
				return nil, err
			}
			var d net.Dialer
			return d.DialContext(ctx, network, targets[ap.Addr()])
		},
	})
}
