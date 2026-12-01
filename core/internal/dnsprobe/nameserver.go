package dnsprobe

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/miekg/dns"
)

// NameserverResult is what public DNS says about a nameserver host name.
// Error is set when any part could not be determined; the other fields
// are then incomplete and must not be trusted.
type NameserverResult struct {
	// CNAME is set when the name is an alias, which a nameserver may not be.
	CNAME bool
	A     []netip.Addr
	AAAA  []netip.Addr
	// GlueRequired is set when the zone holding the name is delegated to
	// the name itself, so its parent must publish glue for it.
	GlueRequired bool
	Glue         []netip.Addr
	Error        string
}

// Nameserver resolves host's A and AAAA records through the recursive
// resolvers and, when the zone holding host is delegated to host, reads
// the glue the parent zone's servers publish for it. Parent servers are
// vetted by the guard like every delegation query.
func (c *DelegationChecker) Nameserver(ctx context.Context, host string) NameserverResult {
	ctx, cancel := context.WithTimeout(ctx, c.deadline)
	defer cancel()
	w := &delegationWalk{c: c, ctx: ctx}
	res, err := w.nameserver(host)
	if err != nil {
		if ctx.Err() != nil {
			err = errTimeout
		}
		return NameserverResult{Error: err.Error()}
	}
	return res
}

func (w *delegationWalk) nameserver(host string) (NameserverResult, error) {
	name, ok := canonicalDomain(host)
	if !ok {
		return NameserverResult{}, errInvalidDomain
	}
	w.resolvers = w.c.resolvers
	if w.resolvers == nil {
		w.resolvers = systemResolvers()
	}
	if len(w.resolvers) == 0 {
		return NameserverResult{}, errNoResolver
	}
	var res NameserverResult
	for _, qtype := range []uint16{dns.TypeA, dns.TypeAAAA} {
		r, err := w.recurse(name, qtype)
		if err != nil {
			return NameserverResult{}, err
		}
		for _, rr := range r.Answer {
			switch v := rr.(type) {
			case *dns.CNAME, *dns.DNAME:
				res.CNAME = true
			case *dns.A:
				if a, ok := netip.AddrFromSlice(v.A); ok && strings.EqualFold(v.Hdr.Name, name) {
					res.A = append(res.A, a.Unmap())
				}
			case *dns.AAAA:
				if a, ok := netip.AddrFromSlice(v.AAAA); ok && strings.EqualFold(v.Hdr.Name, name) {
					res.AAAA = append(res.AAAA, a)
				}
			}
		}
	}
	if res.CNAME {
		return res, nil
	}
	zone, err := w.enclosingZone(name)
	if err != nil {
		return NameserverResult{}, err
	}
	if dns.CountLabel(zone) < 2 {
		return res, nil // a top-level zone has no registrar glue to check
	}
	parent, err := w.parentZone(zone)
	if err != nil {
		return NameserverResult{}, err
	}
	hosts, err := w.parentHosts(parent)
	if err != nil {
		return NameserverResult{}, err
	}
	ref, err := w.askReferrals(zone, parent, hosts, name)
	if err != nil {
		return NameserverResult{}, err
	}
	if slices.Contains(ref.ns, strings.TrimSuffix(name, ".")) {
		res.GlueRequired = true
		res.Glue = ref.glue[name]
	}
	return res, nil
}

// enclosingZone returns the nearest zone apex at or above name, as the
// resolver reports it.
func (w *delegationWalk) enclosingZone(name string) (string, error) {
	labels := dns.SplitDomainName(name)
	for i := range labels {
		if i > maxAncestorSteps {
			return "", errBudget
		}
		ancestor := dns.Fqdn(strings.Join(labels[i:], "."))
		r, err := w.recurse(ancestor, dns.TypeSOA)
		if err != nil {
			return "", err
		}
		for _, rr := range r.Answer {
			if soa, ok := rr.(*dns.SOA); ok && strings.EqualFold(soa.Hdr.Name, ancestor) {
				return ancestor, nil
			}
		}
	}
	return "", errNoParent
}

// parentReferral is a parent server's delegation of a zone: its NS names and
// the glue addresses by absolute lowercase host name.
type parentReferral struct {
	ns   []string
	glue map[string][]netip.Addr
}

// askReferrals asks parent servers, one per NS host, until parentQuorum
// answered, and requires agreement on the delegation and the host's glue.
// Unrelated additional records may differ between otherwise valid answers.
func (w *delegationWalk) askReferrals(zone, parent string, hosts []string, name string) (parentReferral, error) {
	var answers []parentReferral
	filtered := false
	for _, host := range hosts {
		if len(answers) == parentQuorum {
			break
		}
		a, err := w.askHostReferral(zone, parent, host, &filtered)
		if w.fatal(err) {
			return parentReferral{}, err
		}
		if err == nil {
			answers = append(answers, a)
		}
	}
	switch {
	case len(answers) == 0 && filtered:
		return parentReferral{}, errFiltered
	case len(answers) == 0:
		return parentReferral{}, errNoAnswer
	}
	for _, a := range answers[1:] {
		if !slices.Equal(a.ns, answers[0].ns) || !slices.Equal(a.glue[name], answers[0].glue[name]) {
			return parentReferral{}, errDisagree
		}
	}
	return answers[0], nil
}

func (w *delegationWalk) askHostReferral(zone, parent, host string, filtered *bool) (parentReferral, error) {
	for _, qtype := range []uint16{dns.TypeA, dns.TypeAAAA} {
		r, err := w.recurse(dns.Fqdn(host), qtype)
		if w.fatal(err) {
			return parentReferral{}, err
		}
		if err != nil {
			continue
		}
		for _, addr := range answerAddrs(r) {
			a, err := w.askReferral(zone, netip.AddrPortFrom(addr, 53))
			if errors.Is(err, errFiltered) {
				*filtered = true
				continue
			}
			if w.fatal(err) || err == nil {
				return a, err
			}
		}
	}
	return parentReferral{}, errNoAnswer
}

// askReferral asks one parent server for zone's NS without recursion and
// reads the referral with its glue. Anything but a referral (including an
// authoritative answer from a server that also hosts the child) is
// malformed for this purpose.
func (w *delegationWalk) askReferral(zone string, server netip.AddrPort) (parentReferral, error) {
	m := new(dns.Msg)
	m.SetQuestion(zone, dns.TypeNS)
	m.RecursionDesired = false
	m.SetEdns0(1232, false)
	r, err := w.send(server, m, true)
	if err != nil {
		return parentReferral{}, err
	}
	ns := nsOwnedBy(r.Ns, zone)
	if r.Rcode != dns.RcodeSuccess || r.Authoritative || len(r.Answer) != 0 || len(ns) == 0 {
		return parentReferral{}, errMalformed
	}
	ref := parentReferral{ns: ns, glue: map[string][]netip.Addr{}}
	for _, rr := range r.Extra {
		owner := strings.ToLower(dns.Fqdn(rr.Header().Name))
		switch v := rr.(type) {
		case *dns.A:
			if a, ok := netip.AddrFromSlice(v.A); ok {
				ref.glue[owner] = append(ref.glue[owner], a.Unmap())
			}
		case *dns.AAAA:
			if a, ok := netip.AddrFromSlice(v.AAAA); ok {
				ref.glue[owner] = append(ref.glue[owner], a)
			}
		}
	}
	for owner := range ref.glue {
		slices.SortFunc(ref.glue[owner], func(a, b netip.Addr) int { return a.Compare(b) })
		ref.glue[owner] = slices.Compact(ref.glue[owner])
	}
	return ref, nil
}

// ProbeTransports sends one query to server over UDP and one over TCP,
// without recursion, and returns an error naming the transport that got
// no well-formed answer. Any response code counts: this only proves the
// port answers DNS. server must be an operator-entered address.
func ProbeTransports(ctx context.Context, server netip.AddrPort) error {
	for _, network := range []string{"udp", "tcp"} {
		m := new(dns.Msg)
		m.SetQuestion(".", dns.TypeSOA)
		m.RecursionDesired = false
		r, err := exchangeWithin(ctx, network, server, m)
		switch {
		case err != nil:
			return fmt.Errorf("no DNS answer over %s at %s: %w", strings.ToUpper(network), server, err)
		case r == nil || !responseMatches(m, r):
			return fmt.Errorf("no DNS answer over %s at %s: response does not match the question", strings.ToUpper(network), server)
		}
	}
	return nil
}
