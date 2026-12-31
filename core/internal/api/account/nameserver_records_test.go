package account_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type nameserverZoneFixture struct {
	*caaFixture
	// ns1 is the stored address of the fleet's first nameserver.
	ns1 models.DnsRecord
}

// newNameserverZoneFixture gives a hosting account the zone that holds the
// fleet nameservers ns1 and ns2, with ns1's address in it.
func newNameserverZoneFixture(t *testing.T) *nameserverZoneFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := &nameserverZoneFixture{caaFixture: newCAAFixture(t)}
	require.NoError(t, f.db.QueryRow(`SELECT name FROM domains WHERE id=$1`, f.domainID).Scan(&f.domainName))
	useFleetNameservers(t, "ns1."+f.domainName, "ns2."+f.domainName)
	f.ns1 = models.DnsRecord{ZoneID: f.zone.ID, Type: "A", Name: "ns1", Content: "192.0.2.1", TTL: 3600}
	require.NoError(t, f.records.Create(t.Context(), &f.ns1))
	return f
}

func (f *nameserverZoneFixture) requireNS1Kept(t *testing.T) {
	t.Helper()
	recs, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	var at []models.DnsRecord
	for _, r := range recs {
		if r.Name == "ns1" {
			at = append(at, r)
		}
	}
	require.Equal(t, []models.DnsRecord{f.ns1}, at)
}

func TestNameserverRecordsRefuseChanges(t *testing.T) {
	f := newNameserverZoneFixture(t)
	refused := func(method, path, body string) {
		t.Helper()
		rec := f.do(t, method, path, body)
		requireStatus(t, rec, http.StatusConflict)
		requireErrorCode(t, rec.Body.Bytes(), "nameserver_record")
	}
	www := f.createRecord(t, "A", "www", "192.0.2.5")

	for _, name := range []string{"ns1", "NS1", "ns1." + f.domainName + ".", "NS1." + strings.ToUpper(f.domainName) + ".", "ns2"} {
		for recType, content := range map[string]string{
			"A": "192.0.2.99", "AAAA": "2001:db8::99", "CNAME": "www", "TXT": "hello", "CAA": `0 issue \"ca.test\"`,
		} {
			refused(http.MethodPost, "/dns/records", fmt.Sprintf(`{"type":%q,"name":%q,"content":"%s"}`, recType, name, content))
		}
		refused(http.MethodPut, "/dns/records/"+www, fmt.Sprintf(`{"name":%q}`, name))
	}
	ns1 := "/dns/records/" + f.ns1.ID.String()
	refused(http.MethodPut, ns1, `{"content":"192.0.2.99"}`)
	refused(http.MethodPut, ns1, `{"name":"old-ns1"}`)
	refused(http.MethodPut, ns1, `{"ttl":60}`)
	refused(http.MethodDelete, ns1, "")
	f.requireNS1Kept(t)
	got, err := f.records.FindByID(t.Context(), uuid.MustParse(www))
	require.NoError(t, err)
	require.Equal(t, "www", got.Name)

	// A name outside the fleet is free: a third nameserver starts this way.
	ns3 := f.createRecord(t, "A", "ns3", "192.0.2.3")
	requireStatus(t, f.do(t, http.MethodDelete, "/dns/records/"+ns3, ""), http.StatusNoContent)
}

// A CNAME at a nameserver's name keeps the panel from adding the address, so
// it may be deleted, and only that.
func TestNameserverCNAMECanOnlyBeDeleted(t *testing.T) {
	f := newNameserverZoneFixture(t)
	add := func(recType, name, content string) models.DnsRecord {
		t.Helper()
		rec := models.DnsRecord{ZoneID: f.zone.ID, Type: recType, Name: name, Content: content, TTL: 3600}
		require.NoError(t, f.records.Create(t.Context(), &rec))
		return rec
	}
	path := func(rec models.DnsRecord) string { return "/dns/records/" + rec.ID.String() }
	for recType, content := range map[string]string{"AAAA": "2001:db8::2", "TXT": `"hello"`, "CAA": `0 issue "ca.test"`, "MX": "mail.example."} {
		rec := f.do(t, http.MethodDelete, path(add(recType, "ns1", content)), "")
		requireStatus(t, rec, http.StatusConflict)
		requireErrorCode(t, rec.Body.Bytes(), "nameserver_record")
	}
	cname := add("CNAME", "ns2", "elsewhere.example.")
	for _, body := range []string{`{"content":"other.example."}`, `{"name":"old-ns2"}`, `{"ttl":60}`} {
		rec := f.do(t, http.MethodPut, path(cname), body)
		requireStatus(t, rec, http.StatusConflict)
		requireErrorCode(t, rec.Body.Bytes(), "nameserver_record")
	}
	// An import replaces the zone's other records, not those at a nameserver.
	before, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	body, err := json.Marshal(map[string]string{"bind_data": "www." + f.domainName + ". 300 IN A 192.0.2.5"})
	require.NoError(t, err)
	requireStatus(t, f.do(t, http.MethodPost, "/dns/import", string(body)), http.StatusOK)
	after, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	kept := 0
	for _, rec := range before {
		if rec.Name == "ns1" || rec.Name == "ns2" {
			require.Contains(t, after, rec)
			kept++
		}
	}
	require.Equal(t, 6, kept)

	requireStatus(t, f.do(t, http.MethodDelete, path(cname), ""), http.StatusNoContent)
	rec := f.do(t, http.MethodPost, "/dns/records", `{"type":"CNAME","name":"ns2","content":"elsewhere.example."}`)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "nameserver_record")
}

func TestImportKeepsNameserverRecords(t *testing.T) {
	f := newNameserverZoneFixture(t)
	f.createRecord(t, "A", "old", "192.0.2.4")
	// The layout of a Cloudflare export, with one name in upper case.
	origin := f.domainName
	file := strings.Join([]string{
		";; SOA Record",
		origin + "\t3600\tIN\tSOA\talec.ns.cloudflare.com. dns.cloudflare.com. 2052 10000 2400 604800 3600",
		"",
		";; NS Records",
		origin + ".\t86400\tIN\tNS\talec.ns.cloudflare.com.",
		"",
		";; A Records",
		"NS1." + strings.ToUpper(origin) + ".\t1\tIN\tA\t192.0.2.99",
		"ns2." + origin + ".\t1\tIN\tA\t192.0.2.98",
		"www." + origin + ".\t1\tIN\tA\t192.0.2.5",
		"",
		";; TXT Records",
		origin + ".\t3600\tIN\tTXT\t\"google-site-verification=abc\"",
	}, "\n")
	body, err := json.Marshal(map[string]string{"bind_data": file})
	require.NoError(t, err)
	type skip struct{ Type, Name, Reason string }
	var preview struct {
		Data struct {
			Import, Replace int
			Skipped         []skip
		}
	}
	rec := f.do(t, http.MethodPost, "/dns/import/preview", string(body))
	requireStatus(t, rec, http.StatusOK)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &preview))

	var got struct {
		Data struct {
			Imported int
			Skipped  []skip
		}
	}
	withCount, err := json.Marshal(map[string]any{"bind_data": file, "expected_replace": preview.Data.Replace})
	require.NoError(t, err)
	rec = f.do(t, http.MethodPost, "/dns/import", string(withCount))
	requireStatus(t, rec, http.StatusOK)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))

	assert.Equal(t, 2, got.Data.Imported)
	assert.Equal(t, preview.Data.Import, got.Data.Imported)
	assert.Equal(t, preview.Data.Skipped, got.Data.Skipped)
	reasons := map[string]string{}
	for _, s := range got.Data.Skipped {
		reasons[s.Type+" "+strings.ToLower(s.Name)] = s.Reason
	}
	assert.Equal(t, map[string]string{
		"SOA @": "apex NS/SOA managed by the panel",
		"NS @":  "apex NS/SOA managed by the panel",
		"A ns1": "nameserver address managed by the panel",
		"A ns2": "nameserver address managed by the panel",
	}, reasons)
	f.requireNS1Kept(t)
	recs, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	var names []string
	for _, r := range recs {
		if r.Type == "A" || r.Type == "TXT" {
			names = append(names, r.Type+" "+r.Name+" "+r.Content)
		}
	}
	assert.ElementsMatch(t, []string{
		"A ns1 192.0.2.1", "A www 192.0.2.5", `TXT @ "google-site-verification=abc"`,
	}, names, "the import replaces every other record")
}

func TestNameserverZoneCannotBeDeleted(t *testing.T) {
	f := newNameserverZoneFixture(t)
	domains := repo.NewDomainRepo(f.db)
	main, err := domains.FindByID(t.Context(), uuid.MustParse(f.domainID))
	require.NoError(t, err)
	removed := 0
	f.dispatcher.On(service.EventDomainDeleted, func(context.Context, service.Event) { removed++ })

	rec := f.do(t, http.MethodDelete, "", "")
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "zone_holds_nameservers")
	require.Zero(t, removed, "the node was told to remove a kept domain")
	kept, err := domains.FindByID(t.Context(), main.ID)
	require.NoError(t, err)
	require.Equal(t, models.DomainStatusActive, kept.Status)
	f.requireNS1Kept(t)

	second := &models.Domain{AccountID: main.AccountID, Name: "second-" + f.domainName, Type: models.DomainTypeAddon,
		Status: models.DomainStatusActive, DocumentRoot: "second"}
	require.NoError(t, domains.Create(t.Context(), second))
	_, err = f.db.Exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, second.ID)
	require.NoError(t, err)
	requireStatus(t, doJSON(t, f.mux, f.token, http.MethodDelete, "/domains/"+second.ID.String(), ""), http.StatusOK)

	// The parent of a nameserver's name alone can go.
	_, err = f.db.Exec(`DELETE FROM dns_records WHERE id=$1`, f.ns1.ID)
	require.NoError(t, err)
	requireStatus(t, f.do(t, http.MethodDelete, "", ""), http.StatusOK)
	require.Equal(t, 2, removed)
}
