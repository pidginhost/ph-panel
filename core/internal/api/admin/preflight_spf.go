package admin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
)

type spfResolver interface {
	LookupTXT(context.Context, string) ([]string, error)
	LookupMX(context.Context, string) ([]*net.MX, error)
	LookupNetIP(context.Context, string, string) ([]netip.Addr, error)
}

func checkSRSDomainSPFWithResolver(ctx context.Context, resolver spfResolver, hostname, ip, ipv6 string) PreflightCheck {
	hostname = strings.TrimSuffix(strings.TrimSpace(hostname), ".")
	c := PreflightCheck{Name: "SRS domain SPF", Status: "pending", Detail: "hostname or IP address not yet known"}
	var addresses []netip.Addr
	for _, raw := range []string{ip, ipv6} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		addr, err := netip.ParseAddr(raw)
		if err != nil || addr.Zone() != "" {
			return c
		}
		addresses = append(addresses, addr.Unmap())
	}
	if hostname == "" || len(addresses) == 0 {
		return c
	}

	// Use absolute names so resolver search domains cannot change the policy.
	domain := hostname + "."
	c.Status = "warn"
	c.Hint = "Retry the SPF check when DNS is available."
	records, err := resolver.LookupTXT(ctx, domain)
	if err != nil && !isDNSNotFound(err) {
		c.Detail = "TXT lookup error: " + err.Error()
		return c
	}
	var policy string
	for _, record := range records {
		version, _, _ := strings.Cut(record, " ")
		if !strings.EqualFold(version, "v=spf1") {
			continue
		}
		if policy != "" {
			c.Detail = "multiple SPF records on " + hostname
			c.Hint = "Combine the authorized senders into one SPF record."
			return c
		}
		policy = record
	}
	if policy == "" {
		c.Detail = "no SPF record on " + hostname
		c.Hint = "Publish one SPF TXT record on " + hostname + ". Use \"v=spf1 a -all\" if only its A and AAAA addresses send mail."
		return c
	}

	terms, err := parseSPFTerms(policy)
	if err != nil {
		c.Detail = err.Error()
		c.Hint = "Check the existing SPF record on " + hostname + " for syntax and authorized senders."
		return c
	}
	for _, addr := range addresses {
		ok, err := spfAuthorizes(ctx, resolver, domain, addr, terms)
		if err != nil {
			c.Detail = "SPF check: " + err.Error()
			return c
		}
		if !ok {
			c.Detail = "could not confirm SPF authorization for " + addr.String() + " on " + hostname
			c.Hint = "Verify the sending address in the existing SPF record. This check does not follow include: or redirect=."
			return c
		}
	}
	return PreflightCheck{Name: c.Name, Status: "ok"}
}

type spfTerm struct {
	kind   string
	pass   bool
	prefix netip.Prefix
}

var spfModifierName = regexp.MustCompile(`^[a-z][a-z0-9._-]*$`)

// Validate the direct mechanisms before matching. A malformed address
// invalidates the policy even when a preceding mechanism matches.
func parseSPFTerms(policy string) ([]spfTerm, error) {
	for _, r := range policy {
		if r < ' ' || r > '~' {
			return nil, errors.New("invalid characters in SPF record")
		}
	}
	var terms []spfTerm
	modifiers := make(map[string]bool)
	for _, field := range strings.Fields(strings.ToLower(policy))[1:] {
		if name, value, ok := strings.Cut(field, "="); ok && spfModifierName.MatchString(name) {
			if name == "redirect" || name == "exp" {
				if modifiers[name] || value == "" {
					return nil, errors.New("duplicate or empty SPF modifier")
				}
				modifiers[name] = true
			}
			continue
		}
		pass := true
		if strings.ContainsRune("+-~?", rune(field[0])) {
			pass = field[0] == '+'
			field = field[1:]
		}
		kind, value, _ := strings.Cut(field, ":")
		term := spfTerm{kind: kind, pass: pass}
		switch {
		case field == "all":
			// A blanket policy is not evidence that the node is listed.
			return terms, nil
		case field == "a" || field == "mx" || (kind == "include" && value != ""):
			// DNS terms are evaluated in order for each sending address.
		case kind == "ip4" || kind == "ip6":
			if !strings.Contains(value, "/") {
				if kind == "ip4" {
					value += "/32"
				} else {
					value += "/128"
				}
			}
			prefix, err := netip.ParsePrefix(value)
			if err != nil || prefix.Addr().Is4() != (kind == "ip4") {
				return nil, errors.New("invalid SPF address or prefix")
			}
			term.prefix = prefix
		default:
			return nil, errors.New("unsupported or invalid SPF mechanism")
		}
		terms = append(terms, term)
	}
	return terms, nil
}

const spfLookupLimit = 10

func spfAuthorizes(ctx context.Context, r spfResolver, domain string, addr netip.Addr, terms []spfTerm) (bool, error) {
	network := "ip4"
	if addr.Is6() {
		network = "ip6"
	}
	lookups := 0
	checked := make(map[string]bool)
	for _, term := range terms {
		if term.prefix.IsValid() {
			if term.prefix.Contains(addr) {
				return term.pass, nil
			}
			continue
		}
		lookups++
		if lookups > spfLookupLimit {
			return false, nil
		}
		if term.kind == "include" {
			// We do not recurse. A non-pass include could override a later allow.
			if !term.pass {
				return false, nil
			}
			continue
		}
		// Repeated bare mechanisms still count against the lookup limit,
		// but their addresses already failed to match this sender.
		if checked[term.kind] {
			continue
		}
		checked[term.kind] = true
		hosts := []string{domain}
		if term.kind == "mx" {
			mxs, err := r.LookupMX(ctx, domain)
			if err != nil && !isDNSNotFound(err) {
				return false, fmt.Errorf("looking up MX for %s: %w", domain, err)
			}
			if len(mxs) > spfLookupLimit {
				return false, nil
			}
			hosts = nil
			for _, mx := range mxs {
				if mx.Host != "." {
					hosts = append(hosts, mx.Host)
				}
			}
		}
		for _, host := range hosts {
			ips, err := r.LookupNetIP(ctx, network, host)
			if err != nil && !isDNSNotFound(err) {
				return false, fmt.Errorf("looking up addresses for %s: %w", host, err)
			}
			for _, ip := range ips {
				if ip.Unmap() == addr {
					return term.pass, nil
				}
			}
		}
	}
	return false, nil
}
