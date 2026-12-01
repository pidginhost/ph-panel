package middleware

import "testing"

// tokenAllowsRequestIP is the pure helper inside APITokenAuthenticator
// that decides whether a request's origin is covered by a token's CIDR
// allowlist. Tested directly so the semantics don't depend on
// spinning up an HTTP server + DB. The full middleware integration
// (auth lookup → allowlist check → scope wiring) is covered by the
// Postgres-gated suite.

func TestTokenAllowsRequestIP_EmptyAllowlistNotAccepted(t *testing.T) {
	// Defensive: the caller should gate "len(allowed) > 0" before
	// calling this helper. If they don't, we must NOT return true on
	// an empty allowlist — otherwise a config bug silently flips
	// "any origin" to "no origin" and silently bricks every token.
	if tokenAllowsRequestIP(nil, "1.2.3.4:443") {
		t.Error("empty allowlist must not be treated as allow-all by the helper")
	}
}

func TestTokenAllowsRequestIP_ExactSingleHost(t *testing.T) {
	allow := []string{"1.2.3.4/32"}
	if !tokenAllowsRequestIP(allow, "1.2.3.4:8443") {
		t.Error("/32 host entry must match the exact IP")
	}
	if tokenAllowsRequestIP(allow, "1.2.3.5:8443") {
		t.Error("/32 host entry must not match a neighbouring IP")
	}
}

func TestTokenAllowsRequestIP_RangeMatch(t *testing.T) {
	allow := []string{"10.0.0.0/8", "192.168.1.0/24"}
	cases := []struct {
		remote string
		want   bool
	}{
		{"10.1.2.3:443", true},
		{"192.168.1.42:443", true},
		{"192.168.2.1:443", false},
		{"8.8.8.8:443", false},
	}
	for _, tc := range cases {
		if got := tokenAllowsRequestIP(allow, tc.remote); got != tc.want {
			t.Errorf("tokenAllowsRequestIP(%v, %q) = %v, want %v", allow, tc.remote, got, tc.want)
		}
	}
}

func TestTokenAllowsRequestIP_IPv6(t *testing.T) {
	allow := []string{"2001:db8::/32"}
	if !tokenAllowsRequestIP(allow, "[2001:db8:1234::1]:443") {
		t.Error("v6 CIDR must match a covered v6 address")
	}
	if tokenAllowsRequestIP(allow, "[2001:db9::1]:443") {
		t.Error("v6 CIDR must not match outside the range")
	}
}

func TestTokenAllowsRequestIP_MalformedCIDRSkipsNotFails(t *testing.T) {
	// A malformed row in the DB must narrow the effective allowlist,
	// not widen it or hard-fail the request. The write side validates
	// on create/rotate so this defense is belt-and-suspenders.
	allow := []string{"not a cidr", "1.2.3.4/32"}
	if !tokenAllowsRequestIP(allow, "1.2.3.4:443") {
		t.Error("valid row should still match even when a sibling is malformed")
	}
	if tokenAllowsRequestIP([]string{"not a cidr"}, "1.2.3.4:443") {
		t.Error("only malformed rows should deny — skip semantics")
	}
}

func TestTokenAllowsRequestIP_MalformedRemoteAddr(t *testing.T) {
	// An un-parseable RemoteAddr host fails closed. Port-less input
	// is tolerated because some proxies / test harnesses strip it.
	allow := []string{"1.2.3.4/32"}
	if !tokenAllowsRequestIP(allow, "1.2.3.4") {
		t.Error("portless host should be parsed directly")
	}
	if tokenAllowsRequestIP(allow, "not-an-ip") {
		t.Error("unparseable host must fail closed")
	}
	if tokenAllowsRequestIP(allow, "") {
		t.Error("empty remote address must fail closed")
	}
}
