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
	var out []string
	for _, rr := range r.Answer {
		if txt, ok := rr.(*dns.TXT); ok {
			out = append(out, strings.Join(txt.Txt, ""))
		}
	}
	return out, nil
}
