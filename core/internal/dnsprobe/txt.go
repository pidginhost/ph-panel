package dnsprobe

import (
	"context"
	"strings"

	"github.com/miekg/dns"
)

// LookupTXT returns the TXT values at name through the recursive resolver,
// each record's strings joined. A name with no TXT records gives none. name
// must already be ASCII; it may carry labels such as _service that are not
// hostnames.
func (c *DelegationChecker) LookupTXT(ctx context.Context, name string) ([]string, error) {
	fqdn := dns.Fqdn(strings.ToLower(strings.TrimSuffix(name, ".")))
	if _, ok := dns.IsDomainName(fqdn); !ok || dns.CountLabel(fqdn) < 2 || strings.Contains(fqdn, "..") {
		return nil, errInvalidDomain
	}
	ctx, cancel := context.WithTimeout(ctx, c.deadline)
	defer cancel()
	w := &delegationWalk{c: c, ctx: ctx, resolvers: c.resolvers}
	if w.resolvers == nil {
		w.resolvers = systemResolvers()
	}
	if len(w.resolvers) == 0 {
		return nil, errNoResolver
	}
	r, err := w.recurse(fqdn, dns.TypeTXT)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errTimeout
		}
		return nil, err
	}
	if r.Rcode != dns.RcodeSuccess {
		return nil, nil
	}
	// A recursive reply can contain several owners, in any order.
	// Only the queried name's CNAME chain can supply its TXT records.
	aliases := make(map[string]string)
	for _, rr := range r.Answer {
		if alias, ok := rr.(*dns.CNAME); ok && alias.Hdr.Class == dns.ClassINET {
			owner := strings.ToLower(alias.Hdr.Name)
			target := strings.ToLower(alias.Target)
			if prev, exists := aliases[owner]; exists && prev != target {
				return nil, errMalformed
			}
			aliases[owner] = target
		}
	}
	for hops := 0; aliases[fqdn] != ""; hops++ {
		if hops >= len(aliases) {
			return nil, errMalformed
		}
		fqdn = aliases[fqdn]
	}
	var out []string
	for _, rr := range r.Answer {
		if txt, ok := rr.(*dns.TXT); ok && txt.Hdr.Class == dns.ClassINET && strings.EqualFold(txt.Hdr.Name, fqdn) {
			out = append(out, strings.Join(txt.Txt, ""))
		}
	}
	return out, nil
}
