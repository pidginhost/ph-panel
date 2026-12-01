package csm

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A finding's panel identity follows CSM's own dedupe key, so a condition
// CSM keeps reporting stays one row however often it is sent. The cases
// mirror CSM's internal/alert key tests.
func TestFindingIdentityMirrorsCSMKey(t *testing.T) {
	for _, c := range []struct {
		name string
		f    findingPayload
		want string
	}{
		{"message only", findingPayload{Check: "test", Message: "hello"}, "test:hello"},
		{"dedup key wins over text", findingPayload{Check: "perf_memory", Message: "OOM", Details: "Killed process 111", DedupKey: "oom:lsphp"}, "dedup:perf_memory:oom:lsphp"},
		{"structured source IP", findingPayload{Check: "wp_login_bruteforce", Message: "WordPress brute force from untrusted text", SourceIP: "198.51.100.44"}, "wp_login_bruteforce:ip:198.51.100.44"},
		{"source IP from message", findingPayload{Check: "ftp_bruteforce", Message: "FTP brute force from 203.0.113.5: 10 failed attempts in 30m"}, "ftp_bruteforce:ip:203.0.113.5"},
		{"source IP with port", findingPayload{Check: "xmlrpc_abuse", Message: "x", SourceIP: "[2001:db8::1]:443"}, "xmlrpc_abuse:ip:2001:db8::1"},
		{"php shield scoped by severity", findingPayload{Check: "php_shield_block", Message: "x", SourceIP: "203.0.113.9", Severity: 2}, "php_shield_block:ip:203.0.113.9:CRITICAL"},
		{"source IP of other checks is not identity", findingPayload{Check: "ssh_bruteforce", Message: "hello", SourceIP: "203.0.113.9"}, "ssh_bruteforce:hello"},
	} {
		assert.Equal(t, c.want, findingIdentity(c.f), c.name)
	}

	withDetails := findingIdentity(findingPayload{Check: "test", Message: "hello", Details: "detail payload"})
	assert.Regexp(t, `^test:hello:[0-9a-f]{8}$`, withDetails, "details enter the key as a short hash")
	assert.NotEqual(t, withDetails, findingIdentity(findingPayload{Check: "test", Message: "hello", Details: "other payload"}))
}

// Repeats of one condition share an identity whatever their timestamp,
// volatile details behind a dedup key, or message text behind a source IP.
func TestFindingIdentityIgnoresVolatileFields(t *testing.T) {
	a := findingPayload{Check: "perf_memory", Message: "OOM killer invoked", Details: "Killed process 111 (lsphp)", DedupKey: "oom:lsphp"}
	b := a
	b.Details = "Killed process 222 (lsphp)"
	assert.Equal(t, findingIdentity(a), findingIdentity(b))

	b.DedupKey = "oom:mysqld"
	assert.NotEqual(t, findingIdentity(a), findingIdentity(b))

	for _, check := range []string{"http_request_flood", "http_scanner_profile", "http_claimed_bot_unverified", "http_ua_spoof", "admin_panel_bruteforce", "wp_user_enumeration"} {
		x := findingPayload{Check: check, SourceIP: "203.0.113.88", Message: "sample A"}
		y := findingPayload{Check: check, SourceIP: "203.0.113.88", Message: "sample B"}
		assert.Equal(t, findingIdentity(x), findingIdentity(y), check)
	}

	// An explicit identity never collides with a message whose text looks
	// like one.
	pinned := findingPayload{Check: "x", DedupKey: "k"}
	lookalike := findingPayload{Check: "x", Message: "dedup:x:k"}
	assert.NotEqual(t, findingIdentity(pinned), findingIdentity(lookalike))

	// A PHP Shield block from an address that was only observed before is a
	// new event, not a repeat.
	observed := findingPayload{Check: "php_shield_webshell", SourceIP: "203.0.113.9", Severity: 0, Message: "observed"}
	blocked := findingPayload{Check: "php_shield_webshell", SourceIP: "203.0.113.9", Severity: 2, Message: "blocked"}
	assert.NotEqual(t, findingIdentity(observed), findingIdentity(blocked))
}

// The attacker key follows CSM's fleet correlation contract: source_ip when
// present, otherwise the single subnet of a mail or SMTP spray. Other
// checks' subnets are response targets, not attackers.
func TestAttackerAddress(t *testing.T) {
	for _, c := range []struct {
		name string
		f    findingPayload
		want string
	}{
		{"address", findingPayload{Check: "mail_bruteforce", SourceIP: "192.0.2.5"}, "192.0.2.5"},
		{"mapped address", findingPayload{Check: "mail_bruteforce", SourceIP: "::ffff:192.0.2.5"}, "192.0.2.5"},
		{"structured spray", findingPayload{Check: "mail_subnet_spray", CIDRs: []string{"203.0.113.0/24"}}, "203.0.113.0/24"},
		{"smtp spray", findingPayload{Check: "smtp_subnet_spray", CIDRs: []string{"198.51.100.0/24"}}, "198.51.100.0/24"},
		{"older spray", findingPayload{Check: "smtp_subnet_spray", SourceIP: "198.51.100.0/24"}, "198.51.100.0/24"},
		{"source_ip first", findingPayload{Check: "mail_subnet_spray", SourceIP: "198.51.100.0/24", CIDRs: []string{"203.0.113.0/24"}}, "198.51.100.0/24"},
		{"spray with two subnets", findingPayload{Check: "smtp_subnet_spray", CIDRs: []string{"192.0.2.0/24", "203.0.113.0/24"}}, ""},
		{"crawl subnets", findingPayload{Check: "http_asn_crawl", CIDRs: []string{"192.0.2.0/24"}}, ""},
		{"host integrity", findingPayload{Check: "waf_rules"}, ""},
	} {
		assert.Equal(t, c.want, attackerAddress(c.f), c.name)
	}
}
