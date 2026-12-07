package account

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

// The tenant controls the domain's DNS, so the HTTPS probe is a dial the
// tenant aims. It may reach a public address or the node that hosts the
// account, and never a private address, the panel host, or another node:
// otherwise it reads back whether anything there speaks TLS on 443. The
// account's node is reachable whatever its address class, so a fleet on a
// private network still gets https installs.
func TestHTTPSProbeReachesOnlyAPublicAddressOrTheAccountsNode(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	for _, own := range []netip.Addr{netip.MustParseAddr("93.184.216.10"), netip.MustParseAddr("10.0.0.7")} {
		t.Run(own.String(), func(t *testing.T) {
			neighbour := netip.MustParseAddr("93.184.216.20")
			privateNeighbour := netip.MustParseAddr("10.0.0.8")
			fleet := func(context.Context) ([]netip.Addr, error) {
				return []netip.Addr{own, neighbour, privateNeighbour}, nil
			}
			answers := map[string]netip.Addr{
				"site.example.com":              own,
				"cdn.example.com":               netip.MustParseAddr("93.184.216.34"),
				"neighbour.example.com":         neighbour,
				"private-neighbour.example.com": privateNeighbour,
				"internal.example.com":          netip.MustParseAddr("10.0.0.5"),
				"loopback.example.com":          netip.MustParseAddr("127.0.0.1"),
			}
			var dials atomic.Int32
			dial := httpsProbeDial(netguard.Options{
				Lookup: func(_ context.Context, _, host string) ([]netip.Addr, error) {
					return []netip.Addr{answers[host]}, nil
				},
				Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
					dials.Add(1)
					_, port, err := net.SplitHostPort(addr)
					require.NoError(t, err)
					require.Equal(t, "443", port, "the probe dials 443 and nothing else")
					var d net.Dialer
					return d.DialContext(ctx, network, srv.Listener.Addr().String())
				},
			}, fleet, own)

			require.True(t, probeHTTPS(t.Context(), dial, "site.example.com"), "the account's own node is the probe's target")
			require.True(t, probeHTTPS(t.Context(), dial, "cdn.example.com"), "a public front end is fine")
			require.False(t, probeHTTPS(t.Context(), dial, "neighbour.example.com"))
			require.False(t, probeHTTPS(t.Context(), dial, "private-neighbour.example.com"))
			require.False(t, probeHTTPS(t.Context(), dial, "internal.example.com"))
			require.False(t, probeHTTPS(t.Context(), dial, "loopback.example.com"))
			require.False(t, probeHTTPS(t.Context(), dial, ""))
			require.EqualValues(t, 2, dials.Load(), "a refused target must never be dialed")
		})
	}
}

// Without a known node address the probe falls back to the public-only rule.
func TestHTTPSProbeWithoutANodeAddressIsPublicOnly(t *testing.T) {
	dial := httpsProbeDial(netguard.Options{
		Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("a private target must not be dialed")
			return nil, nil //nolint:nilnil // unreachable
		},
	}, func(context.Context) ([]netip.Addr, error) { return nil, nil }, netip.Addr{})
	require.False(t, probeHTTPS(t.Context(), dial, "site.example.com"))
}

// A fleet list that cannot load refuses every target, so the probe reads as
// "no https" rather than dialing blind.
func TestHTTPSProbeFailsClosedWithoutTheFleetList(t *testing.T) {
	var dials atomic.Int32
	dial := httpsProbeDial(netguard.Options{
		Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Dial: func(context.Context, string, string) (net.Conn, error) {
			dials.Add(1)
			return nil, errors.New("unreachable in this test")
		},
	}, func(context.Context) ([]netip.Addr, error) { return nil, errors.New("database unavailable") }, netip.Addr{})

	require.False(t, probeHTTPS(t.Context(), dial, "cdn.example.com"))
	require.Zero(t, dials.Load())
}

// Something that accepts the connection but does not speak TLS is not https.
func TestHTTPSProbeNeedsATLSHandshake(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(plain.Close)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, plain.Listener.Addr().String())
	}
	require.False(t, probeHTTPS(t.Context(), dial, "site.example.com"))
}

func TestHTTPSProbeAcceptsAllAddressesOfTheAccountsNode(t *testing.T) {
	own := []netip.Addr{netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("2001:db8::7")}
	other := netip.MustParseAddr("2001:db8::8")
	sentinel := errors.New("dial reached")
	for _, tc := range []struct {
		name    string
		answers []netip.Addr
		want    error
	}{
		{"own dual stack", own, sentinel},
		{"mixed with another node", append(append([]netip.Addr{}, own...), other), netguard.ErrBlockedAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dialed []string
			dial := httpsProbeDial(netguard.Options{
				Lookup: func(context.Context, string, string) ([]netip.Addr, error) {
					return tc.answers, nil
				},
				Dial: func(_ context.Context, _, addr string) (net.Conn, error) {
					dialed = append(dialed, addr)
					return nil, sentinel
				},
			}, func(context.Context) ([]netip.Addr, error) {
				return append(append([]netip.Addr{}, own...), other), nil
			}, own...)
			_, err := dial(t.Context(), "tcp", "example.com:443")
			require.ErrorIs(t, err, tc.want)
			if tc.want == sentinel {
				require.Equal(t, []string{"192.0.2.7:443", "[2001:db8::7]:443"}, dialed)
			} else {
				require.Empty(t, dialed, "all answers must pass before any connection")
			}
		})
	}
}
