package dnsprobe

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
	"golang.org/x/net/idna"

	"github.com/pidginhost/ph-panel/core/internal/netguard"
)

// Delegation statuses, after normalizing names and comparing NS as sets.
const (
	DelegationPointed      = "pointed"
	DelegationPartial      = "partial"
	DelegationNotPointed   = "not_pointed"
	DelegationNotDelegated = "not_delegated"
	DelegationUnknown      = "unknown"
)

const (
	delegationDeadline = 10 * time.Second
	maxExchanges       = 64
	maxAncestorSteps   = 16
	// parentQuorum is how many parent servers must answer before the
	// result is not marked as coming from a sole parent.
	parentQuorum = 2
	resolvConf   = "/etc/resolv.conf"
)

// Reasons reported in DelegationResult.Error. They are shown to customers,
// so none names a server or address.
var (
	errInvalidDomain = errors.New("invalid domain name")
	errNoResolver    = errors.New("no recursive resolver available")
	errResolver      = errors.New("recursive resolver did not answer")
	errNoParent      = errors.New("parent zone not found")
	errBudget        = errors.New("lookup limit reached")
	errFiltered      = errors.New("parent server address not allowed")
	errNoAnswer      = errors.New("no parent server answered")
	errMalformed     = errors.New("malformed response")
	errDisagree      = errors.New("parent servers disagree")
	errTimeout       = errors.New("timed out")
)

// DelegationResult is what a domain's parent zone says about it. Error is
// set only for DelegationUnknown.
type DelegationResult struct {
	Status     string
	ObservedNS []string
	SoleParent bool
	Error      string
}

// ExchangeFunc sends one query over network ("udp" or "tcp") to server.
type ExchangeFunc func(ctx context.Context, network string, server netip.AddrPort, m *dns.Msg) (*dns.Msg, error)

// DelegationChecker asks a domain's parent zone servers, without recursion,
// which nameservers the domain is delegated to. The recursive resolver only
// locates the parent; it is operator infrastructure and is not guarded.
// Every parent address passes the guard before each send.
type DelegationChecker struct {
	resolvers []netip.AddrPort
	guard     *netguard.Guard
	exchange  ExchangeFunc
	deadline  time.Duration
}

// NewDelegationChecker builds a checker. nil resolvers reads the system
// resolvers from /etc/resolv.conf on every check; nil exchange sends real
// queries.
func NewDelegationChecker(resolvers []netip.AddrPort, guard *netguard.Guard, ex ExchangeFunc) *DelegationChecker {
	if ex == nil {
		ex = exchange
	}
	return &DelegationChecker{resolvers: resolvers, guard: guard, exchange: ex, deadline: delegationDeadline}
}

// Check reports domain's delegation compared with the expected nameserver
// names. It never returns an error: any failure is DelegationUnknown with
// a reason.
func (c *DelegationChecker) Check(ctx context.Context, domain string, expected []string) DelegationResult {
	ctx, cancel := context.WithTimeout(ctx, c.deadline)
	defer cancel()
	w := &delegationWalk{c: c, ctx: ctx}
	res, err := w.check(domain, expected)
	if err != nil {
		if ctx.Err() != nil {
			err = errTimeout
		}
		return DelegationResult{Status: DelegationUnknown, Error: err.Error()}
	}
	return res
}

// delegationWalk is one check's state: its deadline and exchange budget.
type delegationWalk struct {
	c         *DelegationChecker
	ctx       context.Context
	resolvers []netip.AddrPort
	exchanges int
}

// parentAnswer is one parent server's view: delegated to ns, or not
// delegated at all.
type parentAnswer struct {
	notDelegated bool
	ns           []string
}

func (w *delegationWalk) check(domain string, expected []string) (DelegationResult, error) {
	name, ok := canonicalDomain(domain)
	if !ok {
		return DelegationResult{}, errInvalidDomain
	}
	w.resolvers = w.c.resolvers
	if w.resolvers == nil {
		w.resolvers = systemResolvers()
	}
	if len(w.resolvers) == 0 {
		return DelegationResult{}, errNoResolver
	}
	parent, err := w.parentZone(name)
	if err != nil {
		return DelegationResult{}, err
	}
	hosts, err := w.parentHosts(parent)
	if err != nil {
		return DelegationResult{}, err
	}
	answers, err := w.askParents(name, parent, hosts)
	if err != nil {
		return DelegationResult{}, err
	}
	first := answers[0]
	for _, a := range answers[1:] {
		if a.notDelegated != first.notDelegated || !slices.Equal(a.ns, first.ns) {
			return DelegationResult{}, errDisagree
		}
	}
	res := DelegationResult{SoleParent: len(answers) == 1}
	if first.notDelegated {
		res.Status = DelegationNotDelegated
		return res, nil
	}
	res.ObservedNS = first.ns
	res.Status = compareNS(first.ns, normalizeNames(expected))
	return res, nil
}

// parentZone walks name's ancestors, nearest first, until the resolver
// answers one's SOA query with that name's own SOA. The domain itself is
// skipped: its apex is the child zone, not the parent.
func (w *delegationWalk) parentZone(name string) (string, error) {
	labels := dns.SplitDomainName(name)
	for i := 1; i < len(labels); i++ {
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

// parentHosts returns the parent zone's NS host names, sorted.
func (w *delegationWalk) parentHosts(parent string) ([]string, error) {
	r, err := w.recurse(parent, dns.TypeNS)
	if err != nil {
		return nil, err
	}
	hosts := nsOwnedBy(r.Answer, parent)
	if len(hosts) == 0 {
		return nil, errNoParent
	}
	return hosts, nil
}

// askParents asks parent servers, one per NS host, until parentQuorum
// answered. An address the guard refuses is skipped without a send.
func (w *delegationWalk) askParents(name, parent string, hosts []string) ([]parentAnswer, error) {
	var answers []parentAnswer
	filtered := false
	for _, host := range hosts {
		if len(answers) == parentQuorum {
			break
		}
		a, err := w.askHost(name, parent, host, &filtered)
		if w.fatal(err) {
			return nil, err
		}
		if err == nil {
			answers = append(answers, a)
		}
	}
	switch {
	case len(answers) > 0:
		return answers, nil
	case filtered:
		return nil, errFiltered
	default:
		return nil, errNoAnswer
	}
}

// askHost tries host's IPv4 addresses, then its IPv6 ones, and returns the
// first parent answer.
func (w *delegationWalk) askHost(name, parent, host string, filtered *bool) (parentAnswer, error) {
	for _, qtype := range []uint16{dns.TypeA, dns.TypeAAAA} {
		r, err := w.recurse(dns.Fqdn(host), qtype)
		if w.fatal(err) {
			return parentAnswer{}, err
		}
		if err != nil {
			continue
		}
		for _, addr := range answerAddrs(r) {
			a, err := w.askParent(name, parent, netip.AddrPortFrom(addr, 53))
			if errors.Is(err, errFiltered) {
				*filtered = true
				continue
			}
			if w.fatal(err) || err == nil {
				return a, err
			}
		}
	}
	return parentAnswer{}, errNoAnswer
}

// askParent asks one parent server for name's NS without recursion and
// reads the referral. A server hosting the child too can answer from that
// zone, which does not establish its parent's delegation. A negative answer
// counts only with the parent's own SOA.
func (w *delegationWalk) askParent(name, parent string, server netip.AddrPort) (parentAnswer, error) {
	m := new(dns.Msg)
	m.SetQuestion(name, dns.TypeNS)
	m.RecursionDesired = false
	m.SetEdns0(1232, false)
	r, err := w.send(server, m, true)
	if err != nil {
		return parentAnswer{}, err
	}
	switch r.Rcode {
	case dns.RcodeNameError:
		if r.Authoritative && hasSOA(r.Ns, parent) {
			return parentAnswer{notDelegated: true}, nil
		}
	case dns.RcodeSuccess:
		if ns := nsOwnedBy(r.Ns, name); !r.Authoritative && len(r.Answer) == 0 && len(ns) > 0 {
			return parentAnswer{ns: ns}, nil
		}
		if r.Authoritative && len(r.Answer) == 0 && hasSOA(r.Ns, parent) {
			return parentAnswer{notDelegated: true}, nil
		}
	}
	return parentAnswer{}, errMalformed
}

// recurse asks the recursive resolvers in turn until one gives a NOERROR or
// NXDOMAIN answer.
func (w *delegationWalk) recurse(name string, qtype uint16) (*dns.Msg, error) {
	m := new(dns.Msg)
	m.SetQuestion(name, qtype)
	m.SetEdns0(1232, false)
	for _, resolver := range w.resolvers {
		r, err := w.send(resolver, m, false)
		if w.fatal(err) {
			return nil, err
		}
		if err == nil && (r.Rcode == dns.RcodeSuccess || r.Rcode == dns.RcodeNameError) {
			return r, nil
		}
	}
	return nil, errResolver
}

// send sends m over UDP and repeats it over TCP when the answer is
// truncated. A guarded server is vetted before each send and the vetted
// literal is what gets dialled.
func (w *delegationWalk) send(server netip.AddrPort, m *dns.Msg, guarded bool) (*dns.Msg, error) {
	r, err := w.sendOnce("udp", server, m, guarded)
	if err == nil && r.Truncated {
		r, err = w.sendOnce("tcp", server, m, guarded)
	}
	if err == nil && r.Truncated {
		return nil, errMalformed
	}
	return r, err
}

func (w *delegationWalk) sendOnce(network string, server netip.AddrPort, m *dns.Msg, guarded bool) (*dns.Msg, error) {
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	if guarded {
		addr, err := w.c.guard.Resolve(w.ctx, server.Addr().String(), false)
		if err != nil {
			return nil, errFiltered
		}
		server = netip.AddrPortFrom(addr, server.Port())
	}
	if w.exchanges == maxExchanges {
		return nil, errBudget
	}
	w.exchanges++
	ctx, cancel := context.WithTimeout(w.ctx, queryTimeout)
	defer cancel()
	r, err := w.c.exchange(ctx, network, server, m)
	if err != nil {
		return nil, err
	}
	if r == nil || !responseMatches(m, r) {
		return nil, errMalformed
	}
	return r, nil
}

// fatal reports an error that ends the whole check rather than one server.
func (w *delegationWalk) fatal(err error) bool {
	return err != nil && (errors.Is(err, errBudget) || w.ctx.Err() != nil)
}

func responseMatches(q, r *dns.Msg) bool {
	if r.Id != q.Id || !r.Response || len(r.Question) != 1 {
		return false
	}
	want, got := q.Question[0], r.Question[0]
	return strings.EqualFold(got.Name, want.Name) && got.Qtype == want.Qtype && got.Qclass == want.Qclass
}

// canonicalDomain returns domain as a lowercase absolute ASCII name of at
// least two labels.
func canonicalDomain(domain string) (string, bool) {
	ascii, err := idna.Lookup.ToASCII(strings.TrimSuffix(domain, "."))
	if err != nil || ascii == "" {
		return "", false
	}
	name := dns.Fqdn(strings.ToLower(ascii))
	if _, ok := dns.IsDomainName(name); !ok || dns.CountLabel(name) < 2 {
		return "", false
	}
	for _, label := range dns.SplitDomainName(name) {
		if label == "" || len(label) > 63 {
			return "", false
		}
	}
	return name, true
}

// nsOwnedBy returns the NS targets in rrs owned by owner, normalized.
func nsOwnedBy(rrs []dns.RR, owner string) []string {
	var ns []string
	for _, rr := range rrs {
		if n, ok := rr.(*dns.NS); ok && strings.EqualFold(n.Hdr.Name, owner) {
			ns = append(ns, n.Ns)
		}
	}
	return normalizeNames(ns)
}

func hasSOA(rrs []dns.RR, owner string) bool {
	return slices.ContainsFunc(rrs, func(rr dns.RR) bool {
		soa, ok := rr.(*dns.SOA)
		return ok && strings.EqualFold(soa.Hdr.Name, owner)
	})
}

func answerAddrs(r *dns.Msg) []netip.Addr {
	var out []netip.Addr
	for _, rr := range r.Answer {
		var ip []byte
		switch v := rr.(type) {
		case *dns.A:
			ip = v.A
		case *dns.AAAA:
			ip = v.AAAA
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			out = append(out, addr)
		}
	}
	return out
}

// normalizeNames lowercases names, drops the trailing dot and returns them
// as a sorted set.
func normalizeNames(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, strings.TrimSuffix(strings.ToLower(n), "."))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func compareNS(observed, expected []string) string {
	switch {
	case slices.Equal(observed, expected):
		return DelegationPointed
	case slices.ContainsFunc(observed, func(n string) bool { return slices.Contains(expected, n) }):
		return DelegationPartial
	default:
		return DelegationNotPointed
	}
}

func systemResolvers() []netip.AddrPort {
	cfg, err := dns.ClientConfigFromFile(resolvConf)
	if err != nil {
		return nil
	}
	port, err := strconv.ParseUint(cfg.Port, 10, 16)
	if err != nil {
		return nil
	}
	var out []netip.AddrPort
	for _, s := range cfg.Servers {
		if addr, err := netip.ParseAddr(s); err == nil {
			out = append(out, netip.AddrPortFrom(addr, uint16(port)))
		}
	}
	return out
}
