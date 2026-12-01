// Package dnsprobe asks one DNS server what it serves for a zone.
package dnsprobe

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/miekg/dns"
)

// queryTimeout bounds each query, so a dead server costs a few seconds.
const queryTimeout = 3 * time.Second

// exchange sends one query over network ("udp" or "tcp"). Tests replace it.
var exchange = func(ctx context.Context, network string, server netip.AddrPort, m *dns.Msg) (*dns.Msg, error) {
	c := &dns.Client{Net: network, Timeout: queryTimeout}
	r, _, err := c.ExchangeContext(ctx, m, server.String())
	return r, err
}

// QuerySOAAndNS asks server for zone's SOA and apex NS without recursion and
// returns the SOA MNAME and the NS names, lowercased, absolute and sorted.
// An answer that is not an authoritative NOERROR, or has no SOA, is an error.
func QuerySOAAndNS(ctx context.Context, server netip.AddrPort, zone string) (mname string, ns []string, err error) {
	zone = dns.Fqdn(zone)
	soa, err := query(ctx, server, zone, dns.TypeSOA)
	if err != nil {
		return "", nil, err
	}
	for _, rr := range soa.Answer {
		if s, ok := rr.(*dns.SOA); ok && strings.EqualFold(s.Hdr.Name, zone) {
			mname = strings.ToLower(dns.Fqdn(s.Ns))
		}
	}
	if mname == "" {
		return "", nil, fmt.Errorf("%s at %s: no SOA in the answer", zone, server)
	}
	nsResp, err := query(ctx, server, zone, dns.TypeNS)
	if err != nil {
		return "", nil, err
	}
	ns = []string{}
	for _, rr := range nsResp.Answer {
		if n, ok := rr.(*dns.NS); ok && strings.EqualFold(n.Hdr.Name, zone) {
			ns = append(ns, strings.ToLower(dns.Fqdn(n.Ns)))
		}
	}
	slices.Sort(ns)
	return mname, ns, nil
}

// query sends one question over UDP and repeats it over TCP when the UDP
// answer is truncated.
func query(ctx context.Context, server netip.AddrPort, zone string, qtype uint16) (*dns.Msg, error) {
	m := new(dns.Msg)
	m.SetQuestion(zone, qtype)
	m.RecursionDesired = false
	r, err := exchangeWithin(ctx, "udp", server, m)
	if err == nil && r != nil && r.Truncated {
		r, err = exchangeWithin(ctx, "tcp", server, m)
	}
	name := dns.TypeToString[qtype]
	switch {
	case err != nil:
		return nil, fmt.Errorf("%s %s at %s: %w", zone, name, server, err)
	case r == nil:
		return nil, fmt.Errorf("%s %s at %s: no answer", zone, name, server)
	case !r.Response || r.Opcode != dns.OpcodeQuery || len(r.Question) != 1 ||
		!strings.EqualFold(r.Question[0].Name, zone) || r.Question[0].Qtype != qtype || r.Question[0].Qclass != dns.ClassINET:
		return nil, fmt.Errorf("%s %s at %s: response does not match the question", zone, name, server)
	case r.Truncated:
		return nil, fmt.Errorf("%s %s at %s: truncated TCP answer", zone, name, server)
	case r.Rcode != dns.RcodeSuccess:
		return nil, fmt.Errorf("%s %s at %s: answered %s", zone, name, server, dns.RcodeToString[r.Rcode])
	case !r.Authoritative:
		return nil, fmt.Errorf("%s %s at %s: answer is not authoritative", zone, name, server)
	}
	return r, nil
}

func exchangeWithin(ctx context.Context, network string, server netip.AddrPort, m *dns.Msg) (*dns.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	return exchange(ctx, network, server, m)
}

// ZoneAbsent asks server for zone's SOA without recursion and returns nil
// only when the server answered and is not authoritative for zone: it
// refuses, says it is not authoritative, or answers from a parent zone.
// No answer, a server failure or an authoritative SOA at the zone apex is
// an error: the zone may still be served there.
func ZoneAbsent(ctx context.Context, server netip.AddrPort, zone string) error {
	zone = dns.Fqdn(zone)
	m := new(dns.Msg)
	m.SetQuestion(zone, dns.TypeSOA)
	m.RecursionDesired = false
	r, err := exchangeWithin(ctx, "udp", server, m)
	if err == nil && r != nil && r.Truncated {
		r, err = exchangeWithin(ctx, "tcp", server, m)
	}
	switch {
	case err != nil:
		return fmt.Errorf("%s SOA at %s: %w", zone, server, err)
	case r == nil || !r.Response || len(r.Question) != 1 || !strings.EqualFold(r.Question[0].Name, zone):
		return fmt.Errorf("%s SOA at %s: response does not match the question", zone, server)
	case r.Rcode == dns.RcodeRefused || r.Rcode == dns.RcodeNotAuth:
		return nil
	case r.Rcode != dns.RcodeSuccess && r.Rcode != dns.RcodeNameError:
		return fmt.Errorf("%s SOA at %s: answered %s", zone, server, dns.RcodeToString[r.Rcode])
	case !r.Authoritative:
		return nil
	}
	for _, rr := range r.Answer {
		if s, ok := rr.(*dns.SOA); ok && strings.EqualFold(s.Hdr.Name, zone) {
			return fmt.Errorf("%s at %s: still served", zone, server)
		}
	}
	return nil
}
