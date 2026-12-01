package account

import (
	"strings"
	"testing"
)

// normaliseAllowedIPs is a pure helper; exercise it without the
// full HTTP machinery so the table is short and the edge cases are
// obvious.

func TestNormaliseAllowedIPs_Empty(t *testing.T) {
	out, err := normaliseAllowedIPs(nil)
	if err != nil {
		t.Fatalf("nil input: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("nil input must normalise to empty, got %v", out)
	}

	out, err = normaliseAllowedIPs([]string{})
	if err != nil {
		t.Fatalf("empty slice: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("empty slice must normalise to empty, got %v", out)
	}
}

func TestNormaliseAllowedIPs_CIDRPassesThrough(t *testing.T) {
	out, err := normaliseAllowedIPs([]string{"10.0.0.0/8", "2001:db8::/32"})
	if err != nil {
		t.Fatalf("cidr passthrough: %v", err)
	}
	if len(out) != 2 || out[0] != "10.0.0.0/8" || out[1] != "2001:db8::/32" {
		t.Errorf("CIDR passthrough changed the input: %v", out)
	}
}

func TestNormaliseAllowedIPs_BareIPv4GetsSlash32(t *testing.T) {
	out, err := normaliseAllowedIPs([]string{"1.2.3.4"})
	if err != nil {
		t.Fatalf("bare v4: %v", err)
	}
	if len(out) != 1 || out[0] != "1.2.3.4/32" {
		t.Errorf("bare IPv4 should normalise to /32, got %v", out)
	}
}

func TestNormaliseAllowedIPs_BareIPv6GetsSlash128(t *testing.T) {
	out, err := normaliseAllowedIPs([]string{"2001:db8::1"})
	if err != nil {
		t.Fatalf("bare v6: %v", err)
	}
	if len(out) != 1 || out[0] != "2001:db8::1/128" {
		t.Errorf("bare IPv6 should normalise to /128, got %v", out)
	}
}

func TestNormaliseAllowedIPs_TrimsWhitespaceAndSkipsEmpty(t *testing.T) {
	// Operators paste comma-separated lists from anywhere; the
	// helper must tolerate padding and blank entries.
	out, err := normaliseAllowedIPs([]string{"  1.2.3.4/32  ", "", "  ", "5.6.7.8"})
	if err != nil {
		t.Fatalf("padded input: %v", err)
	}
	want := []string{"1.2.3.4/32", "5.6.7.8/32"}
	if strings.Join(out, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", out, want)
	}
}

// TestNormaliseAllowedIPs_NormalisesNonCanonicalCIDR is the M3
// regression: CIDR notation with non-zero host bits parses cleanly
// but should be stored as the network address. Without normalisation
// the persisted value misleads operators inspecting the DB or API
// response.
func TestNormaliseAllowedIPs_NormalisesNonCanonicalCIDR(t *testing.T) {
	out, err := normaliseAllowedIPs([]string{
		"192.168.1.5/24",    // host bits set on /24
		"2001:db8::1234/64", // host bits set on /64
		"10.0.0.0/8",        // already canonical — must round-trip
	})
	if err != nil {
		t.Fatalf("normalise: %v", err)
	}
	want := []string{"192.168.1.0/24", "2001:db8::/64", "10.0.0.0/8"}
	if strings.Join(out, ",") != strings.Join(want, ",") {
		t.Errorf("got %v, want %v", out, want)
	}
}

func TestNormaliseAllowedIPs_RejectsGarbage(t *testing.T) {
	_, err := normaliseAllowedIPs([]string{"not-an-ip"})
	if err == nil {
		t.Error("garbage input must error")
	}
	if !strings.Contains(err.Error(), "invalid_ip") {
		t.Errorf("error should identify the class, got %v", err)
	}
}
