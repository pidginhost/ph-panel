package admin

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
)

type fakeHostLookup func(context.Context, string) ([]string, error)

func (f fakeHostLookup) LookupHost(ctx context.Context, name string) ([]string, error) {
	return f(ctx, name)
}

func TestCheckMailDNSBLOkWhenAddressIsNotListed(t *testing.T) {
	var queries []string
	check := checkMailDNSBLWithResolver(context.Background(), fakeHostLookup(
		func(_ context.Context, name string) ([]string, error) {
			queries = append(queries, name)
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		},
	), "203.0.113.7", []string{"rbl-a.test", "rbl-b.test"})

	if check.Status != "ok" {
		t.Fatalf("expected ok, got %+v", check)
	}
	wantQueries := []string{"7.113.0.203.rbl-a.test", "7.113.0.203.rbl-b.test"}
	if len(queries) != len(wantQueries) {
		t.Fatalf("queries = %v, want %v", queries, wantQueries)
	}
	for i := range wantQueries {
		if queries[i] != wantQueries[i] {
			t.Fatalf("query[%d] = %q, want %q", i, queries[i], wantQueries[i])
		}
	}
}

func TestCheckMailDNSBLFailsWhenAddressIsListed(t *testing.T) {
	check := checkMailDNSBLWithResolver(context.Background(), fakeHostLookup(
		func(_ context.Context, name string) ([]string, error) {
			if name == "7.113.0.203.rbl-b.test" {
				return []string{"127.0.0.2"}, nil
			}
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		},
	), "203.0.113.7", []string{"rbl-a.test", "rbl-b.test"})

	if check.Status != "fail" {
		t.Fatalf("expected fail, got %+v", check)
	}
	if check.Detail != "listed by rbl-b.test: 127.0.0.2" {
		t.Fatalf("detail = %q", check.Detail)
	}
}

func TestCheckMailDNSBLWarnsOnLookupErrorsWithoutListing(t *testing.T) {
	check := checkMailDNSBLWithResolver(context.Background(), fakeHostLookup(
		func(_ context.Context, name string) ([]string, error) {
			if name == "7.113.0.203.rbl-a.test" {
				return nil, errors.New("resolver timeout")
			}
			return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
		},
	), "203.0.113.7", []string{"rbl-a.test", "rbl-b.test"})

	if check.Status != "warn" {
		t.Fatalf("expected warn, got %+v", check)
	}
	if check.Detail != "rbl-a.test lookup error: resolver timeout" {
		t.Fatalf("detail = %q", check.Detail)
	}
}

func TestCheckMailDNSBLHandlesMissingOrUnsupportedIP(t *testing.T) {
	for _, ip := range []string{"", "not-an-ip", "2001:db8::1"} {
		check := checkMailDNSBLWithResolver(context.Background(), fakeHostLookup(
			func(_ context.Context, _ string) ([]string, error) {
				t.Fatal("resolver should not be called")
				return nil, nil
			},
		), ip, []string{"rbl.test"})

		if check.Status != "pending" {
			t.Fatalf("expected pending for %q, got %+v", ip, check)
		}
	}
}

type fakeSPFResolver struct {
	txt          func(context.Context, string) ([]string, error)
	mx           []*net.MX
	ips          map[string][]netip.Addr
	mxErr, ipErr error
}

func (f fakeSPFResolver) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return f.txt(ctx, name)
}

func (f fakeSPFResolver) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	if name != "mx1.example.net." {
		return nil, errors.New("unexpected MX domain")
	}
	return f.mx, f.mxErr
}

func (f fakeSPFResolver) LookupNetIP(_ context.Context, network, name string) ([]netip.Addr, error) {
	return f.ips[network+" "+name], f.ipErr
}

// Forwarded mail leaves with an SRS sender on the node hostname, so that
// name needs an SPF record that lists the node.
func TestCheckSRSDomainSPF(t *testing.T) {
	notFound := &net.DNSError{Err: "no such host", Name: "mx1.example.net", IsNotFound: true}
	for _, tc := range []struct {
		name    string
		ip      string
		ipv6    string
		records []string
		err     error
		want    string
	}{
		{name: "a mechanism", ip: "203.0.113.7", records: []string{"v=spf1 a -all"}, want: "ok"},
		{name: "mx mechanism", ip: "203.0.113.7", records: []string{"google-site-verification=x", "v=spf1 +mx ~all"}, want: "ok"},
		{name: "node ipv4", ip: "203.0.113.7", records: []string{"v=spf1 ip4:203.0.113.7 -all"}, want: "ok"},
		{name: "node ipv4 range", ip: "203.0.113.7", records: []string{"V=SPF1 ip4:203.0.113.0/24 -all"}, want: "ok"},
		{name: "node ipv6", ip: "2001:db8::25", records: []string{"v=spf1 ip6:2001:db8::/64 -all"}, want: "ok"},
		{name: "A does not match", ip: "192.0.2.1", records: []string{"v=spf1 a -all"}, want: "warn"},
		{name: "AAAA matches", ip: "2001:db8::25", records: []string{"v=spf1 A -all"}, want: "ok"},
		{name: "MX does not match", ip: "192.0.2.1", records: []string{"v=spf1 mx -all"}, want: "warn"},
		{name: "multiple policies", ip: "203.0.113.7", records: []string{"v=spf1 a", "V=SPF1 -all"}, want: "warn"},
		{name: "version boundary", ip: "203.0.113.7", records: []string{"v=spf10 a", "v=spf1\ta", " v=spf1 a"}, want: "warn"},
		{name: "unreachable allow", ip: "203.0.113.7", records: []string{"v=spf1 -all a"}, want: "warn"},
		{name: "earlier deny", ip: "203.0.113.7", records: []string{"v=spf1 -ip4:203.0.113.0/24 a"}, want: "warn"},
		{name: "earlier softfail", ip: "203.0.113.7", records: []string{"v=spf1 ~a ip4:203.0.113.7"}, want: "warn"},
		{name: "earlier neutral", ip: "203.0.113.7", records: []string{"v=spf1 ?mx a"}, want: "warn"},
		{name: "nonmatching deny", ip: "203.0.113.7", records: []string{"v=spf1 -ip4:192.0.2.1 +a"}, want: "ok"},
		{name: "ip4 with v6", ip: "2001:db8::25", records: []string{"v=spf1 ip4:2001:db8::/64"}, want: "warn"},
		{name: "ip6 with v4", ip: "203.0.113.7", records: []string{"v=spf1 ip6:203.0.113.7"}, want: "warn"},
		{name: "mapped range", ip: "203.0.113.7", records: []string{"v=spf1 ip6:::ffff:203.0.113.0/120"}, want: "warn"},
		{name: "invalid prefix", ip: "203.0.113.7", records: []string{"v=spf1 a ip4:192.0.2.1/33 -all"}, want: "warn"},
		{name: "unknown mechanism", ip: "203.0.113.7", records: []string{"v=spf1 invalid a -all"}, want: "warn"},
		{name: "IPv6 only", ipv6: "2001:db8::25", records: []string{"v=spf1 a -all"}, want: "ok"},
		{name: "dual stack missing IPv6", ip: "203.0.113.7", ipv6: "2001:db8::25", records: []string{"v=spf1 ip4:203.0.113.7 -all"}, want: "warn"},
		{name: "dual stack missing IPv4", ip: "203.0.113.7", ipv6: "2001:db8::25", records: []string{"v=spf1 ip6:2001:db8::/64 -all"}, want: "warn"},
		{name: "dual stack", ip: "203.0.113.7", ipv6: "2001:db8::25", records: []string{"v=spf1 ip6:2001:db8::/64 mx -all"}, want: "ok"},
		{name: "duplicate redirect", ip: "203.0.113.7", records: []string{"v=spf1 a redirect=example.net redirect=example.org"}, want: "warn"},
		{name: "empty redirect", ip: "203.0.113.7", records: []string{"v=spf1 a redirect="}, want: "warn"},
		{name: "unknown modifier ignored", ip: "203.0.113.7", records: []string{"v=spf1 x-note=example a"}, want: "ok"},
		{name: "earlier direct match", ip: "203.0.113.7", records: []string{"v=spf1 a -include:example.net -all"}, want: "ok"},
		{name: "negative include", ip: "203.0.113.7", records: []string{"v=spf1 -include:example.net a"}, want: "warn"},
		{name: "redirect only", ip: "203.0.113.7", records: []string{"v=spf1 redirect=example.net"}, want: "warn"},
		{name: "direct after include", ip: "203.0.113.7", records: []string{"v=spf1 include:example.net a -all"}, want: "ok"},
		{name: "other address", ip: "203.0.113.7", records: []string{"v=spf1 ip4:198.51.100.1 -all"}, want: "warn"},
		{name: "include only", ip: "203.0.113.7", records: []string{"v=spf1 include:_spf.example.net -all"}, want: "warn"},
		{name: "failing qualifier", ip: "203.0.113.7", records: []string{"v=spf1 -a ~all"}, want: "warn"},
		{name: "no spf record", ip: "203.0.113.7", records: []string{"some=thing"}, want: "warn"},
		{name: "no txt", ip: "203.0.113.7", err: notFound, want: "warn"},
		{name: "lookup error", ip: "203.0.113.7", err: errors.New("resolver timeout"), want: "warn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked string
			resolver := fakeSPFResolver{
				txt: func(_ context.Context, name string) ([]string, error) {
					asked = name
					return tc.records, tc.err
				},
				mx: []*net.MX{{Host: "other.example.net."}, {Host: "mail.example.net."}},
				ips: map[string][]netip.Addr{
					"ip4 mx1.example.net.":  {netip.MustParseAddr("203.0.113.7")},
					"ip4 mail.example.net.": {netip.MustParseAddr("203.0.113.7")},
					"ip6 mx1.example.net.":  {netip.MustParseAddr("2001:db8::25")},
				},
			}
			check := checkSRSDomainSPFWithResolver(context.Background(), resolver, "mx1.example.net", tc.ip, tc.ipv6)
			if check.Status != tc.want {
				t.Fatalf("status = %q, want %q (%+v)", check.Status, tc.want, check)
			}
			if asked != "mx1.example.net." {
				t.Fatalf("looked up %q", asked)
			}
			if check.Name != "SRS domain SPF" {
				t.Fatalf("name = %q", check.Name)
			}
			if tc.want == "warn" && (check.Hint == "" || check.Detail == "") {
				t.Fatal("a warning needs a hint and detail")
			}
			if tc.want == "ok" && check.Hint != "" {
				t.Fatalf("unexpected hint on pass: %s", check.Hint)
			}
			if strings.Contains(check.Hint, "Publish") != strings.HasPrefix(check.Detail, "no SPF record") {
				t.Fatalf("suggest publishing only for a missing record: %+v", check)
			}
		})
	}
}

func TestCheckSRSDomainSPFWaitsForHostnameAndIP(t *testing.T) {
	for _, tc := range [][2]string{{"", "203.0.113.7"}, {"mx1.example.net", ""}, {"mx1.example.net", "bad"}} {
		resolver := fakeSPFResolver{txt: func(context.Context, string) ([]string, error) {
			t.Fatal("resolver should not be called")
			return nil, nil
		}}
		check := checkSRSDomainSPFWithResolver(context.Background(), resolver, tc[0], tc[1], "")
		if check.Status != "pending" {
			t.Fatalf("expected pending for %v, got %+v", tc, check)
		}
	}
}

func TestSRSSPFResolverFailures(t *testing.T) {
	for _, tc := range []struct {
		name, policy string
		resolver     fakeSPFResolver
		wantRetry    bool
	}{
		{"A timeout", "v=spf1 a ip4:203.0.113.7", fakeSPFResolver{ipErr: context.DeadlineExceeded}, true},
		{"MX timeout", "v=spf1 mx ip4:203.0.113.7", fakeSPFResolver{mxErr: context.DeadlineExceeded}, true},
		{"no MX", "v=spf1 mx -all", fakeSPFResolver{mxErr: &net.DNSError{IsNotFound: true}}, false},
		{"null MX", "v=spf1 mx -all", fakeSPFResolver{mx: []*net.MX{{Host: "."}}, ipErr: context.DeadlineExceeded}, false},
		{"MX address timeout", "v=spf1 mx -all", fakeSPFResolver{mx: []*net.MX{{Host: "mail.example.net."}}, ipErr: context.DeadlineExceeded}, true},
		{"too many MX records", "v=spf1 mx -all", fakeSPFResolver{mx: make([]*net.MX, 11)}, false},
		{"include lookup limit", "v=spf1 " + strings.Repeat("include:example.net ", 11) + "ip4:203.0.113.7", fakeSPFResolver{}, false},
		{"too many DNS terms", "v=spf1 " + strings.Repeat("a ", 11) + "ip4:203.0.113.7", fakeSPFResolver{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.resolver.txt = func(context.Context, string) ([]string, error) { return []string{tc.policy}, nil }
			check := checkSRSDomainSPFWithResolver(context.Background(), tc.resolver, "mx1.example.net.", "203.0.113.7", "")
			if check.Status != "warn" || strings.Contains(check.Hint, "Retry") != tc.wantRetry {
				t.Fatalf("unexpected result: %+v", check)
			}
		})
	}
}
