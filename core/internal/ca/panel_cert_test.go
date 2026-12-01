package ca

import (
	"net"
	"testing"
)

func TestSplitSANs_StripsPort(t *testing.T) {
	cases := []struct {
		name        string
		in          []string
		wantDNS     []string
		wantIPCount int
		wantIPs     []string
	}{
		{
			name:        "ipv4 host:port",
			in:          []string{"198.51.100.54:9090"},
			wantDNS:     nil,
			wantIPCount: 1,
			wantIPs:     []string{"198.51.100.54"},
		},
		{
			name:        "dns host:port",
			in:          []string{"panel.example.com:9090"},
			wantDNS:     []string{"panel.example.com"},
			wantIPCount: 0,
		},
		{
			name:        "bracketed ipv6 host:port",
			in:          []string{"[::1]:9090"},
			wantDNS:     nil,
			wantIPCount: 1,
			wantIPs:     []string{"::1"},
		},
		{
			name:        "bare ipv4",
			in:          []string{"10.0.0.1"},
			wantDNS:     nil,
			wantIPCount: 1,
			wantIPs:     []string{"10.0.0.1"},
		},
		{
			name:        "bare dns",
			in:          []string{"panel.example.com"},
			wantDNS:     []string{"panel.example.com"},
			wantIPCount: 0,
		},
		{
			name:        "mixed",
			in:          []string{"panel.example.com:9090", "10.0.0.1:9090", "fallback.local"},
			wantDNS:     []string{"panel.example.com", "fallback.local"},
			wantIPCount: 1,
			wantIPs:     []string{"10.0.0.1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SplitSANs(tc.in)
			if len(got.IPAddresses) != tc.wantIPCount {
				t.Fatalf("ip count = %d, want %d (got %v)", len(got.IPAddresses), tc.wantIPCount, got.IPAddresses)
			}
			for i, want := range tc.wantIPs {
				if got.IPAddresses[i].String() != net.ParseIP(want).String() {
					t.Errorf("ip[%d] = %s, want %s", i, got.IPAddresses[i], want)
				}
			}
			if len(got.DNSNames) != len(tc.wantDNS) {
				t.Fatalf("dns count = %d, want %d (got %v)", len(got.DNSNames), len(tc.wantDNS), got.DNSNames)
			}
			for i, want := range tc.wantDNS {
				if got.DNSNames[i] != want {
					t.Errorf("dns[%d] = %q, want %q", i, got.DNSNames[i], want)
				}
			}
		})
	}
}
