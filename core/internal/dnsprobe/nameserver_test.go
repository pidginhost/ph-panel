package dnsprobe

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/dnsprobe/dnsprobetest"
)

// glueReferral answers like a parent that delegates owner to ns, with glue
// for each host in glue.
func glueReferral(owner string, ns []string, glue map[string][]string) dns.HandlerFunc {
	return func(w dns.ResponseWriter, req *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(req)
		for _, n := range ns {
			resp.Ns = append(resp.Ns, &dns.NS{Hdr: dns.RR_Header{Name: owner, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 172800}, Ns: n})
		}
		for host, addrs := range glue {
			for _, s := range addrs {
				a := netip.MustParseAddr(s)
				if a.Is4() {
					resp.Extra = append(resp.Extra, &dns.A{Hdr: dns.RR_Header{Name: host, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 172800}, A: a.AsSlice()})
				} else {
					resp.Extra = append(resp.Extra, &dns.AAAA{Hdr: dns.RR_Header{Name: host, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 172800}, AAAA: a.AsSlice()})
				}
			}
		}
		_ = w.WriteMsg(resp)
	}
}

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func TestNameserverAddressesAndGlue(t *testing.T) {
	inZone := []string{"ns1.fleet.test.", "ns2.fleet.test."}
	full := map[string][]string{"ns1.fleet.test.": {"192.0.2.10", "2001:db8::10"}, "ns2.fleet.test.": {"192.0.2.11"}}
	cases := []struct {
		name  string
		setup func(f *fakeDNS)
		check func(t *testing.T, got NameserverResult)
	}{
		{"in-bailiwick name with glue", func(f *fakeDNS) {
			f.zone("test.", glueReferral("fleet.test.", inZone, full), glueReferral("fleet.test.", inZone, full))
		}, func(t *testing.T, got NameserverResult) {
			require.Empty(t, got.Error)
			assert.False(t, got.CNAME)
			assert.Equal(t, addrs("192.0.2.10"), got.A)
			assert.Equal(t, addrs("2001:db8::10"), got.AAAA)
			assert.True(t, got.GlueRequired)
			assert.Equal(t, addrs("192.0.2.10", "2001:db8::10"), got.Glue)
		}},
		{"glue missing", func(f *fakeDNS) {
			f.zone("test.", glueReferral("fleet.test.", inZone, nil), glueReferral("fleet.test.", inZone, nil))
		}, func(t *testing.T, got NameserverResult) {
			require.Empty(t, got.Error)
			assert.True(t, got.GlueRequired)
			assert.Empty(t, got.Glue)
		}},
		{"name outside its zone's delegation", func(f *fakeDNS) {
			other := []string{"ns.other.test."}
			f.zone("test.", glueReferral("fleet.test.", other, nil), glueReferral("fleet.test.", other, nil))
		}, func(t *testing.T, got NameserverResult) {
			require.Empty(t, got.Error)
			assert.False(t, got.GlueRequired)
		}},
		{"CNAME", func(f *fakeDNS) {
			f.cnames["ns1.fleet.test."] = "host.fleet.test."
			f.hosts["host.fleet.test."] = []string{"192.0.2.10"}
		}, func(t *testing.T, got NameserverResult) {
			require.Empty(t, got.Error)
			assert.True(t, got.CNAME)
			assert.Empty(t, got.A, "an alias target is not the name's own address")
		}},
		{"parents disagree", func(f *fakeDNS) {
			f.zone("test.", glueReferral("fleet.test.", inZone, full), glueReferral("fleet.test.", inZone, nil))
		}, func(t *testing.T, got NameserverResult) {
			assert.NotEmpty(t, got.Error)
		}},
		{"unrelated additional addresses differ", func(f *fakeDNS) {
			other := map[string][]string{
				"ns1.fleet.test.": {"192.0.2.10", "2001:db8::10"},
				"ns2.fleet.test.": {"192.0.2.11"},
				"ns.other.test.":  {"192.0.2.12"},
			}
			f.zone("test.", glueReferral("fleet.test.", inZone, full), glueReferral("fleet.test.", inZone, other))
		}, func(t *testing.T, got NameserverResult) {
			require.Empty(t, got.Error)
			assert.True(t, got.GlueRequired)
			assert.Equal(t, addrs("192.0.2.10", "2001:db8::10"), got.Glue)
		}},
		{"no parent answers", func(f *fakeDNS) {
			f.zone("test.", dns.HandlerFunc(servfail), dns.HandlerFunc(servfail))
		}, func(t *testing.T, got NameserverResult) {
			assert.NotEmpty(t, got.Error)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDNS(t)
			f.apexes["fleet.test."] = []string{"ns1.fleet.test.", "ns2.fleet.test."}
			f.hosts["ns1.fleet.test."] = []string{"192.0.2.10", "2001:db8::10"}
			tc.setup(f)
			tc.check(t, f.checker().Nameserver(t.Context(), "NS1.Fleet.Test"))
		})
	}
}

func TestNameserverNoResolver(t *testing.T) {
	c := NewDelegationChecker([]netip.AddrPort{}, nil, nil)
	assert.NotEmpty(t, c.Nameserver(t.Context(), "ns1.fleet.test").Error)
}

func TestProbeTransports(t *testing.T) {
	server := dnsprobetest.Serve(t, dnsprobetest.Zone("example.com", "ns1.example.com.", nil))
	require.NoError(t, ProbeTransports(t.Context(), server), "a REFUSED answer still proves the port answers")

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := ProbeTransports(ctx, netip.MustParseAddrPort("127.0.0.1:1"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "UDP")

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	udpOnly := &dns.Server{PacketConn: pc, Handler: dnsprobetest.Zone("example.com", "ns1.example.com.", nil)}
	go func() { _ = udpOnly.ActivateAndServe() }()
	t.Cleanup(func() { _ = udpOnly.Shutdown() })
	err = ProbeTransports(ctx, netip.MustParseAddrPort(pc.LocalAddr().String()))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TCP")
}
