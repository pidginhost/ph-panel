package admin

import (
	"context"
	"errors"
	"net"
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

type fakeTXTLookup func(context.Context, string) ([]string, error)

func (f fakeTXTLookup) LookupTXT(ctx context.Context, name string) ([]string, error) {
	return f(ctx, name)
}

// Forwarded mail leaves with an SRS sender on the node hostname, so that
// name needs an SPF record that lists the node.
func TestCheckSRSDomainSPF(t *testing.T) {
	notFound := &net.DNSError{Err: "no such host", Name: "mx1.example.net", IsNotFound: true}
	for _, tc := range []struct {
		name    string
		ip      string
		records []string
		err     error
		want    string
	}{
		{name: "a mechanism", ip: "203.0.113.7", records: []string{"v=spf1 a -all"}, want: "ok"},
		{name: "mx mechanism", ip: "203.0.113.7", records: []string{"google-site-verification=x", "v=spf1 +mx ~all"}, want: "ok"},
		{name: "node ipv4", ip: "203.0.113.7", records: []string{"v=spf1 ip4:203.0.113.7 -all"}, want: "ok"},
		{name: "node ipv4 range", ip: "203.0.113.7", records: []string{"V=SPF1 ip4:203.0.113.0/24 -all"}, want: "ok"},
		{name: "node ipv6", ip: "2001:db8::25", records: []string{"v=spf1 ip6:2001:db8::/64 -all"}, want: "ok"},
		{name: "other address", ip: "203.0.113.7", records: []string{"v=spf1 ip4:198.51.100.1 -all"}, want: "warn"},
		{name: "include only", ip: "203.0.113.7", records: []string{"v=spf1 include:_spf.example.net -all"}, want: "warn"},
		{name: "failing qualifier", ip: "203.0.113.7", records: []string{"v=spf1 -a ~all"}, want: "warn"},
		{name: "no spf record", ip: "203.0.113.7", records: []string{"some=thing"}, want: "warn"},
		{name: "no txt", ip: "203.0.113.7", err: notFound, want: "warn"},
		{name: "lookup error", ip: "203.0.113.7", err: errors.New("resolver timeout"), want: "warn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked string
			check := checkSRSDomainSPFWithResolver(context.Background(), fakeTXTLookup(
				func(_ context.Context, name string) ([]string, error) {
					asked = name
					return tc.records, tc.err
				},
			), "mx1.example.net", tc.ip)
			if check.Status != tc.want {
				t.Fatalf("status = %q, want %q (%+v)", check.Status, tc.want, check)
			}
			if asked != "mx1.example.net" {
				t.Fatalf("looked up %q", asked)
			}
			if check.Name != "SRS domain SPF" {
				t.Fatalf("name = %q", check.Name)
			}
			if tc.want == "warn" && check.Hint == "" {
				t.Fatal("a warning needs a hint")
			}
		})
	}
}

func TestCheckSRSDomainSPFWaitsForHostnameAndIP(t *testing.T) {
	for _, tc := range [][2]string{{"", "203.0.113.7"}, {"mx1.example.net", ""}, {"mx1.example.net", "bad"}} {
		check := checkSRSDomainSPFWithResolver(context.Background(), fakeTXTLookup(
			func(_ context.Context, _ string) ([]string, error) {
				t.Fatal("resolver should not be called")
				return nil, nil
			},
		), tc[0], tc[1])
		if check.Status != "pending" {
			t.Fatalf("expected pending for %v, got %+v", tc, check)
		}
	}
}
