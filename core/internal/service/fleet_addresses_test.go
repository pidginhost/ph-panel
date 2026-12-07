package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// The deny list is every address the panel host answers on plus every
// address a fleet node is known by: its ip_address, and the host in its
// agent_url, whether that is a literal, a name, or a bare host:port.
func TestFleetAddressesListsThePanelHostAndEveryNode(t *testing.T) {
	nodes := &fakeFleetNodes{rows: []models.Node{
		{ID: uuid.New(), IPAddress: "203.0.113.10", AgentURL: "https://203.0.113.11:9443"},
		{ID: uuid.New(), AgentURL: "node3.example.com:9443"},
		{ID: uuid.New(), AgentURL: "https://[2001:db8::13]:9443"},
		{ID: uuid.New(), IPAddress: "203.0.113.14"},
		{ID: uuid.New()},
	}}
	f := newTestFleetAddresses(nodes)

	got, err := f.Deny(t.Context())
	require.NoError(t, err)
	require.ElementsMatch(t, addrs(
		"203.0.113.1", "2001:db8::1", "198.51.100.1",
		"203.0.113.10", "203.0.113.11",
		"203.0.113.12", "2001:db8::12",
		"2001:db8::13",
		"203.0.113.14",
	), got)
}

func TestFleetAddressesDoesNotTruncateTheFleet(t *testing.T) {
	nodes := &fakeFleetNodes{rows: make([]models.Node, 10_001)}
	for i := range nodes.rows {
		nodes.rows[i] = models.Node{ID: uuid.New(), IPAddress: "192.0.2.1"}
	}
	nodes.rows[len(nodes.rows)-1].IPAddress = "203.0.113.20"
	got, err := newTestFleetAddresses(nodes).Deny(t.Context())
	require.NoError(t, err)
	require.Contains(t, got, netip.MustParseAddr("203.0.113.20"))
}

// A failed refresh must not publish a partial list or keep serving the old
// list. A hostname can be reachable through another name or a literal even
// while its own DNS lookup fails.
func TestFleetAddressesRejectsIncompleteDNS(t *testing.T) {
	for _, lookupErr := range []error{errors.New("DNS unavailable"), nil} {
		t.Run(fmt.Sprint(lookupErr), func(t *testing.T) {
			nodes := &fakeFleetNodes{rows: []models.Node{{ID: uuid.New(), IPAddress: "192.0.2.1"}}}
			f := newTestFleetAddresses(nodes)
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			f.now = func() time.Time { return now }
			_, err := f.Deny(t.Context())
			require.NoError(t, err)

			now = now.Add(fleetAddressTTL)
			nodes.rows[0].AgentURL = "https://example.com:9443"
			f.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
				return nil, lookupErr
			}
			got, err := f.Deny(t.Context())
			require.Error(t, err, "an empty DNS answer is also an incomplete list")
			require.Nil(t, got)
			if lookupErr != nil {
				require.ErrorIs(t, err, lookupErr)
			}

			f.lookup = func(context.Context, string, string) ([]netip.Addr, error) {
				return addrs("198.51.100.2"), nil
			}
			got, err = f.Deny(t.Context())
			require.NoError(t, err)
			require.Contains(t, got, netip.MustParseAddr("198.51.100.2"), "a failed refresh must be retried")
		})
	}
}

// A node whose agent_url name no longer exists (NXDOMAIN, e.g. a renamed or
// retired host) cannot be dialled by that name, so it must not take the whole
// deny list down with it: every tenant webhook would fail. Its ip_address still
// covers it. Transient lookup failures keep failing closed (above).
func TestFleetAddressesSkipsNodeNameThatDoesNotExist(t *testing.T) {
	nodes := &fakeFleetNodes{rows: []models.Node{
		{ID: uuid.New(), IPAddress: "192.0.2.1", AgentURL: "https://gone.example.com:9443"},
		{ID: uuid.New(), IPAddress: "192.0.2.2"},
	}}
	f := newTestFleetAddresses(nodes)
	f.lookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	got, err := f.Deny(t.Context())
	require.NoError(t, err)
	require.Contains(t, got, netip.MustParseAddr("192.0.2.1"), "the node's ip_address still covers it")
	require.Contains(t, got, netip.MustParseAddr("192.0.2.2"))
}

// Without a literal ip_address nothing else covers a node whose agent_url
// name does not resolve, so the deny list must fail closed rather than
// silently drop the node.
func TestFleetAddressesFailsClosedOnUnresolvableNodeWithoutIP(t *testing.T) {
	nodes := &fakeFleetNodes{rows: []models.Node{
		{ID: uuid.New(), AgentURL: "https://gone.example.com:9443"},
	}}
	f := newTestFleetAddresses(nodes)
	f.lookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	got, err := f.Deny(t.Context())
	require.Error(t, err)
	require.Nil(t, got)
}

func TestFleetAddressesWaitCanBeCanceled(t *testing.T) {
	f := newTestFleetAddresses(&fakeFleetNodes{})
	started, release := make(chan struct{}), make(chan struct{})
	f.ifaces = func() ([]net.Addr, error) {
		close(started)
		<-release
		return nil, nil
	}
	loaded := make(chan error, 1)
	go func() {
		_, err := f.Deny(t.Context())
		loaded <- err
	}()
	defer func() {
		close(release)
		require.NoError(t, <-loaded)
	}()
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	waited := make(chan error, 1)
	go func() {
		_, err := f.Deny(ctx)
		waited <- err
	}()
	cancel()
	select {
	case err := <-waited:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("canceled caller is still waiting for the refresh")
	}
}

func TestFleetAddressesResolvesAllAddressesOfOneNode(t *testing.T) {
	f := newTestFleetAddresses(&fakeFleetNodes{})
	got, err := f.NodeAddresses(t.Context(), models.Node{
		ID: uuid.New(), IPAddress: " 192.0.2.7 ", AgentURL: "https://node3.example.com:9443",
	})
	require.NoError(t, err)
	require.ElementsMatch(t, addrs("192.0.2.7", "203.0.113.12", "2001:db8::12"), got)

	got, err = f.NodeAddresses(t.Context(), models.Node{
		ID: uuid.New(), IPAddress: "192.0.2.7", AgentURL: "https://gone.example.com:9443",
	})
	require.Error(t, err)
	require.Nil(t, got, "no partial addresses may escape a failed lookup")
}

// The list is rebuilt at most once per TTL, so a burst of deliveries costs
// one nodes query; a node added since is picked up on the next rebuild.
func TestFleetAddressesCachesForTheTTL(t *testing.T) {
	nodes := &fakeFleetNodes{rows: []models.Node{{ID: uuid.New(), IPAddress: "203.0.113.10"}}}
	f := newTestFleetAddresses(nodes)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f.now = func() time.Time { return now }

	_, err := f.Deny(t.Context())
	require.NoError(t, err)
	nodes.rows = append(nodes.rows, models.Node{ID: uuid.New(), IPAddress: "203.0.113.20"})
	got, err := f.Deny(t.Context())
	require.NoError(t, err)
	require.NotContains(t, got, netip.MustParseAddr("203.0.113.20"))
	require.Equal(t, 1, nodes.calls)

	now = now.Add(fleetAddressTTL)
	got, err = f.Deny(t.Context())
	require.NoError(t, err)
	require.Contains(t, got, netip.MustParseAddr("203.0.113.20"))
	require.Equal(t, 2, nodes.calls)
}

// A list that cannot be built is an error, never an empty list: an empty
// list would let every fleet address through. The failure is not cached, so
// the next request tries again.
func TestFleetAddressesFailsClosed(t *testing.T) {
	nodes := &fakeFleetNodes{err: errors.New("database unavailable")}
	f := newTestFleetAddresses(nodes)

	got, err := f.Deny(t.Context())
	require.Error(t, err)
	require.Nil(t, got)

	nodes.err = nil
	nodes.rows = []models.Node{{ID: uuid.New(), IPAddress: "203.0.113.10"}}
	got, err = f.Deny(t.Context())
	require.NoError(t, err)
	require.Contains(t, got, netip.MustParseAddr("203.0.113.10"))

	f = newTestFleetAddresses(&fakeFleetNodes{})
	f.ifaces = func() ([]net.Addr, error) { return nil, errors.New("netlink unavailable") }
	_, err = f.Deny(t.Context())
	require.Error(t, err)
}

func newTestFleetAddresses(nodes *fakeFleetNodes) *FleetAddresses {
	f := NewFleetAddresses(nodes, nil)
	f.ifaces = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("203.0.113.1"), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("2001:db8::1"), Mask: net.CIDRMask(64, 128)},
			// net reports IPv4 interface addresses in 16-byte form.
			&net.IPNet{IP: net.ParseIP("198.51.100.1").To16(), Mask: net.CIDRMask(24, 32)},
		}, nil
	}
	f.lookup = func(_ context.Context, _, host string) ([]netip.Addr, error) {
		if host == "node3.example.com" {
			return addrs("203.0.113.12", "2001:db8::12"), nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return f
}

func addrs(values ...string) []netip.Addr {
	out := make([]netip.Addr, 0, len(values))
	for _, v := range values {
		out = append(out, netip.MustParseAddr(v))
	}
	return out
}

type fakeFleetNodes struct {
	rows  []models.Node
	err   error
	calls int
}

func (f *fakeFleetNodes) ListAll(context.Context) ([]models.Node, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func TestFleetAddressesIncludesExplicitIPv6(t *testing.T) {
	for _, endpoint := range []string{"https://192.0.2.53:9443", "https://gone.example.com:9443"} {
		t.Run(endpoint, func(t *testing.T) {
			node := models.Node{ID: uuid.New(), IPAddress: "192.0.2.53", IPv6Address: "2001:db8::53", AgentURL: endpoint}
			f := newTestFleetAddresses(&fakeFleetNodes{rows: []models.Node{node}})
			got, err := f.Deny(t.Context())
			require.NoError(t, err)
			require.Contains(t, got, netip.MustParseAddr(node.IPv6Address))
			require.Contains(t, got, netip.MustParseAddr(node.IPAddress))
		})
	}
}
