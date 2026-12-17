package service

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

func makeRecord(typ, name, content string) models.DnsRecord {
	return models.DnsRecord{Type: typ, Name: name, Content: content}
}

// TestBuildMailRecords_HappyPath verifies the canonical emit:
// mail-A, MX (priority NOT pre-baked into Content), SPF (with
// ip4: when known), DMARC, and chunked DKIM.
func TestBuildMailRecords_HappyPath(t *testing.T) {
	dkim := &agentv1.DKIMRecord{
		Selector: "phpanel",
		Value:    "v=DKIM1; k=rsa; p=" + strings.Repeat("A", 400),
		Present:  true,
	}
	got := buildMailRecords("example.com", &mailDNSResult{
		mailIPv4: "203.0.113.10",
		mailIPv6: "2001:db8::1",
		dkim:     dkim,
	})

	type seen struct{ a, aaaa, mx, spf, dmarc, dkimChunked bool }
	var s seen
	for _, r := range got {
		switch {
		case r.Type == "A" && r.Name == "mail" && r.Content == "203.0.113.10":
			s.a = true
		case r.Type == "AAAA" && r.Name == "mail" && r.Content == "2001:db8::1":
			s.aaaa = true
		case r.Type == "MX" && r.Name == "@":
			// Bug we shipped + fixed: MX must NOT have priority
			// in Content (DnsRecordsToProto prepends it). Fail
			// loudly if anyone re-introduces the double-prefix.
			if strings.HasPrefix(r.Content, "10 ") {
				t.Errorf("MX content has priority embedded: %q (regression of double-priority bug)", r.Content)
			}
			if r.Priority != 10 {
				t.Errorf("MX priority=%d, want 10", r.Priority)
			}
			s.mx = true
		case r.Type == "TXT" && r.Name == "@" && strings.Contains(r.Content, "v=spf1"):
			if !strings.Contains(r.Content, "ip4:203.0.113.10") {
				t.Errorf("SPF missing ip4: directive: %q", r.Content)
			}
			if !strings.Contains(r.Content, "ip6:2001:db8::1") {
				t.Errorf("SPF missing ip6: directive: %q", r.Content)
			}
			s.spf = true
		case r.Type == "TXT" && r.Name == "_dmarc" && strings.Contains(r.Content, "v=DMARC1"):
			s.dmarc = true
		case r.Type == "TXT" && strings.HasSuffix(r.Name, "_domainkey"):
			// Chunked DKIM should be multiple quoted segments
			// separated by spaces — never a single >255 byte
			// quoted string (Knot rejects).
			if !strings.Contains(r.Content, `" "`) {
				t.Errorf("DKIM TXT not chunked: %q", r.Content)
			}
			s.dkimChunked = true
		}
	}
	if !s.a || !s.aaaa || !s.mx || !s.spf || !s.dmarc || !s.dkimChunked {
		t.Errorf("missing record(s): %+v", s)
	}
}

// TestBuildMailServiceDiscoveryRecords verifies the RFC 6186 / 6764
// client autodiscovery set: TLS-RPT, IMAPS/Submission/POP3S SRV
// targeting mail.<domain>, the "do-not-use" plaintext SRV (target
// "."), and CalDAV/CardDAV SRV+TXT on the DAV port.
func TestBuildMailServiceDiscoveryRecords(t *testing.T) {
	got := buildMailServiceDiscoveryRecords("Example.com")

	idx := map[string]models.DnsRecord{}
	for _, r := range got {
		idx[r.Type+" "+r.Name] = r
	}

	// TLS-RPT TXT.
	if r, ok := idx["TXT _smtp._tls"]; !ok || !strings.Contains(r.Content, "v=TLSRPTv1") || !strings.Contains(r.Content, "rua=mailto:postmaster@example.com") {
		t.Fatalf("TLS-RPT missing/wrong: %+v", r)
	}

	// Secure client SRV → mail.example.com. for the services actually
	// served: IMAPS 993 and submission 587 (STARTTLS).
	for name, want := range map[string]string{
		"SRV _imaps._tcp":      "1 993 mail.example.com.",
		"SRV _submission._tcp": "1 587 mail.example.com.",
	} {
		r, ok := idx[name]
		if !ok || r.Priority != 0 || r.Content != want {
			t.Fatalf("%s = %+v, want priority 0 content %q", name, r, want)
		}
	}

	// "do-not-use" SRV: target "." disables the unserved/plaintext
	// variants (plaintext IMAP/POP, implicit-TLS 465, POP3S 995).
	for _, name := range []string{"SRV _imap._tcp", "SRV _submissions._tcp", "SRV _pop3s._tcp", "SRV _pop3._tcp"} {
		r, ok := idx[name]
		if !ok || r.Priority != 0 || r.Content != "0 0 ." {
			t.Fatalf("%s = %+v, want do-not-use 0 0 .", name, r)
		}
	}

	// CalDAV / CardDAV SRV on the DAV port + path TXT.
	for name, want := range map[string]string{
		"SRV _caldavs._tcp":  "1 8843 mail.example.com.",
		"SRV _carddavs._tcp": "1 8843 mail.example.com.",
	} {
		r, ok := idx[name]
		if !ok || r.Priority != 0 || r.Content != want {
			t.Fatalf("%s = %+v, want %q", name, r, want)
		}
	}
	if r, ok := idx["TXT _caldavs._tcp"]; !ok || !strings.Contains(r.Content, "path=/.well-known/caldav") {
		t.Fatalf("CalDAV path TXT missing/wrong: %+v", r)
	}
	if r, ok := idx["TXT _carddavs._tcp"]; !ok || !strings.Contains(r.Content, "path=/.well-known/carddav") {
		t.Fatalf("CardDAV path TXT missing/wrong: %+v", r)
	}

	// JMAP is not served by the stack — must NOT be advertised.
	if _, ok := idx["SRV _jmap._tcp"]; ok {
		t.Fatal("JMAP SRV must not be published (not served)")
	}
}

// TestBuildMailServiceDiscoveryRecords_TokensAreStable makes sure the
// discovery records classify under stable upsert tokens so re-running
// EnsureForDomain is idempotent (no duplicate rows).
func TestBuildMailServiceDiscoveryRecords_TokensAreStable(t *testing.T) {
	got := buildMailServiceDiscoveryRecords("example.com")
	wantTokens := map[string]bool{
		"txt:tlsrpt":                 false,
		"srv:_imaps._tcp":            false,
		"srv:_submission._tcp":       false,
		"srv:_imap._tcp":             false,
		"srv:_submissions._tcp":      false,
		"srv:_pop3s._tcp":            false,
		"srv:_pop3._tcp":             false,
		"srv:_caldavs._tcp":          false,
		"srv:_carddavs._tcp":         false,
		"txt:davpath:_caldavs._tcp":  false,
		"txt:davpath:_carddavs._tcp": false,
	}
	tokens := map[string]int{}
	for _, r := range got {
		token := mailRecordToken(r)
		tokens[token]++
		if _, ok := wantTokens[token]; !ok {
			t.Fatalf("unexpected discovery token %q for %+v", token, r)
		}
		wantTokens[token] = true
	}
	for tok, n := range tokens {
		if n != 1 {
			t.Fatalf("token %q used by %d records; discovery tokens must be unique", tok, n)
		}
	}
	for tok, seen := range wantTokens {
		if !seen {
			t.Fatalf("missing discovery token %q", tok)
		}
	}
}

func TestBuildMailRecords_NoIPsSkipsAandSPFip4(t *testing.T) {
	got := buildMailRecords("example.com", &mailDNSResult{})
	for _, r := range got {
		if r.Type == "A" && r.Name == "mail" {
			t.Error("A record emitted without an IP")
		}
		if r.Type == "TXT" && strings.Contains(r.Content, "v=spf1") {
			if strings.Contains(r.Content, "ip4:") {
				t.Errorf("SPF includes ip4: with no source IP: %q", r.Content)
			}
		}
	}
}

// Mail an account sends from its dedicated addresses passes SPF, while the
// mail host keeps the node's address.
func TestBuildMailRecords_AuthorisesDedicatedSenders(t *testing.T) {
	got := buildMailRecords("example.com", &mailDNSResult{
		mailIPv4: "203.0.113.10",
		senders:  []string{"192.0.2.10", "2001:db8::10"},
	})
	var spf, mailA string
	for _, r := range got {
		if r.Type == "TXT" && strings.Contains(r.Content, "v=spf1") {
			spf = r.Content
		}
		if r.Type == "A" && r.Name == "mail" {
			mailA = r.Content
		}
	}
	if want := `"v=spf1 a mx ip4:203.0.113.10 ip4:192.0.2.10 ip6:2001:db8::10 ~all"`; spf != want {
		t.Errorf("SPF = %s, want %s", spf, want)
	}
	if mailA != "203.0.113.10" {
		t.Errorf("mail A = %q, want the node address", mailA)
	}
}

// TestBuildMailRecords_MXTargetAlwaysMailSubdomain pins the
// invariant that the MX target is always mail.<domain> regardless
// of what the agent reports for itself. We flipped to this after
// observing the agent's own hostname (node1.example.net)
// resolving to a private IP in public DNS, which silently broke
// external mail delivery because resolvers can't reach RFC1918.
func TestBuildMailRecords_MXTargetAlwaysMailSubdomain(t *testing.T) {
	got := buildMailRecords("example.com", &mailDNSResult{
		mailIPv4: "203.0.113.10",
	})
	for _, r := range got {
		if r.Type == "MX" {
			if r.Content != "mail.example.com." {
				t.Errorf("MX target=%q, want mail.example.com.", r.Content)
			}
		}
	}
}

func TestChunkTXT_SingleSegmentForShortValues(t *testing.T) {
	got := chunkTXT("v=spf1 -all")
	if got != `"v=spf1 -all"` {
		t.Errorf("chunkTXT(short)=%q", got)
	}
}

func TestChunkTXT_SplitsAt255Bytes(t *testing.T) {
	in := strings.Repeat("a", 600)
	got := chunkTXT(in)
	// Expect three segments: 255 + 255 + 90.
	parts := strings.Split(got, " ")
	if len(parts) < 3 {
		t.Fatalf("expected 3 segments, got %d: %q", len(parts), got)
	}
	for i, p := range parts {
		// Each segment is `"..."` so its raw payload is len-2.
		if len(p) > 2+255 {
			t.Errorf("segment %d exceeds 255 bytes: %d", i, len(p)-2)
		}
		if !strings.HasPrefix(p, `"`) || !strings.HasSuffix(p, `"`) {
			t.Errorf("segment %d not quoted: %q", i, p)
		}
	}
}

func TestChunkTXT_EscapesQuotesAndBackslashes(t *testing.T) {
	got := chunkTXT(`a"b\c`)
	if !strings.Contains(got, `\"`) || !strings.Contains(got, `\\`) {
		t.Errorf("chunkTXT didn't escape: %q", got)
	}
}

func TestMailRecordToken_Classifies(t *testing.T) {
	cases := []struct {
		typ, name, content, want string
	}{
		{"MX", "@", "10 mail.example.com.", "mx"},
		{"A", "mail", "1.2.3.4", "a:mail"},
		{"AAAA", "mail", "::1", "aaaa:mail"},
		{"A", "mta-sts", "1.2.3.4", "a:mta-sts"},
		{"AAAA", "mta-sts", "::1", "aaaa:mta-sts"},
		{"SRV", "_imaps._tcp", "1 993 mail.example.com.", "srv:_imaps._tcp"},
		{"SRV", "_imaps._tcp", "0 1 993 mail.example.com.", "srv:_imaps._tcp"},
		{"SRV", "_imap._tcp", "0 0 .", "srv:_imap._tcp"},
		{"SRV", "_imap._tcp", "0 0 0 .", "srv:_imap._tcp"},
		{"TXT", "@", `"v=spf1 a mx ~all"`, "txt:spf"},
		{"TXT", "_dmarc", `"v=DMARC1; p=none"`, "txt:dmarc"},
		{"TXT", "phpanel._domainkey", `"v=DKIM1; k=rsa; p=..."`, "txt:dkim"},
		{"TXT", "_smtp._tls", `"v=TLSRPTv1; rua=mailto:postmaster@example.com"`, "txt:tlsrpt"},
		{"TXT", "_mta-sts", `"v=STSv1; id=abc123"`, "txt:mta-sts"},
		{"TXT", "_caldavs._tcp", `"path=/.well-known/caldav"`, "txt:davpath:_caldavs._tcp"},
		{"A", "www", "1.2.3.4", "A:www:1.2.3.4"}, // unrelated A — falls through
	}
	for _, c := range cases {
		got := mailRecordToken(makeRecord(c.typ, c.name, c.content))
		if got != c.want {
			t.Errorf("token(%s/%s/%q)=%q, want %q", c.typ, c.name, c.content, got, c.want)
		}
	}
}

func TestPartitionObsoleteMTASTSRecords_PrunesDisabledPolicy(t *testing.T) {
	current := []models.DnsRecord{
		{Type: "A", Name: "mta-sts", Content: "203.0.113.10", TTL: 3600, Managed: true},
		{Type: "TXT", Name: "_mta-sts", Content: `"v=STSv1; id=old"`, TTL: 3600, Managed: true},
		{Type: "TXT", Name: "_smtp._tls", Content: `"v=TLSRPTv1; rua=mailto:postmaster@example.com"`, TTL: 3600, Managed: true},
	}

	keep, obsolete := partitionObsoleteMTASTSRecords(current, nil)
	if len(obsolete) != 2 {
		t.Fatalf("obsolete count=%d, want 2: %+v", len(obsolete), obsolete)
	}
	if len(keep) != 1 || keep[0].Name != "_smtp._tls" {
		t.Fatalf("keep=%+v, want only TLS-RPT record", keep)
	}
}

func TestPartitionObsoleteMTASTSRecords_PrunesModeAndIPDrift(t *testing.T) {
	desired := buildMTASTSRecords("example.com", "203.0.113.11", "", "enforce")
	current := []models.DnsRecord{
		{Type: "A", Name: "mta-sts", Content: "203.0.113.10", TTL: 3600, Managed: true},
		{Type: "TXT", Name: "_mta-sts", Content: `"v=STSv1; id=old"`, TTL: 3600, Managed: true},
	}
	for _, record := range desired {
		record.Managed = true
		current = append(current, record)
	}

	keep, obsolete := partitionObsoleteMTASTSRecords(current, desired)
	if len(obsolete) != 2 {
		t.Fatalf("obsolete count=%d, want 2: %+v", len(obsolete), obsolete)
	}
	if len(keep) != len(desired) {
		t.Fatalf("keep count=%d, want %d: %+v", len(keep), len(desired), keep)
	}
	for _, record := range keep {
		if !isPanelMTASTSRecord(record) {
			t.Fatalf("kept non-MTA-STS record: %+v", record)
		}
	}
}

func TestPlanMailRecord_DiscoveryOperatorRecordsKeepTheirSlots(t *testing.T) {
	cases := []models.DnsRecord{
		{Type: "SRV", Name: "_imaps._tcp", Content: "1 993 imap.operator.example.", Priority: 0},
		{Type: "SRV", Name: "_imaps._tcp", Content: "0 1 993 imap.operator.example.", Priority: 0},
		{Type: "SRV", Name: "_submission._tcp", Content: "1 587 smtp.operator.example.", Priority: 0},
		{Type: "SRV", Name: "_caldavs._tcp", Content: "1 443 calendar.operator.example.", Priority: 0},
		{Type: "TXT", Name: "_smtp._tls", Content: `"v=TLSRPTv1; rua=mailto:tls-reports@example.net"`},
		{Type: "TXT", Name: "_caldavs._tcp", Content: `"path=/custom/caldav"`},
	}
	desired := buildMailServiceDiscoveryRecords("example.com")
	for _, record := range cases {
		matched := false
		for _, want := range desired {
			if want.Type != record.Type || want.Name != record.Name {
				continue
			}
			matched = true
			if action, _ := planMailRecord("example.com", []models.DnsRecord{record}, want); action != mailRecordKeep {
				t.Errorf("tenant record %+v did not block competing panel record %+v", record, want)
			}
		}
		if !matched {
			t.Fatalf("no competing panel default tested for %+v", record)
		}
	}
}

func TestHostFromAgentURL(t *testing.T) {
	cases := map[string]string{
		"https://1.2.3.4:9090":    "1.2.3.4",
		"http://1.2.3.4":          "1.2.3.4",
		"grpc://1.2.3.4:9090/api": "1.2.3.4",
		"bare-host.example.com":   "", // not an IP, hostFromAgentURL only returns IPv4 strings
		"":                        "",
	}
	for in, want := range cases {
		if got := hostFromAgentURL(in); got != want {
			t.Errorf("hostFromAgentURL(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestPanelDiscoveryHost(t *testing.T) {
	cases := map[string]string{
		"https://panel.example.net:8443/base": "panel.example.net",
		"panel.example.net":                   "panel.example.net",
		"https://PANEL.EXAMPLE.NET.":          "panel.example.net",
		"https://127.0.0.1:8443":              "",
		"http://localhost:8080":               "",
		"":                                    "",
	}
	for in, want := range cases {
		if got := panelDiscoveryHost(in); got != want {
			t.Errorf("panelDiscoveryHost(%q)=%q, want %q", in, got, want)
		}
	}
}

func TestBuildMailDiscoveryRecordsUsesPanelHost(t *testing.T) {
	got := buildMailDiscoveryRecords("example.com", "panel.example.net", nil)
	if len(got) != 3 {
		t.Fatalf("got %d records, want 3: %+v", len(got), got)
	}
	// Outlook follows the SRV target and checks the panel's own
	// certificate, which autodiscover.<domain> over HTTPS would not match.
	srv := got[len(got)-1]
	if srv.Type != "SRV" || srv.Name != "_autodiscover._tcp" || srv.Priority != 0 ||
		srv.TTL != 3600 || srv.Content != "0 443 panel.example.net." {
		t.Errorf("autodiscover SRV = %+v", srv)
	}
	got = got[:len(got)-1]
	wantNames := map[string]bool{"autoconfig": false, "autodiscover": false}
	for _, record := range got {
		if record.Type != "CNAME" {
			t.Errorf("type=%q, want CNAME", record.Type)
		}
		if record.TTL != 3600 {
			t.Errorf("ttl=%d, want 3600", record.TTL)
		}
		if record.Content != "panel.example.net." {
			t.Errorf("content=%q, want panel.example.net.", record.Content)
		}
		if _, ok := wantNames[record.Name]; !ok {
			t.Errorf("unexpected owner %q", record.Name)
		}
		wantNames[record.Name] = true
	}
	for name, seen := range wantNames {
		if !seen {
			t.Errorf("missing %s CNAME", name)
		}
	}
}

func TestBuildMailDiscoveryRecordsSkipsExistingOrSelfReferentialOwners(t *testing.T) {
	current := []models.DnsRecord{
		{Type: "A", Name: "autoconfig", Content: "203.0.113.5"},
		{Type: "SRV", Name: "_autodiscover._tcp.example.com.", Content: "0 443 autodiscover.outlook.com."},
	}
	got := buildMailDiscoveryRecords("example.com", "autodiscover.example.com", current)
	if len(got) != 0 {
		t.Fatalf("got %d records, want 0: %+v", len(got), got)
	}
}

func TestMailDiscoveryReconcilesManagedTargets(t *testing.T) {
	const domain = "example.com"
	var current []models.DnsRecord
	for _, want := range buildMailDiscoveryRecords(domain, "old.example.net", nil) {
		action, record := planMailRecord(domain, current, want)
		require.Equal(t, mailRecordCreate, action)
		require.True(t, record.Managed)
		record.ID = uuid.New()
		current = append(current, record)
	}
	require.Len(t, current, 3)

	desired := buildMailDiscoveryRecords(domain, "new.example.net", current)
	require.Len(t, desired, 3)
	for _, want := range desired {
		action, updated := planMailRecord(domain, current, want)
		require.Equal(t, mailRecordUpdate, action, want.Name)
		require.True(t, updated.Managed)
		idx := slices.IndexFunc(current, func(r models.DnsRecord) bool { return r.Name == want.Name })
		require.GreaterOrEqual(t, idx, 0)
		require.Equal(t, current[idx].ID, updated.ID)
		current[idx] = updated

		action, _ = planMailRecord(domain, current, want)
		require.Equal(t, mailRecordKeep, action, want.Name)
	}

	data := make(map[string]string)
	for _, record := range DnsRecordsToProto(current) {
		data[record.Name] = record.Data
	}
	require.Equal(t, map[string]string{
		"autoconfig":         "new.example.net.",
		"autodiscover":       "new.example.net.",
		"_autodiscover._tcp": "0 0 443 new.example.net.",
	}, data)
}

func TestAutodiscoverRespectsZoneRelativeOwners(t *testing.T) {
	for _, tc := range []struct {
		name    string
		publish bool
	}{
		{"_autodiscover._tcp", false},
		{"_AUTODISCOVER._TCP.Example.com.", false},
		{"_autodiscover._tcp.example.com", true}, // relative, under example.com.example.com
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := []models.DnsRecord{{Type: "TXT", Name: tc.name, Content: `"tenant"`}}
			desired := buildMailDiscoveryRecords("example.com", "panel.example.net", current)
			published := slices.ContainsFunc(desired, func(r models.DnsRecord) bool {
				return r.Name == "_autodiscover._tcp"
			})
			require.Equal(t, tc.publish, published)
		})
	}
}
