package account_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// caaFixture is the apex DNS fixture with a dispatcher that counts the
// zone pushes a request triggers.
type caaFixture struct {
	*apexDNSFixture
	mux        *chi.Mux
	dispatcher *service.EventDispatcher
	mu         sync.Mutex
	pushes     int
}

func newCAAFixture(t *testing.T) *caaFixture {
	t.Helper()
	events := service.NewEventDispatcher()
	router, db, userID, accountID := setupAccountRouterWithEvents(t, events)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test")
	f := &caaFixture{mux: router, dispatcher: events, apexDNSFixture: &apexDNSFixture{
		router:   router,
		db:       db,
		token:    accountToken(t, userID),
		domainID: mainDomainID(t, db, accountID),
		records:  repo.NewDnsRecordRepo(db),
	}}
	events.On(service.EventDomainDnsChanged, func(_ context.Context, e service.Event) {
		if e.Domain != nil && e.Domain.ID.String() == f.domainID {
			f.mu.Lock()
			f.pushes++
			f.mu.Unlock()
		}
	})
	// Listing the records creates the zone, as the DNS tab does.
	requireStatus(t, f.do(t, "GET", "/dns/records", ""), http.StatusOK)
	zone, err := repo.NewDnsZoneRepo(db).FindByDomainID(t.Context(), uuid.MustParse(f.domainID))
	require.NoError(t, err)
	require.NotNil(t, zone)
	f.zone = zone
	return f
}

func (f *caaFixture) pushCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pushes
}

// caa returns the zone's CAA rows as "panel|tenant content".
func (f *caaFixture) caa(t *testing.T) (panel, tenant []string) {
	t.Helper()
	recs, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	for _, r := range recs {
		if r.Type != "CAA" {
			continue
		}
		if r.Managed {
			panel = append(panel, r.Name+" "+r.Content)
		} else {
			tenant = append(tenant, r.Name+" "+r.Content)
		}
	}
	return panel, tenant
}

func (f *caaFixture) setCAA(t *testing.T, enabled bool) models.Domain {
	t.Helper()
	body := `{"enabled":false}`
	if enabled {
		body = `{"enabled":true}`
	}
	rec := f.do(t, "PATCH", "/caa", body)
	requireStatus(t, rec, http.StatusOK)
	var resp struct {
		Data models.Domain `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.Data
}

var panelCAARows = []string{`@ 0 issue "letsencrypt.org"`, `@ 0 issue "sectigo.com"`}

func TestSetDomainCAA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)

	requireStatus(t, f.do(t, "PATCH", "/caa", `{}`), http.StatusBadRequest)
	requireStatus(t, f.do(t, "PATCH", "/caa", `not json`), http.StatusBadRequest)

	// Each audit write runs independently. Wait for it before issuing the
	// next toggle so a delayed write cannot stand in for a later change.
	requireAudit := func(count int, value string) {
		t.Helper()
		require.Eventually(t, func() bool {
			var total int
			var audited string
			err := f.db.QueryRowContext(t.Context(),
				`SELECT count(*) OVER (), details->>'caa_enabled' FROM audit_logs
				 WHERE resource_id=$1 AND resource_type='domain' AND details->>'field'='caa_enabled'
				 ORDER BY created_at DESC LIMIT 1`, f.domainID).Scan(&total, &audited)
			return err == nil && total == count && audited == value
		}, 5*time.Second, 20*time.Millisecond, "audit entry %d should record %s", count, value)
	}

	got := f.setCAA(t, false)
	assert.False(t, got.CAAEnabled)
	panel, _ := f.caa(t)
	assert.Empty(t, panel)
	requireAudit(1, "false")

	pushes := f.pushCount()
	got = f.setCAA(t, true)
	assert.True(t, got.CAAEnabled)
	panel, _ = f.caa(t)
	assert.Subset(t, panel, panelCAARows)
	assert.Equal(t, pushes+1, f.pushCount(), "turning it on pushes the zone")
	requireAudit(2, "true")

	got = f.setCAA(t, false)
	assert.False(t, got.CAAEnabled)
	panel, _ = f.caa(t)
	assert.Empty(t, panel, "turning it off removes the rows")
	assert.Equal(t, pushes+2, f.pushCount(), "turning it off pushes the zone")
	requireAudit(3, "false")
}

func TestSetDomainCAARefusesForeignDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)
	_, _, otherUser, _ := setupAccountRouter(t)
	other := accountToken(t, otherUser)

	rec := doJSON(t, f.mux, other, "PATCH", "/domains/"+f.domainID+"/caa", `{"enabled":false}`)
	requireStatus(t, rec, http.StatusNotFound)
	requireStatus(t, doJSON(t, f.mux, f.token, "PATCH", "/domains/"+uuid.NewString()+"/caa", `{"enabled":false}`), http.StatusNotFound)

	var enabled bool
	require.NoError(t, f.db.QueryRowContext(t.Context(), `SELECT caa_enabled FROM domains WHERE id=$1`, f.domainID).Scan(&enabled))
	assert.True(t, enabled)
}

// The DNS tab refuses CAA data the node would refuse, instead of letting
// it fail the domain's whole DNS sync.
func TestDNSRecordRefusesInvalidCAA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)

	rec := f.do(t, "POST", "/dns/records", `{"type":"caa","name":"@","content":"0 issue letsencrypt.org; accounturi=x","ttl":3600}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	var body struct {
		Error  string `json:"error"`
		Detail string `json:"detail"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, "invalid_caa_record", body.Error)
	assert.Contains(t, body.Detail, `unquoted ';'`)
	_, tenant := f.caa(t)
	assert.Empty(t, tenant)

	id := f.createRecord(t, "CAA", "shop", `0 issue "letsencrypt.org"`)
	rec = f.do(t, "PUT", "/dns/records/"+id, `{"type":"CAA","name":"shop","content":"256 issue \"x\"","ttl":3600}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	rec = f.do(t, "PUT", "/dns/records/"+id, `{"content":"0 issue (x)"}`)
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, "an edit of the content alone is checked too")
	_, tenant = f.caa(t)
	assert.Equal(t, []string{`shop 0 issue "letsencrypt.org"`}, tenant, "a refused edit changes nothing")

	requireStatus(t, f.do(t, "PUT", "/dns/records/"+id, `{"content":"0 issuewild \"sectigo.com\""}`), http.StatusOK)
}

// A tenant CAA at the apex replaces the panel's rows. Removing it brings
// them back; removing a panel row leaves the others alone.
func TestTenantApexCAAReplacesPanelRows(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)
	f.setCAA(t, false)
	f.setCAA(t, true)
	panel, _ := f.caa(t)
	require.Subset(t, panel, panelCAARows)

	own := f.createRecord(t, "CAA", "@", `0 issue "digicert.com"`)
	panel, tenant := f.caa(t)
	assert.Empty(t, panel)
	assert.Equal(t, []string{`@ 0 issue "digicert.com"`}, tenant)

	requireStatus(t, f.do(t, "DELETE", "/dns/records/"+own, ""), http.StatusNoContent)
	panel, tenant = f.caa(t)
	assert.Subset(t, panel, panelCAARows)
	assert.Empty(t, tenant)

	recs, err := f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	var le string
	for _, r := range recs {
		if r.Managed && r.Content == `0 issue "letsencrypt.org"` {
			le = r.ID.String()
		}
	}
	require.NotEmpty(t, le)
	requireStatus(t, f.do(t, "DELETE", "/dns/records/"+le, ""), http.StatusNoContent)
	panel, _ = f.caa(t)
	assert.NotContains(t, panel, `@ 0 issue "letsencrypt.org"`, "a deleted panel row stays deleted")
	assert.Contains(t, panel, `@ 0 issue "sectigo.com"`)
	child := f.createRecord(t, "CAA", "shop", `0 issue "ca.example"`)
	requireStatus(t, f.do(t, "DELETE", "/dns/records/"+child, ""), http.StatusNoContent)
	panel, _ = f.caa(t)
	assert.NotContains(t, panel, panelCAARows[0], "editing a child does not restore a deleted issuer")
	f.setCAA(t, false)
	f.setCAA(t, true)
	panel, _ = f.caa(t)
	assert.Subset(t, panel, panelCAARows)

	// Editing a panel row hands it to the tenant, which then owns the apex
	// policy alone.
	var sectigo string
	recs, err = f.records.ListByZone(t.Context(), f.zone.ID)
	require.NoError(t, err)
	for _, r := range recs {
		if r.Managed && r.Content == `0 issue "sectigo.com"` {
			sectigo = r.ID.String()
		}
	}
	requireStatus(t, f.do(t, "PUT", "/dns/records/"+sectigo, `{"type":"CAA","name":"@","content":"0 issue \"sectigo.com\"","ttl":600}`), http.StatusOK)
	panel, tenant = f.caa(t)
	assert.Empty(t, panel)
	assert.Equal(t, []string{`@ 0 issue "sectigo.com"`}, tenant)
}

// A zone import skips CAA records the node would refuse and imports the rest.
func TestImportDNSZoneSkipsInvalidCAA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)
	bind := "shop 3600 IN CAA 0 issue \"letsencrypt.org\"\nblog 3600 IN CAA 0 issue letsencrypt.org; note\n"
	body, err := json.Marshal(map[string]string{"bind_data": bind})
	require.NoError(t, err)
	rec := f.do(t, "POST", "/dns/import", string(body))
	requireStatus(t, rec, http.StatusOK)
	var resp struct {
		Data struct {
			Imported int `json:"imported"`
			Skipped  []struct {
				Name   string `json:"name"`
				Reason string `json:"reason"`
			} `json:"skipped"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, 1, resp.Data.Imported)
	require.Len(t, resp.Data.Skipped, 1)
	assert.Equal(t, "blog", resp.Data.Skipped[0].Name)
	assert.Contains(t, resp.Data.Skipped[0].Reason, "invalid CAA record")
	_, tenant := f.caa(t)
	assert.Equal(t, []string{`shop 0 issue "letsencrypt.org"`}, tenant)
}

// An import replaces the records but not the setting: the panel's rows come
// back unless the imported zone has its own apex CAA.
func TestImportDNSZoneKeepsCAASetting(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)
	f.setCAA(t, false)
	f.setCAA(t, true)

	importZone := func(bind string) {
		body, err := json.Marshal(map[string]string{"bind_data": bind})
		require.NoError(t, err)
		requireStatus(t, f.do(t, "POST", "/dns/import", string(body)), http.StatusOK)
	}
	importZone("www 3600 IN A 192.0.2.10\n")
	panel, tenant := f.caa(t)
	assert.Subset(t, panel, panelCAARows)
	assert.Empty(t, tenant)

	importZone("@ 3600 IN CAA 0 issue \"digicert.com\"\n")
	panel, tenant = f.caa(t)
	assert.Empty(t, panel)
	assert.Equal(t, []string{`@ 0 issue "digicert.com"`}, tenant)

	f.setCAA(t, false)
	importZone("www 3600 IN A 192.0.2.10\n")
	panel, _ = f.caa(t)
	assert.Empty(t, panel, "an import does not turn the setting back on")
}

func TestLazyZoneCAA(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)
	panel, _ := f.caa(t)
	require.Subset(t, panel, panelCAARows)
	pending, err := repo.NewDnsZoneRepo(f.db).PendingCAA(t.Context(), service.CAAIssuersKey, true)
	require.NoError(t, err)
	assert.Contains(t, pending, f.zone.ID, "a worker can still publish the zone after the HTTP process exits")
	f.createRecord(t, "CAA", "@", `0 issue "letsencrypt.org"`)
	panel, tenant := f.caa(t)
	assert.Empty(t, panel)
	assert.Equal(t, []string{panelCAARows[0]}, tenant)
}

func TestImportCAAPreservesValue(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)
	data := "0 issue \"ca.example  ; account=one\ttwo\""
	body, err := json.Marshal(map[string]string{"bind_data": "@ 300 IN CAA " + data + " ; comment\n"})
	require.NoError(t, err)
	requireStatus(t, f.do(t, "POST", "/dns/import", string(body)), http.StatusOK)
	panel, tenant := f.caa(t)
	assert.Empty(t, panel)
	assert.Equal(t, []string{"@ " + data}, tenant)
}

func TestSetDomainCAARollsBackOnSerialFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newCAAFixture(t)
	_, err := f.db.Exec("UPDATE dns_zones SET serial=9223372036854775807 WHERE id=$1", f.zone.ID)
	require.NoError(t, err)
	before := f.pushCount()
	requireStatus(t, f.do(t, "PATCH", "/caa", `{"enabled":false}`), http.StatusInternalServerError)
	var enabled bool
	require.NoError(t, f.db.QueryRow("SELECT caa_enabled FROM domains WHERE id=$1", f.domainID).Scan(&enabled))
	assert.True(t, enabled)
	panel, _ := f.caa(t)
	assert.Subset(t, panel, panelCAARows)
	assert.Equal(t, before, f.pushCount())
}
