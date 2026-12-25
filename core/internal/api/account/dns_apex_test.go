package account_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// apexDNSFixture is an account whose main domain has a zone seeded with
// the fleet nameservers as its apex NS records.
type apexDNSFixture struct {
	router     http.Handler
	db         *sql.DB
	token      string
	domainID   string
	domainName string
	zone       *models.DnsZone
	records    *repo.DnsRecordRepo
}

func newApexDNSFixture(t *testing.T) *apexDNSFixture {
	t.Helper()
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	f := &apexDNSFixture{
		router:   router,
		db:       db,
		token:    accountToken(t, userID),
		domainID: mainDomainID(t, db, accountID),
		records:  repo.NewDnsRecordRepo(db),
	}
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT name FROM domains WHERE id=$1`, f.domainID).Scan(&f.domainName))
	requireStatus(t, f.do(t, "GET", "/dns/records", ""), http.StatusOK)
	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), uuid.MustParse(f.domainID))
	require.NoError(t, err)
	require.NotNil(t, zone)
	f.zone = zone
	return f
}

func (f *apexDNSFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/domains/"+f.domainID+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

// apexOwners are the spellings that all name the zone apex.
func (f *apexDNSFixture) apexOwners() []string {
	return []string{"@", "", f.domainName, f.domainName + ".", strings.ToUpper(f.domainName) + "."}
}

func (f *apexDNSFixture) createRecord(t *testing.T, recType, name, content string) string {
	t.Helper()
	body := fmt.Sprintf(`{"type":%q,"name":%q,"content":%q,"ttl":3600}`, recType, name, content)
	rec := f.do(t, "POST", "/dns/records", body)
	requireStatus(t, rec, http.StatusCreated)
	var resp struct {
		Data models.DnsRecord `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.Data.ID.String()
}

func (f *apexDNSFixture) insertRecord(t *testing.T, recType, name, content string) *models.DnsRecord {
	t.Helper()
	r := &models.DnsRecord{ZoneID: f.zone.ID, Type: recType, Name: name, Content: content, TTL: 3600}
	require.NoError(t, f.records.Create(t.Context(), r))
	return r
}

// zoneRecords renders the zone as sorted "TYPE name content" lines.
func (f *apexDNSFixture) zoneRecords(t *testing.T) []string {
	t.Helper()
	recs, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.Type+" "+r.Name+" "+r.Content)
	}
	sort.Strings(out)
	return out
}

func requireApexManaged(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.JSONEq(t,
		`{"error":"apex_managed","detail":"apex NS and SOA records are managed by the panel"}`,
		rec.Body.String())
}

const soaContent = "ns1.evil.test. hostmaster.evil.test. 1 7200 3600 1209600 3600"

func TestCreateDNSRecordRejectsApexNSAndSOA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	before := f.zoneRecords(t)

	for _, owner := range f.apexOwners() {
		for _, tc := range []struct{ recType, content string }{
			{"NS", "ns9.evil.test."},
			{"ns", "ns9.evil.test."},
			{"SOA", soaContent},
		} {
			body := fmt.Sprintf(`{"type":%q,"name":%q,"content":%q,"ttl":3600}`, tc.recType, owner, tc.content)
			requireApexManaged(t, f.do(t, "POST", "/dns/records", body))
		}
	}
	// SOA is panel-managed at any owner.
	requireApexManaged(t, f.do(t, "POST", "/dns/records",
		fmt.Sprintf(`{"type":"SOA","name":"www","content":%q}`, soaContent)))
	require.Equal(t, before, f.zoneRecords(t))

	// Subdomain delegation stays with the tenant.
	f.createRecord(t, "NS", "shop", "ns1.shop-host.test.")
	require.Contains(t, f.zoneRecords(t), "NS shop ns1.shop-host.test.")
}

func TestUpdateDNSRecordRejectsApexNSAndSOA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	apexA := f.createRecord(t, "A", "@", "192.0.2.1")
	wwwA := f.createRecord(t, "A", "www", "192.0.2.2")
	before := f.zoneRecords(t)

	for _, owner := range f.apexOwners() {
		requireApexManaged(t, f.do(t, "PUT", "/dns/records/"+apexA,
			fmt.Sprintf(`{"type":"NS","name":%q,"content":"ns9.evil.test."}`, owner)))
		requireApexManaged(t, f.do(t, "PUT", "/dns/records/"+wwwA,
			fmt.Sprintf(`{"type":"SOA","name":%q,"content":%q}`, owner, soaContent)))
	}
	// A non-apex record cannot become an apex NS.
	requireApexManaged(t, f.do(t, "PUT", "/dns/records/"+wwwA,
		`{"type":"NS","name":"@","content":"ns9.evil.test."}`))

	var apexNS *models.DnsRecord
	recs, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	for i := range recs {
		if recs[i].Type == "NS" && recs[i].Name == "@" {
			apexNS = &recs[i]
		}
	}
	require.NotNil(t, apexNS)
	// An apex NS can neither be moved away nor edited in place.
	requireApexManaged(t, f.do(t, "PUT", "/dns/records/"+apexNS.ID.String(),
		`{"type":"NS","name":"shop","content":"ns1.shop-host.test."}`))
	requireApexManaged(t, f.do(t, "PUT", "/dns/records/"+apexNS.ID.String(),
		`{"ttl":60}`))
	soa := f.insertRecord(t, "SOA", "@", soaContent)
	requireApexManaged(t, f.do(t, "PUT", "/dns/records/"+soa.ID.String(), `{"type":"TXT","content":"x"}`))
	require.Equal(t, sortedCopy(append(before, "SOA @ "+soaContent)), f.zoneRecords(t))

	// Other records at the apex stay editable.
	requireStatus(t, f.do(t, "PUT", "/dns/records/"+apexA, `{"type":"A","name":"@","content":"192.0.2.9"}`), http.StatusOK)
	require.Contains(t, f.zoneRecords(t), "A @ 192.0.2.9")
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestDeleteDNSRecordRejectsApexNSAndSOA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)

	for i, owner := range f.apexOwners() {
		ns := f.insertRecord(t, "NS", owner, fmt.Sprintf("ns-del-%d.evil.test.", i))
		requireApexManaged(t, f.do(t, "DELETE", "/dns/records/"+ns.ID.String(), ""))
		got, err := f.records.FindByID(t.Context(), ns.ID)
		require.NoError(t, err)
		require.NotNil(t, got, "apex NS %q must survive the delete", owner)
	}
	soa := f.insertRecord(t, "SOA", "@", soaContent)
	requireApexManaged(t, f.do(t, "DELETE", "/dns/records/"+soa.ID.String(), ""))

	shopNS := f.createRecord(t, "NS", "shop", "ns1.shop-host.test.")
	requireStatus(t, f.do(t, "DELETE", "/dns/records/"+shopNS, ""), http.StatusNoContent)
	apexA := f.createRecord(t, "A", "@", "192.0.2.1")
	requireStatus(t, f.do(t, "DELETE", "/dns/records/"+apexA, ""), http.StatusNoContent)
}

func TestImportDNSZoneKeepsApexNSAndDropsSOA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	f.createRecord(t, "A", "old", "192.0.2.50")

	bind := strings.Join([]string{
		"$ORIGIN " + f.domainName + ".",
		"@ 3600 IN SOA " + soaContent,
		"@ 3600 IN NS ns1.evil.test.",
		strings.ToUpper(f.domainName) + ". 3600 IN NS ns2.evil.test.",
		"@ 3600 IN A 192.0.2.10",
		"www 3600 IN A 192.0.2.11",
		"shop 3600 IN NS ns1.shop-host.test.",
	}, "\n")
	body, err := json.Marshal(map[string]string{"bind_data": bind})
	require.NoError(t, err)
	rec := f.do(t, "POST", "/dns/import", string(body))
	requireStatus(t, rec, http.StatusOK)

	var resp struct {
		Data struct {
			Imported int `json:"imported"`
			Skipped  []struct {
				Type   string `json:"type"`
				Name   string `json:"name"`
				Reason string `json:"reason"`
			} `json:"skipped"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 3, resp.Data.Imported)
	require.Len(t, resp.Data.Skipped, 3)
	for _, s := range resp.Data.Skipped {
		require.Equal(t, "apex NS/SOA managed by the panel", s.Reason)
	}
	require.Equal(t, "SOA", resp.Data.Skipped[0].Type)

	// The domain's CAA setting is on, so the panel's rows follow the import.
	require.Equal(t, []string{
		"A @ 192.0.2.10",
		"A www 192.0.2.11",
		"CAA @ 0 issue \"letsencrypt.org\"",
		"CAA @ 0 issue \"sectigo.com\"",
		"NS @ ns1.fleet.test.",
		"NS @ ns2.fleet.test.",
		"NS shop ns1.shop-host.test.",
	}, f.zoneRecords(t))
}

// A multi-line SOA leaves continuation lines that parse as records of
// junk types. Those, and any other type the panel does not serve, are
// reported as skipped instead of stored or failing the import.
func TestImportDNSZoneSkipsUnsupportedTypes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)

	bind := strings.Join([]string{
		"@ 3600 IN SOA (",
		"    ns1.evil.test. hostmaster.evil.test. (",
		"    3600 7200 1209600 300 )",
		"@ 3600 IN CAA 0 issue \"letsencrypt.org\"",
		"@ 3600 IN HINFO \"PC\" \"Linux\"",
		"www 3600 IN A 192.0.2.11",
	}, "\n")
	body, err := json.Marshal(map[string]string{"bind_data": bind})
	require.NoError(t, err)
	rec := f.do(t, "POST", "/dns/import", string(body))
	requireStatus(t, rec, http.StatusOK)

	var resp struct {
		Data struct {
			Imported int `json:"imported"`
			Skipped  []struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			} `json:"skipped"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 2, resp.Data.Imported)
	skipped := map[string]string{}
	for _, s := range resp.Data.Skipped {
		skipped[s.Type] = s.Reason
	}
	require.Equal(t, map[string]string{
		"SOA":                   "apex NS/SOA managed by the panel",
		"HOSTMASTER.EVIL.TEST.": "unsupported record type",
		"1209600":               "unsupported record type",
		"HINFO":                 "unsupported record type",
	}, skipped)

	require.Equal(t, []string{
		"A www 192.0.2.11",
		"CAA @ 0 issue \"letsencrypt.org\"",
		"NS @ ns1.fleet.test.",
		"NS @ ns2.fleet.test.",
	}, f.zoneRecords(t))
}

// The former owner of a removed domain has no DNS page for it, and opening
// one leaves no zone behind.
func TestDNSRecordsRefuseARemovedDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), uuid.MustParse(f.domainID)))

	requireStatus(t, f.do(t, "GET", "/dns/records", ""), http.StatusNotFound)
	requireStatus(t, f.do(t, "POST", "/dns/records", `{"type":"A","name":"www","content":"192.0.2.1"}`), http.StatusNotFound)
	zone, err := repo.NewDnsZoneRepo(f.db).FindByDomainID(t.Context(), uuid.MustParse(f.domainID))
	require.NoError(t, err)
	require.Nil(t, zone)
}
