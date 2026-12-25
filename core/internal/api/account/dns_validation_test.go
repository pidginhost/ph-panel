package account_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func (f *apexDNSFixture) post(t *testing.T, fields map[string]any) (int, []byte, models.DnsRecord) {
	t.Helper()
	body, err := json.Marshal(fields)
	require.NoError(t, err)
	rec := f.do(t, http.MethodPost, "/dns/records", string(body))
	var stored models.DnsRecord
	if rec.Code == http.StatusCreated {
		decodeData(t, rec.Body.Bytes(), &stored)
	}
	return rec.Code, rec.Body.Bytes(), stored
}

// One record the nameserver refuses holds back every later DNS change of the
// domain, so none may be stored.
func TestCreateDNSRecordStoresOnlyWhatTheNameserverTakes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	zone := f.domainName

	for typed, want := range map[string]string{
		"www":                 "www",
		"WWW":                 "www",
		"a." + zone:           "a",
		"b." + zone + ".":     "b",
		"b.c." + zone + ".":   "b.c",
		strings.ToUpper(zone): "@",
		"*.dev":               "*.dev",
		"_sip._tcp":           "_sip._tcp",
		"müller":              "xn--mller-kva",
	} {
		code, body, stored := f.post(t, map[string]any{"type": "A", "name": typed, "content": " 192.0.2.7 "})
		require.Equal(t, http.StatusCreated, code, "%s: %s", typed, body)
		require.Equal(t, want, stored.Name)
		require.Equal(t, "192.0.2.7", stored.Content)
	}

	for _, tt := range []struct {
		code   string
		fields map[string]any
	}{
		{"invalid_record_name", map[string]any{"type": "A", "name": "www.example.net.", "content": "192.0.2.7"}},
		{"invalid_record_name", map[string]any{"type": "A", "name": "a..b", "content": "192.0.2.7"}},
		{"invalid_record_name", map[string]any{"type": "A", "name": "a b", "content": "192.0.2.7"}},
		{"invalid_record_name", map[string]any{"type": "CNAME", "name": "@", "content": "www.example.net"}},
		{"invalid_record_content", map[string]any{"type": "A", "name": "x", "content": "not-an-ip"}},
		{"invalid_record_content", map[string]any{"type": "AAAA", "name": "x", "content": "192.0.2.7"}},
		{"invalid_record_content", map[string]any{"type": "CNAME", "name": "x", "content": "https://example.net/"}},
		{"invalid_record_content", map[string]any{"type": "SRV", "name": "_sip._tcp", "content": "5 70000 sip.example.net", "priority": 1}},
		{"invalid_record_content", map[string]any{"type": "MX", "name": "x", "content": "mail.example.net", "priority": 65536}},
		{"invalid_record_content", map[string]any{"type": "TXT", "name": "x", "content": `"no end`}},
		{"invalid_record_ttl", map[string]any{"type": "A", "name": "x", "content": "192.0.2.7", "ttl": 1 << 31}},
	} {
		code, body, _ := f.post(t, tt.fields)
		require.Equal(t, http.StatusUnprocessableEntity, code, "%v: %s", tt.fields, body)
		requireErrorCode(t, body, tt.code)
	}
}

func TestUpdateDNSRecordChecksOnlyWhatChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	// Rows from before these checks: a name with the zone repeated, which the
	// nameserver serves, and an address with a comment, which it reads.
	old := &models.DnsRecord{ZoneID: f.zone.ID, Type: "A", Name: "www." + f.domainName, Content: "192.0.2.7 ; old host", TTL: 300}
	require.NoError(t, f.records.Create(t.Context(), old))
	update := func(body string) (int, []byte) {
		rec := f.do(t, http.MethodPut, "/dns/records/"+old.ID.String(), body)
		return rec.Code, rec.Body.Bytes()
	}

	same, err := json.Marshal(map[string]any{"type": "A", "name": old.Name, "content": old.Content, "ttl": 600})
	require.NoError(t, err)
	code, body := update(string(same))
	require.Equal(t, http.StatusOK, code, string(body))
	stored, err := f.records.FindByID(t.Context(), old.ID)
	require.NoError(t, err)
	require.Equal(t, 600, stored.TTL)
	require.Equal(t, old.Name, stored.Name)
	require.Equal(t, old.Content, stored.Content)

	for body, want := range map[string]string{
		`{"content":"not-an-ip"}`:     "invalid_record_content",
		`{"type":"AAAA"}`:             "invalid_record_content",
		`{"name":"www.example.net."}`: "invalid_record_name",
		`{"ttl":4294967296}`:          "invalid_record_ttl",
	} {
		code, got := update(body)
		require.Equal(t, http.StatusUnprocessableEntity, code, "%s: %s", body, got)
		requireErrorCode(t, got, want)
	}

	code, body = update(`{"name":"www.` + f.domainName + `."}`)
	require.Equal(t, http.StatusOK, code, string(body))
	stored, err = f.records.FindByID(t.Context(), old.ID)
	require.NoError(t, err)
	require.Equal(t, "www", stored.Name)
}

type dnsImportResult struct {
	Imported int `json:"imported"`
	Skipped  []struct {
		Type   string `json:"type"`
		Name   string `json:"name"`
		Reason string `json:"reason"`
	} `json:"skipped"`
}

func (f *apexDNSFixture) importZone(t *testing.T, bind string) dnsImportResult {
	t.Helper()
	body, err := json.Marshal(map[string]string{"bind_data": bind})
	require.NoError(t, err)
	rec := f.do(t, http.MethodPost, "/dns/import", string(body))
	requireStatus(t, rec, http.StatusOK)
	var result dnsImportResult
	decodeData(t, rec.Body.Bytes(), &result)
	return result
}

func TestImportDNSZoneReadsZoneFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	zone := f.domainName
	result := f.importZone(t, strings.Join([]string{
		"$TTL 2h",
		"@ IN SOA ns1.example.net. hostmaster.example.net. ( 2026010101 ; serial",
		"    3600 600 1209600 300 )",
		"www." + zone + ". IN 300 A 192.0.2.2",
		"        IN A 192.0.2.3",
		"\t300 IN TXT \"two words\"",
		"key._domainkey IN TXT ( \"v=DKIM1; p=aaa\"",
		"    \"bbb\" ) ; key",
		"bare IN TXT two strings",
		"null IN MX 0 mail.example.net.",
		"$ORIGIN shop." + zone + ".",
		"cdn IN CNAME edge",
		"@ IN CNAME cdn.example.net.",
		"other.example.org. IN A 192.0.2.9",
		"bad IN A not-an-ip",
		"bad IN MX mail",
	}, "\r\n"))

	var got []string
	for _, line := range f.zoneRecords(t) {
		if !strings.HasPrefix(line, "CAA @") && !strings.HasPrefix(line, "NS @") {
			got = append(got, line)
		}
	}
	require.Equal(t, []string{
		"A www 192.0.2.2",
		"A www 192.0.2.3",
		"CNAME cdn.shop edge.shop." + zone + ".",
		"CNAME shop cdn.example.net.",
		"MX null mail.example.net.",
		`TXT bare "two" "strings"`,
		`TXT key._domainkey "v=DKIM1; p=aaa" "bbb"`,
		`TXT www "two words"`,
	}, got)
	rows, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	ttls := map[string]int{}
	for _, r := range rows {
		ttls[r.Type+" "+r.Content] = r.TTL
	}
	require.Equal(t, 300, ttls["A 192.0.2.2"])
	require.Equal(t, 7200, ttls["A 192.0.2.3"])

	require.Equal(t, 8, result.Imported)
	skipped := map[string]string{}
	for _, s := range result.Skipped {
		skipped[s.Type+" "+s.Name] = s.Reason
	}
	require.Len(t, skipped, 4)
	require.Equal(t, "apex NS/SOA managed by the panel", skipped["SOA @"])
	require.Contains(t, skipped["A other.example.org."], "outside")
	require.Contains(t, skipped["A bad.shop"], "IPv4")
	require.Contains(t, skipped["MX bad.shop"], "priority")
}

func TestDNSZoneExportImportsUnchanged(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	long := strings.Repeat("k", 300)
	for _, r := range []models.DnsRecord{
		{Type: "TXT", Name: "plain", Content: `say "hi" \ é; ok`},
		{Type: "TXT", Name: f.domainName, Content: "relative owner equal to zone"},
		{Type: "CAA", Name: "issuer", Content: `0 issue site\ with\ spaces`},
		{Type: "CAA", Name: "escaped", Content: `0 issue ca\ `},
		{Type: "CAA", Name: "policy", Content: `0 issue "ca.example; note=\"yes\""`},
		{Type: "TXT", Name: "long", Content: "v=DKIM1; p=" + long},
		{Type: "TXT", Name: "parts", Content: `"v=DKIM1; p=aaa" "bbb"`},
		{Type: "MX", Name: "zero", Content: "mail.example.net."},
		{Type: "MX", Name: "null", Content: "0 ."},
		{Type: "MX", Name: "escaped-mail", Content: `mail\ `, Priority: 20},
		{Type: "A", Name: `dot\.`, Content: "192.0.2.19"},
		{Type: "MX", Name: "lists", Content: "mail", Priority: 20},
		{Type: "SRV", Name: "_imap._tcp", Content: "0 0 ."},
		{Type: "SRV", Name: "_sip._tcp", Content: "10 5 443 sip.example.net."},
		{Type: "CNAME", Name: "cdn." + f.domainName, Content: "edge.example.net"},
	} {
		r.ZoneID, r.TTL = f.zone.ID, 600
		require.NoError(t, f.records.Create(t.Context(), &r))
	}
	// What the nameserver gets, which is what must survive.
	published := func() []string {
		rows, err := f.records.ListByZone(t.Context(), f.zone.ID)
		require.NoError(t, err)
		var out []string
		for _, r := range service.DnsRecordsToProto(rows) {
			data := r.Data
			if r.Type == "TXT" {
				data, err = service.CanonicalTXT(data)
				require.NoError(t, err)
			}
			out = append(out, strings.Join([]string{r.Name, r.Type, data}, " "))
		}
		return out
	}
	before := published()

	rec := f.do(t, http.MethodGet, "/dns/export", "")
	requireStatus(t, rec, http.StatusOK)
	var export struct {
		BindData string `json:"bind_data"`
	}
	decodeData(t, rec.Body.Bytes(), &export)
	result := f.importZone(t, export.BindData)
	for _, s := range result.Skipped {
		require.Equal(t, "NS", s.Type, "%+v", s)
	}
	require.ElementsMatch(t, before, published())
}

func TestDNSRecordEditPreservesUntouchedFields(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	for _, tc := range []struct{ typ, name, value, edit string }{
		{"CNAME", "alias", "edge.shop", `{"ttl":600,"content":"edge.shop"}`},
		{"CAA", "issuer", "0 issue ca.example; old", `{"ttl":600}`},
		{"CNAME", "rename", "target ; old", `{"name":"elsewhere"}`},
		{"MX", "legacy", "mail ; old", `{"priority":20}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := f.insertRecord(t, tc.typ, tc.name, tc.value)
			old.Comment = "original"
			require.NoError(t, f.records.Update(t.Context(), old))
			rec := f.do(t, http.MethodPut, "/dns/records/"+old.ID.String(), tc.edit)
			requireStatus(t, rec, http.StatusOK)
			stored, err := f.records.FindByID(t.Context(), old.ID)
			require.NoError(t, err)
			require.Equal(t, tc.value, stored.Content)
			require.Equal(t, old.Comment, stored.Comment)
			switch tc.name {
			case "rename":
				require.Equal(t, "elsewhere", stored.Name)
			case "legacy":
				require.Equal(t, 20, stored.Priority)
			default:
				require.Equal(t, 600, stored.TTL)
			}
		})
	}
}

func TestDNSUpdateInlinePriority(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	for _, tc := range []struct{ typ, data, want string }{
		{"MX", "30 mail", "mail"},
		{"MX", "30 bad..target", "bad..target"},
		{"SRV", "30 5 443 edge", "5 443 edge"},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			old := f.insertRecord(t, tc.typ, "inline", tc.data)
			path := "/dns/records/" + old.ID.String()
			requireStatus(t, f.do(t, http.MethodPut, path, `{"priority":65536}`), http.StatusUnprocessableEntity)
			requireStatus(t, f.do(t, http.MethodPut, path, `{"priority":0}`), http.StatusOK)
			stored, err := f.records.FindByID(t.Context(), old.ID)
			require.NoError(t, err)
			require.Zero(t, stored.Priority)
			require.Equal(t, tc.want, stored.Content)
		})
	}
}

func TestDNSNormalizedApexCannotBecomeTenantNS(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newApexDNSFixture(t)
	name := "@." + f.domainName + "."
	code, _, _ := f.post(t, map[string]any{"name": name, "type": "NS", "content": "ns.example.net."})
	require.Equal(t, http.StatusUnprocessableEntity, code)
	old := f.insertRecord(t, "NS", "shop", "ns.example.net.")
	requireStatus(t, f.do(t, http.MethodPut, "/dns/records/"+old.ID.String(), `{"name":"`+name+`"}`), http.StatusUnprocessableEntity)
}
