// Package dnsprobetest runs a local DNS server for tests that probe one.
package dnsprobetest

import (
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/miekg/dns"
)

// Serve answers with h on one loopback port over UDP and TCP until the test
// ends and returns that address.
func Serve(t testing.TB, h dns.Handler) netip.AddrPort {
	t.Helper()
	for range 20 {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen udp: %v", err)
		}
		// The kernel picked the UDP port; TCP on it can be taken, so retry.
		ln, err := net.Listen("tcp", pc.LocalAddr().String())
		if err != nil {
			_ = pc.Close()
			continue
		}
		udp := &dns.Server{PacketConn: pc, Handler: h}
		tcp := &dns.Server{Listener: ln, Handler: h}
		go func() { _ = udp.ActivateAndServe() }()
		go func() { _ = tcp.ActivateAndServe() }()
		t.Cleanup(func() {
			_ = udp.Shutdown()
			_ = tcp.Shutdown()
		})
		return netip.MustParseAddrPort(pc.LocalAddr().String())
	}
	t.Fatal("no loopback port free for both UDP and TCP")
	return netip.AddrPort{}
}

// Zone answers SOA and NS queries for zone authoritatively with mname as
// the SOA MNAME and ns as the NS set, and REFUSED for any other name.
func Zone(zone, mname string, ns []string) dns.HandlerFunc {
	return func(w dns.ResponseWriter, req *dns.Msg) {
		resp := new(dns.Msg)
		resp.SetReply(req)
		q := req.Question[0]
		if !strings.EqualFold(q.Name, dns.Fqdn(zone)) {
			resp.Rcode = dns.RcodeRefused
			_ = w.WriteMsg(resp)
			return
		}
		resp.Authoritative = true
		hdr := func(t uint16) dns.RR_Header {
			return dns.RR_Header{Name: q.Name, Rrtype: t, Class: dns.ClassINET, Ttl: 300}
		}
		switch q.Qtype {
		case dns.TypeSOA:
			resp.Answer = append(resp.Answer, &dns.SOA{Hdr: hdr(dns.TypeSOA), Ns: mname,
				Mbox: "hostmaster." + dns.Fqdn(zone), Serial: 1, Refresh: 3600, Retry: 900, Expire: 1209600, Minttl: 300})
		case dns.TypeNS:
			for _, n := range ns {
				resp.Answer = append(resp.Answer, &dns.NS{Hdr: hdr(dns.TypeNS), Ns: n})
			}
		}
		_ = w.WriteMsg(resp)
	}
}
