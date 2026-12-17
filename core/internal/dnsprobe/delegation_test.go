package dnsprobe

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/dnsprobe/dnsprobetest"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

var fleetNS = []string{"ns1.fleet.test.", "ns2.fleet.test."}

// fakeDNS is a recursive resolver plus parent servers. Parent servers sit at
// public-looking addresses that the test exchange routes to local listeners,
// so the production guard policy runs unchanged and nothing leaves the host.
type fakeDNS struct {
	t        *testing.T
	resolver netip.AddrPort
	apexes   map[string][]string // zone apex -> NS host names
	hosts    map[string][]string // NS host -> addresses
	cnames   map[string]string   // alias -> target
	txts     map[string][]string // owner -> TXT values
	routes   map[netip.Addr]netip.AddrPort
	tamper   map[netip.Addr]func(*dns.Msg)
	next     netip.Addr

	mu   sync.Mutex
	sent []string // "network addr:port qname qtype"
}

func newFakeDNS(t *testing.T) *fakeDNS {
	f := &fakeDNS{
		t: t, apexes: map[string][]string{}, hosts: map[string][]string{}, cnames: map[string]string{},
		txts: map[string][]string{}, routes: map[netip.Addr]netip.AddrPort{}, tamper: map[netip.Addr]func(*dns.Msg){},
		next: netip.MustParseAddr("93.184.216.1"),
	}
	f.resolver = dnsprobetest.Serve(t, dns.HandlerFunc(f.resolve))
	return f
}

// zone makes apex a zone cut with one NS host per handler, each served at
// its own routed public address.
func (f *fakeDNS) zone(apex string, servers ...dns.Handler) []netip.Addr {
	f.apexes[apex] = []string{}
	var addrs []netip.Addr
	for i, h := range servers {
		host := fmt.Sprintf("ns%d.%s", i+1, apex)
		f.apexes[apex] = append(f.apexes[apex], host)
		f.hosts[host] = []string{f.next.String()}
		f.routes[f.next] = dnsprobetest.Serve(f.t, h)
		addrs = append(addrs, f.next)
		f.next = f.next.Next()
	}
	return addrs
}

func (f *fakeDNS) resolve(w dns.ResponseWriter, req *dns.Msg) {
	resp := new(dns.Msg)
	resp.SetReply(req)
	resp.RecursionAvailable = true
	// exchange takes mu before sending, so setup writes happen before this.
	f.mu.Lock()
	defer f.mu.Unlock()
	q := req.Question[0]
	name := strings.ToLower(q.Name)
	hdr := dns.RR_Header{Name: q.Name, Rrtype: q.Qtype, Class: dns.ClassINET, Ttl: 300}
	if target, ok := f.cnames[name]; ok {
		resp.Answer = append(resp.Answer, &dns.CNAME{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: 300}, Target: target})
		name, hdr.Name = target, target
	}
	switch q.Qtype {
	case dns.TypeSOA:
		if _, ok := f.apexes[name]; ok {
			resp.Answer = append(resp.Answer, &dns.SOA{Hdr: hdr, Ns: "ns1." + name, Mbox: "hostmaster." + name, Serial: 1})
		}
	case dns.TypeNS:
		for _, h := range f.apexes[name] {
			resp.Answer = append(resp.Answer, &dns.NS{Hdr: hdr, Ns: h})
		}
	case dns.TypeTXT:
		for _, v := range f.txts[name] {
			resp.Answer = append(resp.Answer, &dns.TXT{Hdr: hdr, Txt: []string{v[:len(v)/2], v[len(v)/2:]}})
		}
	case dns.TypeA, dns.TypeAAAA:
		for _, s := range f.hosts[name] {
			a := netip.MustParseAddr(s)
			switch {
			case q.Qtype == dns.TypeA && a.Is4():
				resp.Answer = append(resp.Answer, &dns.A{Hdr: hdr, A: a.AsSlice()})
			case q.Qtype == dns.TypeAAAA && a.Is6():
				resp.Answer = append(resp.Answer, &dns.AAAA{Hdr: hdr, AAAA: a.AsSlice()})
			}
		}
	}
	_ = w.WriteMsg(resp)
}

// exchange routes parent addresses to their listeners and fails closed for
// anything else, so a test can never send a packet off the host.
func (f *fakeDNS) exchange(ctx context.Context, network string, server netip.AddrPort, m *dns.Msg) (*dns.Msg, error) {
	q := m.Question[0]
	f.mu.Lock()
	f.sent = append(f.sent, fmt.Sprintf("%s %s %s %s", network, server, q.Name, dns.TypeToString[q.Qtype]))
	target, routed := f.routes[server.Addr()]
	tamper := f.tamper[server.Addr()]
	f.mu.Unlock()
	switch {
	case server == f.resolver:
		target = server
	case !routed || server.Port() != 53:
		f.t.Errorf("query sent to unrouted %s", server)
		return nil, errors.New("unrouted")
	}
	r, err := exchange(ctx, network, target, m)
	if err == nil && tamper != nil {
		tamper(r)
	}
	return r, err
}

func (f *fakeDNS) checker() *DelegationChecker {
	return NewDelegationChecker([]netip.AddrPort{f.resolver}, netguard.New(netguard.Options{}), f.exchange)
}

func (f *fakeDNS) sentTo(addr netip.Addr) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.sent {
		if strings.Contains(s, " "+netip.AddrPortFrom(addr, 53).String()+" ") {
			out = append(out, s)
		}
	}
	return out
}

func (f *fakeDNS) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

// referral answers like a parent that delegates owner to ns.
func referral(owner string, ns ...string) dns.HandlerFunc {
	return func(w dns.ResponseWriter, req *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(req)
		for _, n := range ns {
			resp.Ns = append(resp.Ns, &dns.NS{Hdr: dns.RR_Header{Name: owner, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 172800}, Ns: n})
		}
		_ = w.WriteMsg(resp)
	}
}

// negative answers rcode for the question, with zone's SOA in the authority
// section when withSOA is set.
func negative(zone string, rcode int, authoritative, withSOA bool) dns.HandlerFunc {
	return func(w dns.ResponseWriter, req *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetRcode(req, rcode)
		resp.Authoritative = authoritative
		if withSOA {
			resp.Ns = append(resp.Ns, &dns.SOA{Hdr: dns.RR_Header{Name: zone, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 900},
				Ns: "ns1." + zone, Mbox: "hostmaster." + zone, Serial: 1, Minttl: 900})
		}
		_ = w.WriteMsg(resp)
	}
}

func servfail(w dns.ResponseWriter, req *dns.Msg) {
	resp := new(dns.Msg)
	resp.SetRcode(req, dns.RcodeServerFailure)
	_ = w.WriteMsg(resp)
}

func TestDelegationFindsTheParentZoneCut(t *testing.T) {
	foreign := referral("example.co.uk.", "ns.foreign.test.")
	cases := []struct {
		name   string
		domain string
		setup  func(f *fakeDNS)
		want   string
	}{
		{"second level", "example.com", func(f *fakeDNS) {
			f.zone("com.", referral("example.com.", fleetNS...), referral("example.com.", fleetNS...))
		}, DelegationPointed},
		{"multi-label suffix", "example.co.uk", func(f *fakeDNS) {
			f.zone("uk.", foreign, foreign)
			f.zone("co.uk.", referral("example.co.uk.", fleetNS...), referral("example.co.uk.", fleetNS...))
		}, DelegationPointed},
		{"delegated subdomain", "shop.example.com", func(f *fakeDNS) {
			f.zone("com.", referral("example.com.", "ns.foreign.test."))
			f.zone("example.com.", referral("shop.example.com.", fleetNS...), referral("shop.example.com.", fleetNS...))
		}, DelegationPointed},
		{"subdomain in the parent zone", "shop.example.com", func(f *fakeDNS) {
			f.zone("com.", referral("shop.example.com.", fleetNS...))
			nodata := negative("example.com.", dns.RcodeSuccess, true, true)
			f.zone("example.com.", nodata, nodata)
		}, DelegationNotDelegated},
		{"ancestors without a cut", "a.b.shop.example.com", func(f *fakeDNS) {
			f.zone("com.", referral("a.b.shop.example.com.", "ns.foreign.test."))
			f.zone("example.com.", referral("a.b.shop.example.com.", fleetNS...), referral("a.b.shop.example.com.", fleetNS...))
		}, DelegationPointed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDNS(t)
			tc.setup(f)
			got := f.checker().Check(t.Context(), tc.domain, fleetNS)
			require.Equal(t, tc.want, got.Status, got.Error)
			require.False(t, got.SoleParent)
		})
	}
}

func TestDelegationStatuses(t *testing.T) {
	nxdomain := negative("com.", dns.RcodeNameError, true, true)
	cases := []struct {
		name     string
		servers  []dns.Handler
		want     string
		observed []string
		sole     bool
	}{
		{"exact fleet set", []dns.Handler{referral("example.com.", fleetNS...), referral("example.com.", fleetNS...)},
			DelegationPointed, []string{"ns1.fleet.test", "ns2.fleet.test"}, false},
		{"fleet plus foreign", []dns.Handler{
			referral("example.com.", "ns1.fleet.test.", "ns2.fleet.test.", "ns.foreign.test."),
			referral("example.com.", "ns1.fleet.test.", "ns2.fleet.test.", "ns.foreign.test.")},
			DelegationPartial, []string{"ns.foreign.test", "ns1.fleet.test", "ns2.fleet.test"}, false},
		{"one fleet name", []dns.Handler{referral("example.com.", "ns1.fleet.test."), referral("example.com.", "ns1.fleet.test.")},
			DelegationPartial, []string{"ns1.fleet.test"}, false},
		{"foreign only", []dns.Handler{referral("example.com.", "ns.foreign.test."), referral("example.com.", "ns.foreign.test.")},
			DelegationNotPointed, []string{"ns.foreign.test"}, false},
		{"authoritative NXDOMAIN", []dns.Handler{nxdomain, nxdomain}, DelegationNotDelegated, nil, false},
		{"NXDOMAIN without SOA", []dns.Handler{negative("com.", dns.RcodeNameError, true, false), negative("com.", dns.RcodeNameError, true, false)},
			DelegationUnknown, nil, false},
		{"non-authoritative NXDOMAIN", []dns.Handler{negative("com.", dns.RcodeNameError, false, true), negative("com.", dns.RcodeNameError, false, true)},
			DelegationUnknown, nil, false},
		{"parents disagree", []dns.Handler{referral("example.com.", fleetNS...), referral("example.com.", "ns.foreign.test.")},
			DelegationUnknown, nil, false},
		{"parents disagree on existence", []dns.Handler{referral("example.com.", fleetNS...), nxdomain},
			DelegationUnknown, nil, false},
		{"one reachable parent", []dns.Handler{dns.HandlerFunc(servfail), referral("example.com.", fleetNS...)},
			DelegationPointed, []string{"ns1.fleet.test", "ns2.fleet.test"}, true},
		{"no reachable parent", []dns.Handler{dns.HandlerFunc(servfail), dns.HandlerFunc(servfail)},
			DelegationUnknown, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeDNS(t)
			f.zone("com.", tc.servers...)
			got := f.checker().Check(t.Context(), "example.com", fleetNS)
			require.Equal(t, tc.want, got.Status, got.Error)
			require.Equal(t, tc.observed, got.ObservedNS)
			require.Equal(t, tc.sole, got.SoleParent)
			if tc.want == DelegationUnknown {
				require.NotEmpty(t, got.Error)
			} else {
				require.Empty(t, got.Error)
			}
		})
	}
}

func TestDelegationNormalizesNamesAndComparesSets(t *testing.T) {
	f := newFakeDNS(t)
	h := referral("EXAMPLE.com.", "NS2.Fleet.TEST.", "ns1.fleet.test.", "ns2.fleet.test.")
	f.zone("com.", h, h)
	got := f.checker().Check(t.Context(), "Example.COM.", []string{"ns2.fleet.test", "NS1.FLEET.TEST."})
	require.Equal(t, DelegationPointed, got.Status, got.Error)
	require.Equal(t, []string{"ns1.fleet.test", "ns2.fleet.test"}, got.ObservedNS)
}

func TestDelegationRejectsChildApexAnswers(t *testing.T) {
	f := newFakeDNS(t)
	addrs := f.zone("example.com.", referral("shop.example.com.", fleetNS...), referral("shop.example.com.", fleetNS...))
	for _, addr := range addrs {
		f.tamper[addr] = func(r *dns.Msg) {
			// A server hosting both zones answers from the child even when
			// the parent delegation is absent or names different servers.
			r.Authoritative = true
			r.Answer, r.Ns = r.Ns, nil
		}
	}
	got := f.checker().Check(t.Context(), "shop.example.com", fleetNS)
	require.Equal(t, DelegationUnknown, got.Status)
	require.Empty(t, got.ObservedNS)
}

func TestDelegationRejectsTruncatedTCPAnswers(t *testing.T) {
	f := newFakeDNS(t)
	addrs := f.zone("com.", referral("example.com.", fleetNS...), referral("example.com.", fleetNS...))
	for _, addr := range addrs {
		f.tamper[addr] = func(r *dns.Msg) { r.Truncated = true }
	}
	got := f.checker().Check(t.Context(), "example.com", fleetNS)
	require.Equal(t, DelegationUnknown, got.Status, "an incomplete NS set cannot establish delegation")
	require.Empty(t, got.ObservedNS)
}

func TestDelegationRefusesNonPublicParentAddresses(t *testing.T) {
	for _, addr := range []string{"10.0.0.1", "127.0.0.1", "169.254.1.1", "::1", "fe80::1", "::ffff:10.0.0.1"} {
		t.Run(addr, func(t *testing.T) {
			f := newFakeDNS(t)
			f.apexes["com."] = []string{"ns1.com."}
			f.hosts["ns1.com."] = []string{addr}
			got := f.checker().Check(t.Context(), "example.com", fleetNS)
			require.Equal(t, DelegationUnknown, got.Status)
			require.Equal(t, "parent server address not allowed", got.Error)
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, s := range f.sent {
				require.Contains(t, s, " "+f.resolver.String()+" ", "only the resolver may be queried")
			}
		})
	}
}

func TestDelegationSkipsFilteredParentForReachableOne(t *testing.T) {
	f := newFakeDNS(t)
	f.zone("com.", referral("example.com.", fleetNS...))
	f.apexes["com."] = append(f.apexes["com."], "ns9.com.")
	f.hosts["ns9.com."] = []string{"10.0.0.1"}
	got := f.checker().Check(t.Context(), "example.com", fleetNS)
	require.Equal(t, DelegationPointed, got.Status, got.Error)
	require.True(t, got.SoleParent)
	require.Empty(t, f.sentTo(netip.MustParseAddr("10.0.0.1")))
}

func TestDelegationRetriesTruncatedOverTCP(t *testing.T) {
	f := newFakeDNS(t)
	answer := referral("example.com.", fleetNS...)
	addrs := f.zone("com.", dns.HandlerFunc(func(w dns.ResponseWriter, req *dns.Msg) {
		if w.RemoteAddr().Network() == "udp" {
			resp := new(dns.Msg)
			resp.SetReply(req)
			resp.Truncated = true
			_ = w.WriteMsg(resp)
			return
		}
		answer(w, req)
	}))
	got := f.checker().Check(t.Context(), "example.com", fleetNS)
	require.Equal(t, DelegationPointed, got.Status, got.Error)
	require.True(t, got.SoleParent)
	sent := f.sentTo(addrs[0])
	require.Len(t, sent, 2)
	require.True(t, strings.HasPrefix(sent[0], "udp "))
	require.True(t, strings.HasPrefix(sent[1], "tcp "))
}

func TestDelegationIgnoresMismatchedResponses(t *testing.T) {
	cases := map[string]func(*dns.Msg){
		"id":       func(m *dns.Msg) { m.Id++ },
		"question": func(m *dns.Msg) { m.Question[0].Name = "other.com." },
		"qtype":    func(m *dns.Msg) { m.Question[0].Qtype = dns.TypeA },
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeDNS(t)
			addrs := f.zone("com.", referral("example.com.", "ns.foreign.test."), referral("example.com.", fleetNS...))
			f.tamper[addrs[0]] = tamper
			got := f.checker().Check(t.Context(), "example.com", fleetNS)
			require.Equal(t, DelegationPointed, got.Status, got.Error)
			require.True(t, got.SoleParent)
		})
	}
}

func TestDelegationStopsAfterSixtyFourExchanges(t *testing.T) {
	f := newFakeDNS(t)
	addrs := f.zone("com.", dns.HandlerFunc(servfail))
	for i := 2; i <= 40; i++ {
		host := fmt.Sprintf("ns%d.com.", i)
		f.apexes["com."] = append(f.apexes["com."], host)
		f.hosts[host] = []string{addrs[0].String()}
	}
	got := f.checker().Check(t.Context(), "example.com", fleetNS)
	require.Equal(t, DelegationUnknown, got.Status)
	require.Equal(t, "lookup limit reached", got.Error)
	require.Equal(t, 64, f.sentCount())
}

func TestDelegationStopsAfterSixteenAncestorSteps(t *testing.T) {
	f := newFakeDNS(t)
	labels := make([]string, 20)
	for i := range labels {
		labels[i] = fmt.Sprintf("l%d", i)
	}
	got := f.checker().Check(t.Context(), strings.Join(labels, ".")+".test", fleetNS)
	require.Equal(t, DelegationUnknown, got.Status)
	require.Equal(t, "lookup limit reached", got.Error)
	require.Equal(t, 16, f.sentCount())
}

func TestDelegationHonoursTheTotalDeadline(t *testing.T) {
	c := NewDelegationChecker([]netip.AddrPort{netip.MustParseAddrPort("127.0.0.1:53")}, netguard.New(netguard.Options{}), nil)
	require.Equal(t, 10*time.Second, c.deadline)

	var calls int
	c.exchange = func(ctx context.Context, _ string, _ netip.AddrPort, _ *dns.Msg) (*dns.Msg, error) {
		calls++
		<-ctx.Done()
		return nil, ctx.Err()
	}
	c.deadline = 50 * time.Millisecond
	start := time.Now()
	got := c.Check(t.Context(), "example.com", fleetNS)
	require.Less(t, time.Since(start), 2*time.Second)
	require.Equal(t, DelegationUnknown, got.Status)
	require.Equal(t, "timed out", got.Error)
	require.Equal(t, 1, calls)
}

func TestDelegationRejectsInvalidDomains(t *testing.T) {
	f := newFakeDNS(t)
	for _, domain := range []string{"", "com", "bad..example.com", strings.Repeat("a", 64) + ".com"} {
		got := f.checker().Check(t.Context(), domain, fleetNS)
		require.Equal(t, DelegationUnknown, got.Status, domain)
		require.Equal(t, "invalid domain name", got.Error, domain)
	}
	require.Zero(t, f.sentCount())
}
