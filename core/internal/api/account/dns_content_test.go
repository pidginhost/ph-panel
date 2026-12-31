package account

import (
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// A record whose RDATA is a domain name is relative to the zone origin
// unless it ends in a dot. An operator delegating to an external
// nameserver types "ns1.example.net" and gets
// "ns1.example.net.<zone>." — a silently broken delegation with nothing
// in the response to hint at it. Treat a multi-label value as absolute,
// the way every other hosting panel does, and leave single labels alone
// so "www" still means "www.<zone>".
func TestNormalizeRecordContent(t *testing.T) {
	tests := []struct {
		name    string
		recType string
		content string
		want    string
	}{
		{"ns gains the root dot", "NS", "ns1.example.net", "ns1.example.net."},
		{"ns already absolute", "NS", "ns1.example.net.", "ns1.example.net."},
		{"cname gains the root dot", "CNAME", "target.example.net", "target.example.net."},
		{"mx gains the root dot", "MX", "mail.example.net", "mail.example.net."},
		{"srv target gains the root dot", "SRV", "5 443 svc.example.net", "5 443 svc.example.net."},
		{"srv relative target stays relative", "SRV", "5 443 svc", "5 443 svc"},
		{"srv root target stays absolute", "SRV", "0 0 .", "0 0 ."},
		{"complete srv rdata target gains the root dot", "SRV", "0 5 443 svc.example.net", "0 5 443 svc.example.net."},

		{"single label stays relative", "CNAME", "www", "www"},
		{"single label ns stays relative", "NS", "ns1", "ns1"},

		{"surrounding space is trimmed", "NS", "  ns2.example.net  ", "ns2.example.net."},

		// Types whose RDATA is not a domain name must come through
		// untouched, dots and all.
		{"a record untouched", "A", "192.0.2.1", "192.0.2.1"},
		{"aaaa record untouched", "AAAA", "2001:db8::1", "2001:db8::1"},
		{"spf txt untouched", "TXT", "v=spf1 a mx ip4:192.0.2.1 ~all", "v=spf1 a mx ip4:192.0.2.1 ~all"},
		{"dkim txt untouched", "TXT", "v=DKIM1; k=rsa; p=MIIBIjAN", "v=DKIM1; k=rsa; p=MIIBIjAN"},
		{"caa untouched", "CAA", `0 issue "letsencrypt.org"`, `0 issue "letsencrypt.org"`},

		{"empty content untouched", "NS", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeRecordContent(tc.recType, tc.content); got != tc.want {
				t.Fatalf("normalizeRecordContent(%q, %q) = %q, want %q",
					tc.recType, tc.content, got, tc.want)
			}
		})
	}
}

func TestApplyDNSRecordUpdateNormalizesPostUpdateType(t *testing.T) {
	tests := []struct {
		name string
		rec  models.DnsRecord
		req  dnsRecordRequest
		want string
	}{
		{
			name: "type and content use new type",
			rec:  models.DnsRecord{Type: "TXT", Content: "old text"},
			req:  dnsRecordRequest{Type: "NS", Content: "ns1.example.net"},
			want: "ns1.example.net.",
		},
		{
			name: "content only uses stored type",
			rec:  models.DnsRecord{Type: "CNAME", Content: "old.example.net."},
			req:  dnsRecordRequest{Content: "new.example.net"},
			want: "new.example.net.",
		},
		{
			name: "type only normalizes stored content",
			rec:  models.DnsRecord{Type: "TXT", Content: "target.example.net"},
			req:  dnsRecordRequest{Type: "CNAME"},
			want: "target.example.net.",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			applyDNSRecordUpdate(&tc.rec, tc.req)
			if tc.rec.Content != tc.want {
				t.Fatalf("updated content = %q, want %q", tc.rec.Content, tc.want)
			}
		})
	}
}

func TestImportableDNSRecordPreservesContentQualification(t *testing.T) {
	tests := []struct {
		line string
		want models.DnsRecord
	}{
		{
			line: "sub 3600 IN NS ns1.example.net.",
			want: models.DnsRecord{Type: "NS", Name: "sub", Content: "ns1.example.net.", TTL: 3600},
		},
		{
			line: "_sip._tcp 300 IN SRV 10 5 443 sip.example.net.",
			want: models.DnsRecord{Type: "SRV", Name: "_sip._tcp", Content: "5 443 sip.example.net.", TTL: 300, Priority: 10},
		},
		{
			line: "relative 300 IN CNAME target.example.net",
			want: models.DnsRecord{Type: "CNAME", Name: "relative", Content: "target.example.net", TTL: 300},
		},
		{
			line: "_relative._tcp 300 IN SRV 10 5 443 service.example.net",
			want: models.DnsRecord{Type: "SRV", Name: "_relative._tcp", Content: "5 443 service.example.net", TTL: 300, Priority: 10},
		},
		{
			line: "www.example.com 300 IN A 192.0.2.1",
			want: models.DnsRecord{Type: "A", Name: "www.example.com", Content: "192.0.2.1", TTL: 300},
		},
	}

	for _, tc := range tests {
		t.Run(tc.line, func(t *testing.T) {
			parsed := cpanel.ParseZoneFile("example.com", []string{tc.line})
			if len(parsed) != 1 {
				t.Fatalf("ParseZoneFile() = %+v, want one record", parsed)
			}
			got, reason := importableDNSRecord(parsed[0], "example.com", nil)
			if reason != "" || got != tc.want {
				t.Fatalf("importableDNSRecord() = %+v, %q, want %+v", got, reason, tc.want)
			}
		})
	}
}
