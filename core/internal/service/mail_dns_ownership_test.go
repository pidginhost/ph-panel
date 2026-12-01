package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
)

func TestPlanMailRecord_CustomDiscoveryOccupiesSlot(t *testing.T) {
	cases := []struct {
		name          string
		current, want models.DnsRecord
	}{
		{"IMAPS", models.DnsRecord{Type: "SRV", Name: "_imaps._tcp", Priority: 10, Content: "1 993 imap.provider.test."}, models.DnsRecord{Type: "SRV", Name: "_imaps._tcp", Content: "1 993 mail.example.com."}},
		{"disabled POP3", models.DnsRecord{Type: "SRV", Name: "_pop3._tcp", Content: "1 110 pop.provider.test."}, models.DnsRecord{Type: "SRV", Name: "_pop3._tcp", Content: "0 0 ."}},
		{"TLS reports", models.DnsRecord{Type: "TXT", Name: "_smtp._tls", Content: `"v=TLSRPTv1; rua=https://reports.provider.test"`}, models.DnsRecord{Type: "TXT", Name: "_smtp._tls", Content: `"v=TLSRPTv1; rua=mailto:postmaster@example.com"`}},
		{"DAV path", models.DnsRecord{Type: "TXT", Name: "_caldavs._tcp", Content: `"path=/tenant/calendar"`}, models.DnsRecord{Type: "TXT", Name: "_caldavs._tcp", Content: `"path=/.well-known/caldav"`}},
		{"chunked SPF", models.DnsRecord{Type: "TXT", Name: "@", Content: `"v=sp" "f1 -all"`}, models.DnsRecord{Type: "TXT", Name: "@", Content: `"v=spf1 a mx ~all"`}},
		{"escaped SPF", models.DnsRecord{Type: "TXT", Name: "@", Content: `"v=sp\1021 -all"`}, models.DnsRecord{Type: "TXT", Name: "@", Content: `"v=spf1 a mx ~all"`}},
		{"chunked DMARC", models.DnsRecord{Type: "TXT", Name: "_dmarc", Content: `"v=DM" "ARC1; p=reject"`}, models.DnsRecord{Type: "TXT", Name: "_dmarc", Content: `"v=DMARC1; p=none"`}},
		{"DMARC tag whitespace", models.DnsRecord{Type: "TXT", Name: "_dmarc", Content: `"v=DMARC1 ; p=reject"`}, models.DnsRecord{Type: "TXT", Name: "_dmarc", Content: `"v=DMARC1; p=none"`}},
		{"DKIM without optional version", models.DnsRecord{Type: "TXT", Name: "phpanel._domainkey", Content: `"k=rsa; p=tenantkey"`}, models.DnsRecord{Type: "TXT", Name: "phpanel._domainkey", Content: `"v=DKIM1; k=rsa; p=panelkey"`}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			action, _ := planMailRecord("example.com", []models.DnsRecord{tt.current}, tt.want)
			require.Equal(t, mailRecordKeep, action, "tenant record must block a competing panel record")
		})
	}
}

func TestPlanMailRecord_UnrelatedTXTDoesNotOccupySPFSlot(t *testing.T) {
	current := []models.DnsRecord{{Type: "TXT", Name: "@", Content: `"verification=v=spf1"`}}
	want := models.DnsRecord{Type: "TXT", Name: "@", Content: `"v=spf1 a mx ~all"`}
	action, _ := planMailRecord("example.com", current, want)
	require.Equal(t, mailRecordCreate, action)
}

// A record the tenant owns (managed=false) occupies its slot: the panel
// neither rewrites it nor publishes a competing record next to it. A
// tenant's DMARC p=reject must never be reset to the panel's p=none.
func TestPlanMailRecord_TenantRecordBlocksPanelRecord(t *testing.T) {
	desired := buildMailRecords("example.com", &mailDNSResult{mailIPv4: "203.0.113.10"})
	tenant := []models.DnsRecord{
		{Type: "TXT", Name: "_dmarc", TTL: 3600, Content: `"v=DMARC1; p=reject; rua=mailto:dmarc@example.net"`},
		{Type: "TXT", Name: "@", TTL: 3600, Content: `"v=spf1 include:_spf.example.net -all"`},
		{Type: "MX", Name: "@", TTL: 3600, Priority: 5, Content: "mx.example.net."},
		{Type: "A", Name: "mail", TTL: 3600, Content: "198.51.100.20"},
	}
	for _, want := range desired {
		switch want.Type + " " + want.Name {
		case "TXT _dmarc", "TXT @", "MX @", "A mail":
		default:
			continue
		}
		action, _ := planMailRecord("example.com", tenant, want)
		if action != mailRecordKeep {
			t.Errorf("%s %s: action=%v, want keep (tenant owns the slot)", want.Type, want.Name, action)
		}
	}
}

// Zone files often spell owners as absolute names. A tenant record at
// "example.com." or "_dmarc.example.com." sits in the same slot as the
// panel's "@" or "_dmarc" record.
func TestPlanMailRecord_AbsoluteOwnerNamesBlockPanelRecord(t *testing.T) {
	tenant := []models.DnsRecord{
		{Type: "MX", Name: "example.com.", TTL: 3600, Priority: 5, Content: "mx.example.net."},
		{Type: "TXT", Name: "_dmarc.Example.com.", TTL: 3600, Content: `"v=DMARC1; p=reject"`},
		{Type: "CNAME", Name: "mta-sts.example.com.", TTL: 3600, Content: "mta-sts.provider.example.net."},
	}
	for _, want := range []models.DnsRecord{
		{Type: "MX", Name: "@", TTL: 3600, Priority: 10, Content: "mail.example.com."},
		{Type: "TXT", Name: "_dmarc", TTL: 3600, Content: `"v=DMARC1; p=none"`},
		{Type: "A", Name: "mta-sts", TTL: 3600, Content: "203.0.113.10"},
	} {
		if action, _ := planMailRecord("example.com", tenant, want); action != mailRecordKeep {
			t.Errorf("%s %s: action=%v, want keep", want.Type, want.Name, action)
		}
	}
	// A relative name that merely ends in the domain is a different owner.
	relative := []models.DnsRecord{{Type: "TXT", Name: "_dmarc.example.com", TTL: 3600, Content: `"v=DMARC1; p=reject"`}}
	want := models.DnsRecord{Type: "TXT", Name: "_dmarc", TTL: 3600, Content: `"v=DMARC1; p=none"`}
	if action, _ := planMailRecord("example.com", relative, want); action != mailRecordCreate {
		t.Errorf("relative _dmarc.example.com: action=%v, want create", action)
	}
}

// Rows the panel created (managed=true) follow the panel's desired
// content, so a node IP change still reaches SPF and mail.<domain>.
func TestPlanMailRecord_UpdatesManagedRow(t *testing.T) {
	current := []models.DnsRecord{
		{Type: "TXT", Name: "@", TTL: 3600, Content: `"v=spf1 a mx ip4:192.0.2.1 ~all"`, Managed: true},
	}
	want := models.DnsRecord{Type: "TXT", Name: "@", TTL: 3600, Content: quoteTXT(buildSPF("203.0.113.10", ""))}

	action, rec := planMailRecord("example.com", current, want)
	if action != mailRecordUpdate {
		t.Fatalf("action=%v, want update", action)
	}
	if rec.Content != want.Content || !rec.Managed {
		t.Fatalf("updated row = %+v, want content %q and managed", rec, want.Content)
	}
}

// With a panel MX and a tenant backup MX side by side, only the panel's
// row is reconciled; the tenant's row is not a candidate for rewrite.
func TestPlanMailRecord_PrefersManagedRowOverTenantRow(t *testing.T) {
	current := []models.DnsRecord{
		{Type: "MX", Name: "@", TTL: 3600, Priority: 20, Content: "backup-mx.example.net."},
		{Type: "MX", Name: "@", TTL: 7200, Priority: 10, Content: "mail.example.com.", Managed: true},
	}
	want := models.DnsRecord{Type: "MX", Name: "@", TTL: 3600, Priority: 10, Content: "mail.example.com."}

	action, rec := planMailRecord("example.com", current, want)
	if action != mailRecordUpdate {
		t.Fatalf("action=%v, want update of the managed MX", action)
	}
	if rec.Content != "mail.example.com." || rec.TTL != 3600 || !rec.Managed {
		t.Fatalf("updated row = %+v, want the managed MX with ttl 3600", rec)
	}
}

func TestPlanMailRecord_CreatesMissingRecordAsManaged(t *testing.T) {
	want := models.DnsRecord{Type: "TXT", Name: "_dmarc", TTL: 3600, Content: `"v=DMARC1; p=none"`}

	action, rec := planMailRecord("example.com", nil, want)
	if action != mailRecordCreate {
		t.Fatalf("action=%v, want create", action)
	}
	if !rec.Managed {
		t.Fatal("created row must be marked managed")
	}
}

func TestPlanMailRecord_ManagedRowAlreadyCurrentIsKept(t *testing.T) {
	want := models.DnsRecord{Type: "A", Name: "mail", TTL: 3600, Content: "203.0.113.10"}
	current := []models.DnsRecord{{Type: "A", Name: "mail", TTL: 3600, Content: "203.0.113.10", Managed: true}}

	if action, _ := planMailRecord("example.com", current, want); action != mailRecordKeep {
		t.Fatalf("action=%v, want keep", action)
	}
}

// A CNAME owns its name exclusively (RFC 1034 3.6.2). A tenant who points
// mta-sts or mail at a provider with a CNAME must not get an address or
// TXT record added next to it.
func TestPlanMailRecord_NeverAddsRecordNextToCNAME(t *testing.T) {
	current := []models.DnsRecord{
		{Type: "CNAME", Name: "mta-sts", TTL: 3600, Content: "mta-sts.provider.example.net."},
		{Type: "CNAME", Name: "mail", TTL: 3600, Content: "ghs.provider.example.net."},
	}
	for _, want := range []models.DnsRecord{
		{Type: "A", Name: "mta-sts", TTL: 3600, Content: "203.0.113.10"},
		{Type: "AAAA", Name: "mail", TTL: 3600, Content: "2001:db8::10"},
	} {
		if action, _ := planMailRecord("example.com", current, want); action != mailRecordKeep {
			t.Errorf("%s %s: action=%v, want keep next to a CNAME", want.Type, want.Name, action)
		}
	}
}

// Only rows the panel published are retracted when MTA-STS is turned
// off or mail is remote-routed. A tenant's own MTA-STS policy (commonly a
// hosted policy host) survives.
func TestPartitionObsoleteMTASTSRecords_KeepsTenantRecords(t *testing.T) {
	current := []models.DnsRecord{
		{Type: "A", Name: "mta-sts", Content: "198.51.100.30", TTL: 3600},
		{Type: "TXT", Name: "_mta-sts", Content: `"v=STSv1; id=tenant2026"`, TTL: 3600},
		{Type: "A", Name: "mta-sts", Content: "203.0.113.10", TTL: 3600, Managed: true},
	}

	keep, obsolete := partitionObsoleteMTASTSRecords(current, nil)
	if len(obsolete) != 1 || obsolete[0].Content != "203.0.113.10" {
		t.Fatalf("obsolete=%+v, want only the managed mta-sts A", obsolete)
	}
	if len(keep) != 2 {
		t.Fatalf("keep=%+v, want both tenant rows", keep)
	}
}

// Remote-routed mail belongs to another provider: the panel publishes its
// own DKIM key and nothing that points senders or clients at the node.
func TestBuildDomainMailDNS_RemoteRoutingPublishesOnlyDKIM(t *testing.T) {
	m := &mailDNSResult{
		mailIPv4: "203.0.113.10",
		mailIPv6: "2001:db8::10",
		dkim:     &agentv1.DKIMRecord{Present: true, Selector: "phpanel", Value: "v=DKIM1; k=rsa; p=MIIB"},
	}
	recs := buildDomainMailDNS("example.com", "panel.example.net", m, nil, models.DomainMailRoutingRemote, models.MTASTSModeEnforce)
	if len(recs) != 1 {
		t.Fatalf("remote routing published %d records, want only DKIM: %+v", len(recs), recs)
	}
	if recs[0].Type != "TXT" || recs[0].Name != "phpanel._domainkey" {
		t.Fatalf("remote routing published %s %s, want TXT phpanel._domainkey", recs[0].Type, recs[0].Name)
	}
}
