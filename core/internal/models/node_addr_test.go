package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateNodeIPv6(t *testing.T) {
	ok := []struct{ in, want string }{
		{"", ""},
		{"2001:db8::1", "2001:db8::1"},
		{"2001:DB8::AB", "2001:db8::ab"},
		{"2001:0db8:0000:0000:0000:0000:0000:0053", "2001:db8::53"},
	}
	for _, tt := range ok {
		got, err := ValidateNodeIPv6(tt.in)
		require.NoError(t, err, "input %q", tt.in)
		assert.Equal(t, tt.want, got, "input %q", tt.in)
	}

	for _, bad := range []string{
		"::ffff:192.0.2.1", // a mapped IPv4 address belongs in the IPv4 field
		"::",
		"::1",
		"fe80::1",
		"ff02::1",
		"2001:db8::/64",
		"fe80::1%eth0",
		"192.0.2.1",
		"host.example",
	} {
		got, err := ValidateNodeIPv6(bad)
		assert.Error(t, err, "input %q", bad)
		assert.Empty(t, got, "input %q", bad)
	}
}

func TestNodeTypeHostsAccounts(t *testing.T) {
	assert.True(t, (&Node{NodeType: NodeTypeHosting}).Hosts(KindHosting))
	assert.False(t, (&Node{NodeType: NodeTypeDNSOnly}).Hosts(KindHosting))
}

func TestValidateNodeIPv4(t *testing.T) {
	ok := []struct{ in, want string }{
		{"", ""},
		{"192.0.2.1", "192.0.2.1"},
		{" 198.51.100.7 ", "198.51.100.7"},
		{"::ffff:192.0.2.1", "192.0.2.1"},
		{"10.0.0.5", "10.0.0.5"}, // RFC 1918 is allowed so labs work
		{"192.168.1.10", "192.168.1.10"},
	}
	for _, tt := range ok {
		got, err := ValidateNodeIPv4(tt.in)
		require.NoError(t, err, "input %q", tt.in)
		assert.Equal(t, tt.want, got, "input %q", tt.in)
	}

	for _, bad := range []string{
		"node8.example",
		"127.0.0.1",
		"169.254.1.1",
		"224.0.0.1",
		"0.0.0.0",
		"255.255.255.255",
		"192.0.2.0/24",
		"2001:db8::1",
		"::ffff:127.0.0.1",
		"::ffff:192.0.2.1%eth0",
	} {
		got, err := ValidateNodeIPv4(bad)
		assert.Error(t, err, "input %q", bad)
		assert.Empty(t, got, "input %q", bad)
	}
}
