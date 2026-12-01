// Package deliverability verifies that a domain's mail DNS records
// (MX, SPF, DKIM, DMARC, MTA-STS) are actually resolvable in public
// DNS and match what the panel published into the domain's zone. It is
// a read-only diagnostic: tenants whose domains use external DNS, or
// whose changes have not propagated, get a clear per-record status
// instead of silent mail-delivery failures.
package deliverability

import (
	"context"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Resolver is the subset of *net.Resolver the checker needs, injected
// so tests exercise the comparison logic without real DNS.
type Resolver interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

const maxConcurrentLookups = 8

// Expected holds the records the panel published for a domain, i.e.
// what public DNS should return. Empty fields are skipped (not every
// domain has a DKIM selector yet, or MTA-STS enabled).
type Expected struct {
	MX     []MXRecord
	SPF    []string // expected v=spf1 TXT records at the apex
	DKIM   []DKIMRecord
	DMARC  []string // expected v=DMARC1 TXT records at _dmarc
	MTASTS []string // expected v=STSv1 TXT records at _mta-sts
}

// MXRecord is the routing-relevant portion of an MX record. Both the
// preference and target must match: changing only the preference can route
// mail to a backup server before the intended primary.
type MXRecord struct {
	Host     string
	Priority int
}

// DKIMRecord keeps selectors distinct so key rotation does not make the
// checker silently ignore one of the records still present in the zone.
type DKIMRecord struct {
	Selector string
	Value    string
}

// Check is one per-record result. Status is one of:
// ok, missing (nothing published), mismatch (published but different),
// error (resolver failure).
type Check struct {
	Record   string `json:"record"`
	Status   string `json:"status"`
	Expected string `json:"expected,omitempty"`
	Found    string `json:"found,omitempty"`
	Detail   string `json:"detail,omitempty"`
}

// CheckDomain runs every applicable record check and returns the report in a
// stable order. A bounded worker set overlaps independent lookups without
// allowing a zone with many DKIM selectors to exhaust process resources.
func CheckDomain(ctx context.Context, r Resolver, domain string, exp Expected) []Check {
	domain = canonHost(domain)
	jobs := make([]func() Check, 0, 4+len(exp.DKIM))

	if len(exp.MX) > 0 {
		expected := append([]MXRecord(nil), exp.MX...)
		jobs = append(jobs, func() Check { return checkMX(ctx, r, domain, expected) })
	}
	if len(exp.SPF) > 0 {
		jobs = append(jobs, func() Check { return checkTXT(ctx, r, "SPF", domain, exp.SPF, "v=spf1") })
	}
	dkimRecords := append([]DKIMRecord(nil), exp.DKIM...)
	sort.Slice(dkimRecords, func(i, j int) bool {
		if dkimRecords[i].Selector != dkimRecords[j].Selector {
			return dkimRecords[i].Selector < dkimRecords[j].Selector
		}
		return dkimRecords[i].Value < dkimRecords[j].Value
	})
	dkimBySelector := make(map[string][]string, len(dkimRecords))
	for _, dkim := range dkimRecords {
		if dkim.Selector != "" && dkim.Value != "" {
			dkimBySelector[dkim.Selector] = append(dkimBySelector[dkim.Selector], dkim.Value)
		}
	}
	selectors := make([]string, 0, len(dkimBySelector))
	for selector := range dkimBySelector {
		selectors = append(selectors, selector)
	}
	sort.Strings(selectors)
	for _, selector := range selectors {
		name := selector + "._domainkey." + domain
		record := "DKIM (" + selector + ")"
		expected := append([]string(nil), dkimBySelector[selector]...)
		jobs = append(jobs, func() Check { return checkTXT(ctx, r, record, name, expected, "v=dkim1") })
	}
	if len(exp.DMARC) > 0 {
		jobs = append(jobs, func() Check {
			return checkTXT(ctx, r, "DMARC", "_dmarc."+domain, exp.DMARC, "v=dmarc1")
		})
	}
	if len(exp.MTASTS) > 0 {
		jobs = append(jobs, func() Check {
			return checkTXT(ctx, r, "MTA-STS", "_mta-sts."+domain, exp.MTASTS, "v=stsv1")
		})
	}

	out := make([]Check, len(jobs))
	if len(jobs) == 0 {
		return out
	}

	workerCount := min(len(jobs), maxConcurrentLookups)
	jobIndexes := make(chan int)
	var wg sync.WaitGroup
	wg.Add(workerCount)
	for range workerCount {
		go func() {
			defer wg.Done()
			for i := range jobIndexes {
				out[i] = jobs[i]()
			}
		}()
	}
	for i := range jobs {
		jobIndexes <- i
	}
	close(jobIndexes)
	wg.Wait()
	return out
}

func checkMX(ctx context.Context, r Resolver, domain string, expected []MXRecord) Check {
	want := normalizeMX(expected)
	c := Check{Record: "MX", Expected: formatMX(want)}
	mxs, err := r.LookupMX(ctx, domain)
	if err != nil {
		if isNotFound(err) {
			c.Status = "missing"
			return c
		}
		c.Status = "error"
		c.Detail = resolverErrorDetail(err)
		return c
	}
	if len(mxs) == 0 {
		c.Status = "missing"
		return c
	}
	found := make([]MXRecord, 0, len(mxs))
	for _, mx := range mxs {
		found = append(found, MXRecord{Host: mx.Host, Priority: int(mx.Pref)})
	}
	found = normalizeMX(found)
	c.Found = formatMX(found)
	if equalMX(want, found) {
		c.Status = "ok"
		return c
	}
	c.Status = "mismatch"
	return c
}

// checkTXT verifies a TXT record whose value starts with prefix (e.g.
// "v=spf1"). It compares the panel's expected value against the
// published record with that prefix; a different value is a mismatch,
// no record with the prefix is missing.
func checkTXT(ctx context.Context, r Resolver, record, name string, expected []string, prefix string) Check {
	expected = append([]string(nil), expected...)
	sort.Strings(expected)
	c := Check{Record: record, Expected: strings.Join(expected, ", ")}
	txts, err := r.LookupTXT(ctx, name)
	if err != nil {
		if isNotFound(err) {
			c.Status = "missing"
			return c
		}
		c.Status = "error"
		c.Detail = resolverErrorDetail(err)
		return c
	}
	candidates := make([]string, 0, len(txts))
	for _, t := range txts {
		if hasVersionPrefix(t, prefix) {
			candidates = append(candidates, strings.TrimSpace(t))
		}
	}
	if len(candidates) == 0 {
		c.Status = "missing"
		return c
	}
	sort.Strings(candidates)
	c.Found = strings.Join(candidates, ", ")
	if len(expected) == 1 && len(candidates) == 1 && normalizeTXT(candidates[0]) == normalizeTXT(expected[0]) {
		c.Status = "ok"
	} else {
		c.Status = "mismatch"
	}
	return c
}

func normalizeMX(records []MXRecord) []MXRecord {
	out := make([]MXRecord, 0, len(records))
	seen := make(map[string]struct{}, len(records))
	for _, record := range records {
		record.Host = canonHost(record.Host)
		key := strconv.Itoa(record.Priority) + "\x00" + record.Host
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, record)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].Host < out[j].Host
	})
	return out
}

func equalMX(a, b []MXRecord) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func formatMX(records []MXRecord) string {
	values := make([]string, 0, len(records))
	for _, record := range records {
		values = append(values, strconv.Itoa(record.Priority)+" "+record.Host)
	}
	return strings.Join(values, ", ")
}

// canonHost lowercases and strips the trailing dot so "mail.x.com."
// and "mail.x.com" compare equal.
func canonHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

// normalizeTXT collapses internal whitespace so cosmetic spacing
// differences in a TXT value do not read as a mismatch.
func normalizeTXT(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func hasVersionPrefix(value, prefix string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	if !strings.HasPrefix(value, prefix) {
		return false
	}
	if len(value) == len(prefix) {
		return true
	}
	next := value[len(prefix)]
	return next == ';' || next == ' ' || next == '\t' || next == '\r' || next == '\n'
}

func resolverErrorDetail(err error) string {
	var dnsErr *net.DNSError
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &dnsErr) && dnsErr.IsTimeout) {
		return "DNS lookup timed out."
	}
	return "DNS lookup failed."
}

func isNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

// Record is the minimal shape of a stored zone record the extractor
// needs. Callers pass the panel's published DnsRecord rows.
type Record struct {
	Type     string
	Name     string
	Content  string
	Priority int
}

// ExpectedFromRecords maps the panel's published zone records to the
// Expected values the checker verifies against public DNS. It reads
// apex MX, apex SPF (v=spf1 TXT), _dmarc, <selector>._domainkey DKIM,
// and _mta-sts. TXT contents are dechunked/unquoted to match what a
// resolver returns.
func ExpectedFromRecords(domain string, records []Record) Expected {
	var exp Expected
	for _, r := range records {
		name := relativeOwner(r.Name, domain)
		switch strings.ToUpper(strings.TrimSpace(r.Type)) {
		case "MX":
			if isApex(name) {
				exp.MX = append(exp.MX, expectedMXRecord(r.Content, r.Priority))
			}
		case "TXT":
			val := DechunkTXT(r.Content)
			switch {
			case isApex(name) && hasVersionPrefix(val, "v=spf1"):
				exp.SPF = append(exp.SPF, val)
			case name == "_dmarc" && hasVersionPrefix(val, "v=dmarc1"):
				exp.DMARC = append(exp.DMARC, val)
			case name == "_mta-sts" && hasVersionPrefix(val, "v=stsv1"):
				exp.MTASTS = append(exp.MTASTS, val)
			case strings.HasSuffix(name, "._domainkey") && hasVersionPrefix(val, "v=dkim1"):
				exp.DKIM = append(exp.DKIM, DKIMRecord{
					Selector: strings.TrimSuffix(name, "._domainkey"),
					Value:    val,
				})
			}
		}
	}
	sort.Strings(exp.SPF)
	sort.Strings(exp.DMARC)
	sort.Strings(exp.MTASTS)
	sort.Slice(exp.DKIM, func(i, j int) bool {
		if exp.DKIM[i].Selector != exp.DKIM[j].Selector {
			return exp.DKIM[i].Selector < exp.DKIM[j].Selector
		}
		return exp.DKIM[i].Value < exp.DKIM[j].Value
	})
	return exp
}

// expectedMXRecord accepts both database shapes supported by the agent
// serializer: separate priority/content fields and complete MX RDATA stored in
// content when the priority column is zero.
func expectedMXRecord(content string, priority int) MXRecord {
	content = strings.TrimSpace(content)
	if priority == 0 {
		fields := strings.Fields(content)
		if len(fields) == 2 {
			parsed, err := strconv.ParseUint(fields[0], 10, 16)
			if err == nil {
				priority = int(parsed)
				content = fields[1]
			}
		}
	}
	return MXRecord{Host: content, Priority: priority}
}

func relativeOwner(name, domain string) string {
	name = canonHost(name)
	domain = canonHost(domain)
	if name == domain {
		return "@"
	}
	if domain != "" {
		name = strings.TrimSuffix(name, "."+domain)
	}
	return name
}

func isApex(name string) bool {
	return name == "" || name == "@"
}

// DechunkTXT reverses quoteTXT/chunkTXT: it concatenates the contents
// of every quoted character-string (matching how a resolver reassembles
// adjacent segments — no separator between them) and unescapes \" and
// \\. A bare unquoted value is returned trimmed.
func DechunkTXT(content string) string {
	content = strings.TrimSpace(content)
	if content == "" || content[0] != '"' {
		return content
	}
	var b strings.Builder
	inQuote := false
	escaped := false
	for i := 0; i < len(content); i++ {
		c := content[i]
		if escaped {
			b.WriteByte(c)
			escaped = false
			continue
		}
		switch c {
		case '\\':
			if inQuote {
				escaped = true
			}
		case '"':
			inQuote = !inQuote
		default:
			if inQuote {
				b.WriteByte(c)
			}
		}
	}
	return b.String()
}
