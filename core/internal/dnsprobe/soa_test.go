package dnsprobe

import (
	"context"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/dnsprobe/dnsprobetest"
)

func TestQuerySOAAndNSReadsServedNames(t *testing.T) {
	var mu sync.Mutex
	var recursion []bool
	zone := dnsprobetest.Zone("example.test", "NS1.Fleet.test.", []string{"ns2.fleet.test.", "ns1.fleet.test."})
	server := dnsprobetest.Serve(t, dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		mu.Lock()
		recursion = append(recursion, req.RecursionDesired)
		mu.Unlock()
		zone(w, req)
	}))

	mname, ns, err := QuerySOAAndNS(t.Context(), server, "example.test")
	require.NoError(t, err)
	require.Equal(t, "ns1.fleet.test.", mname)
	require.Equal(t, []string{"ns1.fleet.test.", "ns2.fleet.test."}, ns)
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []bool{false, false}, recursion)
}

func TestQuerySOAAndNSRetriesTruncatedOverTCP(t *testing.T) {
	zone := dnsprobetest.Zone("example.test", "ns1.fleet.test.", []string{"ns1.fleet.test."})
	server := dnsprobetest.Serve(t, dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		if w.RemoteAddr().Network() == "udp" {
			resp := new(dns.Msg)
			resp.SetReply(req)
			resp.Authoritative = true
			resp.Truncated = true
			_ = w.WriteMsg(resp)
			return
		}
		zone(w, req)
	}))

	mname, ns, err := QuerySOAAndNS(t.Context(), server, "example.test.")
	require.NoError(t, err)
	require.Equal(t, "ns1.fleet.test.", mname)
	require.Equal(t, []string{"ns1.fleet.test."}, ns)
}

func TestQuerySOAAndNSRejectsUnservedZones(t *testing.T) {
	cases := map[string]dns.HandlerFunc{
		"refused": dnsprobetest.Zone("other.test", "ns1.fleet.test.", nil),
		"not authoritative": func(w dns.ResponseWriter, req *dns.Msg) {
			resp := new(dns.Msg)
			resp.SetReply(req)
			_ = w.WriteMsg(resp)
		},
		"no SOA": func(w dns.ResponseWriter, req *dns.Msg) {
			resp := new(dns.Msg)
			resp.SetReply(req)
			resp.Authoritative = true
			_ = w.WriteMsg(resp)
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			server := dnsprobetest.Serve(t, h)
			_, _, err := QuerySOAAndNS(t.Context(), server, "example.test")
			require.Error(t, err)
		})
	}
}

func TestQuerySOAAndNSBoundsEachQuery(t *testing.T) {
	var networks []string
	orig := exchange
	t.Cleanup(func() { exchange = orig })
	exchange = func(ctx context.Context, network string, _ netip.AddrPort, m *dns.Msg) (*dns.Msg, error) {
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.LessOrEqual(t, time.Until(deadline), queryTimeout)
		networks = append(networks, network)
		return nil, context.DeadlineExceeded
	}

	_, _, err := QuerySOAAndNS(t.Context(), netip.MustParseAddrPort("192.0.2.1:53"), "example.test")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, []string{"udp"}, networks)
}

func TestQueryRejectsIncompleteOrUnrelatedReplies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*dns.Msg)
	}{
		{"wrong question", func(m *dns.Msg) { m.Question[0].Name = "other.test." }},
		{"wrong type", func(m *dns.Msg) { m.Question[0].Qtype = dns.TypeA }},
		{"no question", func(m *dns.Msg) { m.Question = nil }},
		{"not a response", func(m *dns.Msg) { m.Response = false }},
		{"truncated TCP", func(m *dns.Msg) { m.Truncated = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := dnsprobetest.Serve(t, dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
				resp := new(dns.Msg)
				resp.SetReply(req)
				resp.Authoritative = true
				tc.mutate(resp)
				if err := w.WriteMsg(resp); err != nil {
					t.Errorf("write DNS response: %v", err)
				}
			}))
			_, err := query(t.Context(), server, "example.test.", dns.TypeSOA)
			require.Error(t, err)
		})
	}
}

func TestZoneAbsent(t *testing.T) {
	reply := func(rcode int, aa bool, answer ...dns.RR) dns.HandlerFunc {
		return func(w dns.ResponseWriter, req *dns.Msg) {
			resp := new(dns.Msg)
			resp.SetRcode(req, rcode)
			resp.Authoritative = aa
			resp.Answer = answer
			_ = w.WriteMsg(resp)
		}
	}
	soa := func(owner string) dns.RR {
		rr, err := dns.NewRR(owner + " 300 IN SOA ns1.fleet.test. admin.fleet.test. 1 3600 600 1209600 60")
		require.NoError(t, err)
		return rr
	}
	cases := map[string]struct {
		h      dns.HandlerFunc
		absent bool
	}{
		"refused":                      {reply(dns.RcodeRefused, false), true},
		"not authoritative rcode":      {reply(dns.RcodeNotAuth, false), true},
		"answer without authority":     {reply(dns.RcodeSuccess, false), true},
		"parent says no such name":     {reply(dns.RcodeNameError, true), true},
		"parent has no data at name":   {reply(dns.RcodeSuccess, true), true},
		"still served":                 {reply(dns.RcodeSuccess, true, soa("example.test.")), false},
		"still served, other spelling": {dnsprobetest.Zone("example.test", "ns1.fleet.test.", nil), false},
		"server failure":               {reply(dns.RcodeServerFailure, true), false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := ZoneAbsent(t.Context(), dnsprobetest.Serve(t, c.h), "Example.Test")
			if c.absent {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
	t.Run("no answer", func(t *testing.T) {
		orig := exchange
		t.Cleanup(func() { exchange = orig })
		exchange = func(context.Context, string, netip.AddrPort, *dns.Msg) (*dns.Msg, error) {
			return nil, context.DeadlineExceeded
		}
		require.Error(t, ZoneAbsent(t.Context(), netip.MustParseAddrPort("192.0.2.1:53"), "example.test"))
	})
}
