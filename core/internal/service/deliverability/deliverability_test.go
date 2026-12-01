package deliverability

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeResolver is a table-driven stub Resolver for the checker tests.
type fakeResolver struct {
	mx  map[string][]*net.MX
	txt map[string][]string
	err map[string]error
}

func (f fakeResolver) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	if e, ok := f.err["mx:"+name]; ok {
		return nil, e
	}
	return f.mx[name], nil
}

func (f fakeResolver) LookupTXT(_ context.Context, name string) ([]string, error) {
	if e, ok := f.err["txt:"+name]; ok {
		return nil, e
	}
	return f.txt[name], nil
}

func notFound() error {
	return &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}
}

func byRecord(checks []Check, record string) Check {
	for _, c := range checks {
		if c.Record == record {
			return c
		}
	}
	return Check{Record: record, Status: "<absent>"}
}

func TestCheckDomain_AllRecordsPublishedAndMatching(t *testing.T) {
	domain := "example.com"
	expected := Expected{
		MX:     []MXRecord{{Host: "mail.example.com.", Priority: 10}},
		SPF:    []string{"v=spf1 a mx ~all"},
		DKIM:   []DKIMRecord{{Selector: "phpanel", Value: "v=DKIM1; k=rsa; p=MIIBpubkey"}},
		DMARC:  []string{"v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com"},
		MTASTS: []string{"v=STSv1; id=20260101"},
	}
	res := fakeResolver{
		mx: map[string][]*net.MX{
			domain: {{Host: "mail.example.com.", Pref: 10}},
		},
		txt: map[string][]string{
			domain:                         {"v=spf1 a mx ~all"},
			"phpanel._domainkey." + domain: {"v=DKIM1; k=rsa; p=MIIBpubkey"},
			"_dmarc." + domain:             {"v=DMARC1; p=quarantine; rua=mailto:dmarc@example.com"},
			"_mta-sts." + domain:           {"v=STSv1; id=20260101"},
		},
	}

	report := CheckDomain(context.Background(), res, domain, expected)

	for _, rec := range []string{"MX", "SPF", "DKIM (phpanel)", "DMARC", "MTA-STS"} {
		assert.Equal(t, "ok", byRecord(report, rec).Status, "record %s should be ok", rec)
	}
}

func TestCheckDomain_MissingRecordsReportedMissing(t *testing.T) {
	domain := "example.com"
	expected := Expected{
		MX:    []MXRecord{{Host: "mail.example.com.", Priority: 10}},
		SPF:   []string{"v=spf1 a mx ~all"},
		DKIM:  []DKIMRecord{{Selector: "phpanel", Value: "v=DKIM1; k=rsa; p=key"}},
		DMARC: []string{"v=DMARC1; p=none"},
	}
	// Resolver returns NXDOMAIN / empty for everything.
	res := fakeResolver{
		err: map[string]error{
			"mx:" + domain:                     notFound(),
			"txt:" + domain:                    notFound(),
			"txt:phpanel._domainkey." + domain: notFound(),
			"txt:_dmarc." + domain:             notFound(),
		},
	}

	report := CheckDomain(context.Background(), res, domain, expected)

	for _, rec := range []string{"MX", "SPF", "DKIM (phpanel)", "DMARC"} {
		assert.Equal(t, "missing", byRecord(report, rec).Status, "record %s should be missing", rec)
	}
}

func TestCheckDomain_MismatchReportedMismatch(t *testing.T) {
	domain := "example.com"
	expected := Expected{
		SPF: []string{"v=spf1 a mx ~all"},
		MX:  []MXRecord{{Host: "mail.example.com.", Priority: 10}},
	}
	res := fakeResolver{
		mx:  map[string][]*net.MX{domain: {{Host: "other-mx.elsewhere.net.", Pref: 10}}},
		txt: map[string][]string{domain: {"v=spf1 include:_spf.google.com ~all"}},
	}

	report := CheckDomain(context.Background(), res, domain, expected)

	assert.Equal(t, "mismatch", byRecord(report, "SPF").Status)
	assert.Equal(t, "mismatch", byRecord(report, "MX").Status)
	// The mismatch check surfaces what it actually found for the operator.
	assert.Contains(t, byRecord(report, "SPF").Found, "google")
}

func TestCheckDomain_ResolverErrorReportedError(t *testing.T) {
	domain := "example.com"
	expected := Expected{SPF: []string{"v=spf1 ~all"}}
	res := fakeResolver{
		err: map[string]error{"txt:" + domain: errors.New("SERVFAIL")},
	}

	report := CheckDomain(context.Background(), res, domain, expected)
	spf := byRecord(report, "SPF")
	assert.Equal(t, "error", spf.Status)
	assert.Equal(t, "DNS lookup failed.", spf.Detail)
	assert.NotContains(t, spf.Detail, "SERVFAIL")
}

func TestCheckDomain_SkipsRecordsNotExpected(t *testing.T) {
	// A domain with no DKIM selector yet (first mailbox not added) must
	// not produce a spurious DKIM "missing" — it's simply not applicable.
	domain := "example.com"
	expected := Expected{SPF: []string{"v=spf1 ~all"}, MX: []MXRecord{{Host: "mail.example.com.", Priority: 10}}}
	res := fakeResolver{
		mx:  map[string][]*net.MX{domain: {{Host: "mail.example.com.", Pref: 10}}},
		txt: map[string][]string{domain: {"v=spf1 ~all"}},
	}

	report := CheckDomain(context.Background(), res, domain, expected)
	require.NotEmpty(t, report)
	assert.Equal(t, "<absent>", byRecord(report, "DKIM").Status, "DKIM must be omitted when no selector is known")
	assert.Equal(t, "<absent>", byRecord(report, "DMARC").Status, "DMARC must be omitted when not expected")
}

func TestCheckDomain_NoExpectedRecordsReturnsEmptySlice(t *testing.T) {
	report := CheckDomain(context.Background(), fakeResolver{}, "example.com", Expected{})

	require.NotNil(t, report)
	assert.Empty(t, report)
}

func TestCheckDomain_MXRequiresExactHostAndPrioritySet(t *testing.T) {
	tests := []struct {
		name  string
		mxs   []*net.MX
		want  string
		found string
	}{
		{
			name:  "all expected records in any response order",
			mxs:   []*net.MX{{Host: "backup.example.com.", Pref: 20}, {Host: "mail.example.com.", Pref: 10}},
			want:  "ok",
			found: "10 mail.example.com, 20 backup.example.com",
		},
		{
			name:  "missing expected host",
			mxs:   []*net.MX{{Host: "mail.example.com.", Pref: 10}},
			want:  "mismatch",
			found: "10 mail.example.com",
		},
		{
			name: "unexpected public host",
			mxs: []*net.MX{
				{Host: "mail.example.com.", Pref: 10},
				{Host: "backup.example.com.", Pref: 20},
				{Host: "stale.example.net.", Pref: 30},
			},
			want:  "mismatch",
			found: "10 mail.example.com, 20 backup.example.com, 30 stale.example.net",
		},
		{
			name: "priority drift",
			mxs: []*net.MX{
				{Host: "mail.example.com.", Pref: 20},
				{Host: "backup.example.com.", Pref: 10},
			},
			want:  "mismatch",
			found: "10 backup.example.com, 20 mail.example.com",
		},
	}

	expected := Expected{MX: []MXRecord{
		{Host: "mail.example.com.", Priority: 10},
		{Host: "backup.example.com.", Priority: 20},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := CheckDomain(context.Background(), fakeResolver{
				mx: map[string][]*net.MX{"example.com": tt.mxs},
			}, "example.com", expected)

			mx := byRecord(report, "MX")
			assert.Equal(t, tt.want, mx.Status)
			assert.Equal(t, "10 mail.example.com, 20 backup.example.com", mx.Expected)
			assert.Equal(t, tt.found, mx.Found)
		})
	}
}

func TestCheckDomain_TXTRejectsVersionLookalikesAndDuplicateCandidates(t *testing.T) {
	tests := []struct {
		name   string
		txts   []string
		status string
		found  string
	}{
		{
			name:   "lookalike version is not SPF",
			txts:   []string{"v=spf10 include:bad.example ~all"},
			status: "missing",
		},
		{
			name:   "duplicate SPF records are a mismatch",
			txts:   []string{"v=spf1 a mx ~all", "v=spf1 include:stale.example ~all"},
			status: "mismatch",
			found:  "v=spf1 a mx ~all, v=spf1 include:stale.example ~all",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			report := CheckDomain(context.Background(), fakeResolver{
				txt: map[string][]string{"example.com": tt.txts},
			}, "example.com", Expected{SPF: []string{"v=spf1 a mx ~all"}})

			spf := byRecord(report, "SPF")
			assert.Equal(t, tt.status, spf.Status)
			assert.Equal(t, tt.found, spf.Found)
		})
	}
}

func TestCheckDomain_ChecksEveryDKIMSelector(t *testing.T) {
	report := CheckDomain(context.Background(), fakeResolver{
		txt: map[string][]string{
			"current._domainkey.example.com":  {"v=DKIM1; p=CURRENT"},
			"previous._domainkey.example.com": {"v=DKIM1; p=STALE"},
		},
	}, "example.com", Expected{DKIM: []DKIMRecord{
		{Selector: "previous", Value: "v=DKIM1; p=PREVIOUS"},
		{Selector: "current", Value: "v=DKIM1; p=CURRENT"},
	}})

	assert.Equal(t, "ok", byRecord(report, "DKIM (current)").Status)
	assert.Equal(t, "mismatch", byRecord(report, "DKIM (previous)").Status)
}

func TestCheckDomain_DuplicateManagedTXTRecordsCannotReportOK(t *testing.T) {
	expected := ExpectedFromRecords("example.com", []Record{
		{Type: "TXT", Name: "@", Content: `"v=spf1 include:z.example ~all"`},
		{Type: "TXT", Name: "@", Content: `"v=spf1 include:a.example ~all"`},
		{Type: "TXT", Name: "selector._domainkey", Content: `"v=DKIM1; p=OLD"`},
		{Type: "TXT", Name: "selector._domainkey", Content: `"v=DKIM1; p=NEW"`},
	})
	report := CheckDomain(context.Background(), fakeResolver{
		txt: map[string][]string{
			"example.com":                     {"v=spf1 include:a.example ~all"},
			"selector._domainkey.example.com": {"v=DKIM1; p=NEW"},
		},
	}, "example.com", expected)

	spf := byRecord(report, "SPF")
	assert.Equal(t, "mismatch", spf.Status)
	assert.Equal(t,
		"v=spf1 include:a.example ~all, v=spf1 include:z.example ~all",
		spf.Expected,
	)
	dkim := byRecord(report, "DKIM (selector)")
	assert.Equal(t, "mismatch", dkim.Status)
	assert.Equal(t, "v=DKIM1; p=NEW, v=DKIM1; p=OLD", dkim.Expected)
}

type concurrentResolver struct {
	mxStarted  chan struct{}
	txtStarted chan struct{}
	releaseMX  chan struct{}
	mxOnce     sync.Once
	txtOnce    sync.Once
}

func (r *concurrentResolver) LookupMX(_ context.Context, _ string) ([]*net.MX, error) {
	r.mxOnce.Do(func() { close(r.mxStarted) })
	<-r.releaseMX
	return []*net.MX{{Host: "mail.example.com.", Pref: 10}}, nil
}

func (r *concurrentResolver) LookupTXT(_ context.Context, _ string) ([]string, error) {
	r.txtOnce.Do(func() { close(r.txtStarted) })
	return []string{"v=spf1 ~all"}, nil
}

func TestCheckDomain_StartsIndependentLookupsConcurrently(t *testing.T) {
	resolver := &concurrentResolver{
		mxStarted:  make(chan struct{}),
		txtStarted: make(chan struct{}),
		releaseMX:  make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(resolver.releaseMX) }) }
	t.Cleanup(release)

	done := make(chan []Check, 1)
	go func() {
		done <- CheckDomain(context.Background(), resolver, "example.com", Expected{
			MX:  []MXRecord{{Host: "mail.example.com.", Priority: 10}},
			SPF: []string{"v=spf1 ~all"},
		})
	}()

	select {
	case <-resolver.mxStarted:
	case <-time.After(time.Second):
		t.Fatal("MX lookup did not start")
	}
	select {
	case <-resolver.txtStarted:
	case <-time.After(time.Second):
		t.Fatal("TXT lookup waited for the blocked MX lookup")
	}
	release()

	select {
	case report := <-done:
		assert.Equal(t, "ok", byRecord(report, "MX").Status)
		assert.Equal(t, "ok", byRecord(report, "SPF").Status)
	case <-time.After(time.Second):
		t.Fatal("check did not finish after the MX lookup was released")
	}
}

type boundedResolver struct {
	started chan string
	release chan struct{}
}

func (r *boundedResolver) LookupMX(context.Context, string) ([]*net.MX, error) {
	return nil, errors.New("unexpected MX lookup")
}

func (r *boundedResolver) LookupTXT(_ context.Context, name string) ([]string, error) {
	r.started <- name
	<-r.release
	return []string{"v=DKIM1; p=KEY"}, nil
}

func TestCheckDomain_BoundsConcurrentLookups(t *testing.T) {
	const selectorCount = maxConcurrentLookups + 12
	expected := Expected{DKIM: make([]DKIMRecord, 0, selectorCount)}
	for i := range selectorCount {
		expected.DKIM = append(expected.DKIM, DKIMRecord{
			Selector: "selector-" + strconv.Itoa(i),
			Value:    "v=DKIM1; p=KEY",
		})
	}

	resolver := &boundedResolver{
		started: make(chan string, selectorCount),
		release: make(chan struct{}),
	}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(resolver.release) }) }
	t.Cleanup(release)

	done := make(chan []Check, 1)
	go func() {
		done <- CheckDomain(context.Background(), resolver, "example.com", expected)
	}()

	for range maxConcurrentLookups {
		select {
		case <-resolver.started:
		case <-time.After(time.Second):
			t.Fatal("DNS lookup did not start")
		}
	}
	select {
	case name := <-resolver.started:
		t.Fatalf("lookup %q exceeded the concurrency limit", name)
	default:
	}

	release()
	select {
	case report := <-done:
		assert.Len(t, report, selectorCount)
		assert.Equal(t, selectorCount-maxConcurrentLookups, len(resolver.started))
	case <-time.After(time.Second):
		t.Fatal("bounded checks did not finish after release")
	}
}

func TestDechunkTXT(t *testing.T) {
	cases := []struct{ in, want string }{
		{`"v=spf1 a mx ~all"`, "v=spf1 a mx ~all"},
		{`"seg1" "seg2"`, "seg1seg2"}, // chunked DKIM: concatenated, no space
		{`"v=DKIM1; k=rsa; p=" "AAAB123"`, "v=DKIM1; k=rsa; p=AAAB123"},
		{`unquoted`, "unquoted"},
		{`unquoted "embedded" value`, `unquoted "embedded" value`},
		{`"esc \" quote"`, `esc " quote`}, // unescape
		{`"a\\b"`, `a\b`},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, DechunkTXT(c.in), "input %q", c.in)
	}
}

func TestExpectedFromRecords(t *testing.T) {
	recs := []Record{
		{Type: "MX", Name: "example.com.", Content: "mail.example.com.", Priority: 10},
		{Type: "MX", Name: "@", Content: "20 backup.example.com.", Priority: 0},
		{Type: "TXT", Name: "example.com", Content: `"v=spf1 a mx ~all"`},
		{Type: "TXT", Name: "_dmarc.example.com.", Content: `"v=DMARC1; p=none"`},
		{Type: "TXT", Name: "phpanel._domainkey.example.com.", Content: `"v=DKIM1; k=rsa; p=" "KEYDATA"`},
		{Type: "TXT", Name: "rotated._domainkey.example.com.", Content: `"v=DKIM1; k=rsa; p=ROTATED"`},
		{Type: "TXT", Name: "_mta-sts.example.com", Content: `"v=STSv1; id=1"`},
		{Type: "TXT", Name: "@", Content: `"v=spf10 include:invalid.example"`},
		{Type: "A", Name: "mail", Content: "192.0.2.1"}, // ignored
	}
	exp := ExpectedFromRecords("example.com", recs)
	assert.Equal(t, []MXRecord{
		{Host: "mail.example.com.", Priority: 10},
		{Host: "backup.example.com.", Priority: 20},
	}, exp.MX)
	assert.Equal(t, []string{"v=spf1 a mx ~all"}, exp.SPF)
	assert.Equal(t, []string{"v=DMARC1; p=none"}, exp.DMARC)
	assert.Equal(t, []DKIMRecord{
		{Selector: "phpanel", Value: "v=DKIM1; k=rsa; p=KEYDATA"},
		{Selector: "rotated", Value: "v=DKIM1; k=rsa; p=ROTATED"},
	}, exp.DKIM)
	assert.Equal(t, []string{"v=STSv1; id=1"}, exp.MTASTS)
}

func TestExpectedFromRecords_IgnoresUnrelatedVersionedTXT(t *testing.T) {
	exp := ExpectedFromRecords("example.com", []Record{
		{Type: "TXT", Name: "@", Content: `"v=spf10 include:invalid.example"`},
		{Type: "TXT", Name: "_dmarc", Content: `"v=DMARC10; p=none"`},
		{Type: "TXT", Name: "_mta-sts", Content: `"google-site-verification=value"`},
		{Type: "TXT", Name: "selector._domainkey", Content: `"verification=value"`},
	})

	assert.Empty(t, exp.SPF)
	assert.Empty(t, exp.DMARC)
	assert.Empty(t, exp.MTASTS)
	assert.Empty(t, exp.DKIM)
}

func TestExpectedFromRecords_DuplicateTXTSelectionIsDeterministic(t *testing.T) {
	records := []Record{
		{Type: "TXT", Name: "@", Content: `"v=spf1 include:z.example ~all"`},
		{Type: "TXT", Name: "@", Content: `"v=spf1 include:a.example ~all"`},
		{Type: "TXT", Name: "_dmarc", Content: `"v=DMARC1; p=reject"`},
		{Type: "TXT", Name: "_dmarc", Content: `"v=DMARC1; p=none"`},
	}
	reversed := append([]Record(nil), records...)
	for left, right := 0, len(reversed)-1; left < right; left, right = left+1, right-1 {
		reversed[left], reversed[right] = reversed[right], reversed[left]
	}

	assert.Equal(t,
		ExpectedFromRecords("example.com", records),
		ExpectedFromRecords("example.com", reversed),
	)
}
