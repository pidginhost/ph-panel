package session

import (
	"net"
	"testing"
)

func TestParseIPHandlesPostgresINETText(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want net.IP
	}{
		{name: "ipv4 host", raw: "127.0.0.1", want: net.ParseIP("127.0.0.1")},
		{name: "ipv4 host prefix", raw: "127.0.0.1/32", want: net.ParseIP("127.0.0.1")},
		{name: "ipv4 subnet prefix", raw: "192.0.2.10/24", want: net.ParseIP("192.0.2.10")},
		{name: "ipv6 host", raw: "2001:db8::1", want: net.ParseIP("2001:db8::1")},
		{name: "ipv6 host prefix", raw: "2001:db8::1/128", want: net.ParseIP("2001:db8::1")},
		{name: "ipv4 mapped ipv6", raw: "::ffff:192.0.2.10/128", want: net.ParseIP("192.0.2.10")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseIP(tt.raw)
			if !got.Equal(tt.want) {
				t.Fatalf("parseIP(%q) = %v, want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestParseIPRejectsInvalidINETText(t *testing.T) {
	for _, raw := range []string{"", "not-an-ip", "127.0.0.1/99", "2001:db8::1/129"} {
		t.Run(raw, func(t *testing.T) {
			if got := parseIP(raw); got != nil {
				t.Fatalf("parseIP(%q) = %v, want nil", raw, got)
			}
		})
	}
}

func TestFormatIPRejectsInvalidInput(t *testing.T) {
	if _, ok := formatIP(nil); ok {
		t.Fatal("nil IP should be invalid")
	}
	if _, ok := formatIP(net.IP{1, 2}); ok {
		t.Fatal("short IP should be invalid")
	}
}
