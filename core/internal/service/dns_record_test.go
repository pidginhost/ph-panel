package service_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// The verdicts are those of knotc zone-set and zone-commit of Knot 3.4.6 on
// the same records.
func TestDNSRecordChecksFollowTheNameserver(t *testing.T) {
	t.Parallel()
	label := strings.Repeat("a", 63)
	longest := strings.Join([]string{label, label, label, label[:49]}, ".")
	for _, tt := range []struct {
		recType, name, content string
		ok                     bool
	}{
		{"A", "www", "192.0.2.1", true},
		{"A", "www", " 192.0.2.1 ", true},
		{"A", "www", "192.0.2.1 x", false},
		{"A", "www", "192.0.2.1 ; old host", true},
		{"MX", "mail", "10 host ; note", true},
		{"MX", "mail", "10\u00a0host", false},
		{"CNAME", "alias", `escaped\ blank.example.net.`, true},
		{"CNAME", "alias", `target;note`, true},
		{"A", "www", "192.0.2", false},
		{"A", "www", "192.0.2.01", false},
		{"A", "www", "192.0.2.256", false},
		{"A", "www", "2001:db8::1", false},
		{"AAAA", "www", "2001:db8::1", true},
		{"AAAA", "www", "::ffff:192.0.2.1", true},
		{"AAAA", "www", "fe80::1%eth0", false},
		{"AAAA", "www", "192.0.2.1", false},
		{"A", "*", "192.0.2.1", true},
		{"A", "*.dev", "192.0.2.1", true},
		{"A", "_a_b", "192.0.2.1", true},
		{"A", "-a-", "192.0.2.1", true},
		{"A", "a/b", "192.0.2.1", true},
		{"A", `a\.b`, "192.0.2.1", true},
		{"A", `a\046b`, "192.0.2.1", true},
		{"A", `a\4b`, "192.0.2.1", false},
		{"A", "www.", "192.0.2.1", false},
		{"A", `dot\.`, "192.0.2.1", true},
		{"A", `bad\`, "192.0.2.1", false},
		{"A", `ok\\`, "192.0.2.1", true},
		{"CNAME", "alias", `bad\`, false},
		{"CNAME", "alias", `ok\\`, true},
		{"A", `space\ .www`, "192.0.2.1", true},
		{"A", "a..b", "192.0.2.1", false},
		{"A", ".a", "192.0.2.1", false},
		{"A", "a b", "192.0.2.1", false},
		{"A", "a@b", "192.0.2.1", false},
		{"A", "a+b", "192.0.2.1", false},
		{"A", "a:b", "192.0.2.1", false},
		{"A", "a;b", "192.0.2.1", false},
		{"A", `a"b`, "192.0.2.1", false},
		{"A", label, "192.0.2.1", true},
		{"A", label + "a", "192.0.2.1", false},
		{"A", longest, "192.0.2.1", true},
		{"A", longest + "a", "192.0.2.1", false},
		{"CNAME", "c", "target.example.net.", true},
		{"CNAME", "c", "www", true},
		{"CNAME", "c", "@", true},
		{"CNAME", "c", ".", true},
		{"CNAME", "c", `a\.b.example.net.`, true},
		{"CNAME", "c", "a b", false},
		{"CNAME", "c", "a..b.", false},
		{"CNAME", "c", "http://example.net/", false},
		{"CNAME", "c", label + "a.example.net.", false},
		{"CNAME", "@", "target.example.net.", false},
		{"MX", "m", "0 mail.example.com.", true},
		{"MX", "m", "0 .", true},
		{"MX", "m", "65535 mail", true},
		{"MX", "m", "65536 mail", false},
		{"MX", "m", "-1 mail", false},
		{"MX", "m", "10 mail x", false},
		{"SRV", "_s._tcp", "0 0 0 .", true},
		{"SRV", "_s._tcp", "10 5 443 h.example.net.", true},
		{"SRV", "_s._tcp", "10 5 70000 h.example.net.", false},
		{"SRV", "_s._tcp", "10 10 5 443 h.example.net.", false},
		{"NS", "n", "ns1.example.net.", true},
		{"NS", "n", `"ns1.example.net."`, false},
		{"TXT", "t", `"a" "b"`, true},
		{"TXT", "t", `"a`, false},
		{"TXT", "t", `any text; "really"`, true},
	} {
		rec := models.DnsRecord{Type: tt.recType, Name: tt.name, Content: tt.content, TTL: 300}
		err := service.NormalizeDNSRecord(&rec, "example.com")
		if tt.ok {
			require.NoError(t, err, "%+v", tt)
		} else {
			require.Error(t, err, "%+v", tt)
		}
	}
}

func TestDnsRecordsToProtoSendsMXPriorityZero(t *testing.T) {
	t.Parallel()
	out := service.DnsRecordsToProto([]models.DnsRecord{
		{Type: "MX", Name: "a", Content: "mail.example.net."},
		{Type: "MX", Name: "b", Content: "0 ."},
	})
	require.Equal(t, "0 mail.example.net.", out[0].Data)
	require.Equal(t, "0 .", out[1].Data)
}
