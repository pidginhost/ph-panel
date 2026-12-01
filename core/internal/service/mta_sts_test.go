package service

import (
	"strings"
	"testing"
)

// findRecord returns the first record matching type+name, or a zero
// record (and false) when absent.
func findMTAStsRecord(recs []mtaStsRecordView, typ, name string) (mtaStsRecordView, bool) {
	for _, r := range recs {
		if r.Type == typ && r.Name == name {
			return r, true
		}
	}
	return mtaStsRecordView{}, false
}

type mtaStsRecordView struct{ Type, Name, Content string }

func viewMTASTS(domain, ipv4, ipv6, mode string) []mtaStsRecordView {
	recs := buildMTASTSRecords(domain, ipv4, ipv6, mode)
	out := make([]mtaStsRecordView, 0, len(recs))
	for _, r := range recs {
		out = append(out, mtaStsRecordView{Type: r.Type, Name: r.Name, Content: r.Content})
	}
	return out
}

// TestBuildMTASTSRecords_NoneEmitsNothing: mode "none" or "" must not
// publish any MTA-STS records — the policy host is then absent and
// senders must not be told a policy exists.
func TestBuildMTASTSRecords_NoneEmitsNothing(t *testing.T) {
	for _, mode := range []string{"none", "", "  ", "None"} {
		if got := buildMTASTSRecords("example.com", "203.0.113.10", "2001:db8::1", mode); got != nil {
			t.Errorf("mode %q: want nil, got %d records", mode, len(got))
		}
	}
}

// TestBuildMTASTSRecords_TestingEmitsHostAndTXT: an active policy
// publishes the mta-sts A/AAAA host (so the policy URL resolves) and
// the _mta-sts TXT with the STSv1 version and a changing id token.
func TestBuildMTASTSRecords_TestingEmitsHostAndTXT(t *testing.T) {
	recs := viewMTASTS("example.com", "203.0.113.10", "2001:db8::1", "testing")

	a, ok := findMTAStsRecord(recs, "A", "mta-sts")
	if !ok || a.Content != "203.0.113.10" {
		t.Errorf("A mta-sts: ok=%v content=%q, want 203.0.113.10", ok, a.Content)
	}
	aaaa, ok := findMTAStsRecord(recs, "AAAA", "mta-sts")
	if !ok || aaaa.Content != "2001:db8::1" {
		t.Errorf("AAAA mta-sts: ok=%v content=%q, want 2001:db8::1", ok, aaaa.Content)
	}
	txt, ok := findMTAStsRecord(recs, "TXT", "_mta-sts")
	if !ok {
		t.Fatal("missing _mta-sts TXT")
	}
	if !strings.Contains(txt.Content, "v=STSv1") {
		t.Errorf("_mta-sts TXT missing v=STSv1: %q", txt.Content)
	}
	if !strings.Contains(txt.Content, "id=") {
		t.Errorf("_mta-sts TXT missing id=: %q", txt.Content)
	}
}

// TestBuildMTASTSRecords_OmitsMissingIPFamily: when only IPv4 is known
// the AAAA host record is skipped (no empty-content record), mirroring
// buildMailRecords.
func TestBuildMTASTSRecords_OmitsMissingIPFamily(t *testing.T) {
	recs := viewMTASTS("example.com", "203.0.113.10", "", "enforce")
	if _, ok := findMTAStsRecord(recs, "AAAA", "mta-sts"); ok {
		t.Error("AAAA mta-sts emitted with no IPv6 address")
	}
	if _, ok := findMTAStsRecord(recs, "A", "mta-sts"); !ok {
		t.Error("A mta-sts missing")
	}
}

// TestBuildMTASTSRecords_OmitsPolicyWithoutHostAddress: advertising
// _mta-sts without an address for mta-sts.<domain> makes senders fetch
// a policy host that cannot resolve.
func TestBuildMTASTSRecords_OmitsPolicyWithoutHostAddress(t *testing.T) {
	if got := buildMTASTSRecords("example.com", "", "", "testing"); got != nil {
		t.Fatalf("want no MTA-STS records without a host address, got %+v", got)
	}
}

// TestBuildMTASTSRecords_IDChangesWithMode: the policy id MUST change
// when the policy changes (RFC 8461 §3.1) so senders refetch. testing
// and enforce are different policies and must carry different ids.
func TestBuildMTASTSRecords_IDChangesWithMode(t *testing.T) {
	idFor := func(mode string) string {
		recs := viewMTASTS("example.com", "203.0.113.10", "", mode)
		txt, ok := findMTAStsRecord(recs, "TXT", "_mta-sts")
		if !ok {
			t.Fatalf("mode %q: no _mta-sts TXT", mode)
		}
		return txt.Content
	}
	if idFor("testing") == idFor("enforce") {
		t.Error("policy id identical across testing/enforce; senders would not refetch on a mode change")
	}
}

// TestBuildMTASTSRecords_IDStable: identical policy inputs yield an
// identical id so zone diffs stay quiet and tests are deterministic.
func TestBuildMTASTSRecords_IDStable(t *testing.T) {
	a := viewMTASTS("example.com", "203.0.113.10", "2001:db8::1", "testing")
	b := viewMTASTS("example.com", "203.0.113.10", "2001:db8::1", "testing")
	ta, _ := findMTAStsRecord(a, "TXT", "_mta-sts")
	tb, _ := findMTAStsRecord(b, "TXT", "_mta-sts")
	if ta.Content != tb.Content {
		t.Errorf("id not stable: %q vs %q", ta.Content, tb.Content)
	}
}
