package admin_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api"
	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

type staticZoneAPI struct {
	db        *sql.DB
	router    *chi.Mux
	audit     *service.AuditLogger
	token     string
	web, ns2  *models.Node
	ownerID   uuid.UUID
	accountID uuid.UUID
	userID    uuid.UUID
	site      *models.Domain
	// pushed are the DNS change events so far.
	pushed []service.Event
}

// newStaticZoneAPI serves a static site named www too, on the node that is
// also ns1; ns2 is a DNS-only node.
func newStaticZoneAPI(t *testing.T) *staticZoneAPI {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, events, audit := setupTestRouterFull(t)
	f := &staticZoneAPI{db: db, router: router, audit: audit, token: ownerToken(t, ownerID), ownerID: ownerID, userID: uuid.New(), accountID: uuid.New()}
	isolateFleetNameservers(t, db)
	f.web, f.ns2 = createNSNode(t, db, "192.0.2.10", ""), createNSNode(t, db, "192.0.2.20", "2001:db8::20")
	f.exec(t, `UPDATE nodes SET node_type = 'static' WHERE id = $1`, f.web.ID)
	f.exec(t, `UPDATE nodes SET node_type = 'dns_only' WHERE id = $1`, f.ns2.ID)
	f.exec(t, `INSERT INTO users (id, username, email, password_hash, role, status) VALUES ($1, $2, $2, 'x', 'account', 'active')`, f.userID, f.userID.String())
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, f.userID) })
	name := "phost-" + uuid.NewString()[:8] + ".example"
	f.exec(t, `INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, status, kind, runtime_name, runtime_version)
		VALUES ($1, $2, $3, $4, $5, 'active', 'static', 'static', '')`, f.accountID, f.userID, ownerID, f.web.ID, name)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, f.accountID) })
	f.site = f.addSite(t, name)
	f.addAlias(t, "www."+name)
	f.exec(t, `INSERT INTO system_settings (key, value) VALUES ($1, $2)`, service.FleetNameserversKey, fmt.Sprintf(
		`{"version":1,"revision":1,"entries":[{"name":"ns1.%[1]s","node_id":"%[2]s"},{"name":"ns2.%[1]s","node_id":"%[3]s"}]}`,
		name, f.web.ID, f.ns2.ID))
	events.On(service.EventDomainDnsChanged, func(_ context.Context, e service.Event) { f.pushed = append(f.pushed, e) })
	return f
}

func (f *staticZoneAPI) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.db.Exec(query, args...)
	require.NoError(t, err)
}

// bindFleet makes the named ones, ns1 or ns2, the fleet nameservers.
func (f *staticZoneAPI) bindFleet(t *testing.T, names ...string) {
	t.Helper()
	nodes := map[string]uuid.UUID{"ns1": f.web.ID, "ns2": f.ns2.ID}
	entries := []service.FleetNameserver{}
	for _, name := range names {
		entries = append(entries, service.FleetNameserver{Name: name + "." + f.site.Name, NodeID: nodes[name]})
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "revision": 1, "entries": entries})
	require.NoError(t, err)
	f.exec(t, `UPDATE system_settings SET value = $2 WHERE key = $1`, service.FleetNameserversKey, string(raw))
}

func (f *staticZoneAPI) addSite(t *testing.T, name string) *models.Domain {
	t.Helper()
	d := &models.Domain{AccountID: f.accountID, Name: name, Type: models.DomainTypeAddon, Status: models.DomainStatusActive}
	require.NoError(t, service.NewLimitChecker(f.db).AddDomain(t.Context(), d))
	return d
}

func (f *staticZoneAPI) addAlias(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, staticsite.NewService(f.db, nil, nil, nil, nil, time.Minute).AddName(t.Context(), f.site, name))
}

func (f *staticZoneAPI) enable(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	return nodeTypeRequest(t, f.router, f.token, http.MethodPost, "/domains/"+id+"/dns/enable", "")
}

func (f *staticZoneAPI) records(t *testing.T) []string {
	t.Helper()
	rows, err := f.db.Query(`SELECT r.name || ' ' || r.type || ' ' || r.content FROM dns_records r
		JOIN dns_zones z ON z.id = r.zone_id WHERE z.domain_id = $1`, f.site.ID)
	require.NoError(t, err)
	defer rows.Close() //nolint:errcheck
	var out []string
	for rows.Next() {
		var rec string
		require.NoError(t, rows.Scan(&rec))
		out = append(out, rec)
	}
	require.NoError(t, rows.Err())
	slices.Sort(out)
	return out
}

func (f *staticZoneAPI) wantRecords(caa bool) []string {
	want := []string{
		"@ NS ns1." + f.site.Name + ".", "@ NS ns2." + f.site.Name + ".",
		"@ A 192.0.2.10", "www A 192.0.2.10", "ns1 A 192.0.2.10", "ns2 A 192.0.2.20", "ns2 AAAA 2001:db8::20",
	}
	if caa {
		want = append(want, `@ CAA 0 issue "letsencrypt.org"`, `@ CAA 0 issue "sectigo.com"`)
	}
	slices.Sort(want)
	return want
}

func (f *staticZoneAPI) audits(t *testing.T) int {
	t.Helper()
	f.audit.Flush()
	var n int
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM audit_logs a JOIN dns_zones z ON a.resource_id = z.id::text
		WHERE a.resource_type = 'dns_zone' AND a.action = 'create' AND z.domain_id = $1`, f.site.ID).Scan(&n))
	return n
}

// The page offers DNS by these two fields, with and without a zone.
func TestAdminDomainDNSNamesKindAndType(t *testing.T) {
	f := newStaticZoneAPI(t)
	hosting, domain := uuid.New(), models.Domain{Name: "hosting-" + uuid.NewString()[:8] + ".example", Type: models.DomainTypeMain, Status: models.DomainStatusActive}
	user := uuid.New()
	f.exec(t, `INSERT INTO users (id, username, email, password_hash, role, status) VALUES ($1, $2, $2, 'x', 'account', 'active')`, user, user.String())
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM users WHERE id = $1`, user) })
	f.exec(t, `INSERT INTO accounts (id, user_id, reseller_id, main_domain, status) VALUES ($1, $2, $3, $4, 'active')`, hosting, user, f.ownerID, domain.Name)
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM accounts WHERE id = $1`, hosting) })
	domain.AccountID = hosting
	domains := repo.NewDomainRepo(f.db)
	require.NoError(t, domains.Create(t.Context(), &domain))
	alias, err := domains.FindByName(t.Context(), "www."+f.site.Name)
	require.NoError(t, err)

	for id, want := range map[uuid.UUID][2]string{
		f.site.ID: {models.KindStatic, models.DomainTypeAddon},
		alias.ID:  {models.KindStatic, models.DomainTypeParked},
		domain.ID: {models.KindHosting, models.DomainTypeMain},
	} {
		rec := nodeTypeRequest(t, f.router, f.token, http.MethodGet, "/domains/"+id.String()+"/dns", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		data := zoneData(t, rec)
		require.Contains(t, data, "zone")
		assert.Nil(t, data["zone"])
		assert.EqualValues(t, 0, data["record_count"])
		assert.Equal(t, want, [2]string{fmt.Sprint(data["account_kind"]), fmt.Sprint(data["domain_type"])})
	}

	data := zoneData(t, f.enable(t, f.site.ID.String()))
	assert.Equal(t, models.KindStatic, data["account_kind"])
	assert.Equal(t, models.DomainTypeAddon, data["domain_type"])
}

func zoneData(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body), rec.Body.String())
	return body.Data
}

func TestAdminEnableStaticZone(t *testing.T) {
	f := newStaticZoneAPI(t)
	path := "/domains/" + f.site.ID.String() + "/dns"

	rec := f.enable(t, f.site.ID.String())
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, f.wantRecords(true), f.records(t))
	require.Len(t, f.pushed, 1)
	assert.Equal(t, f.site.ID, f.pushed[0].Domain.ID)
	assert.Equal(t, f.accountID, f.pushed[0].AccountID)
	assert.False(t, f.pushed[0].Replay)
	assert.Equal(t, 1, f.audits(t))
	first := zoneData(t, rec)
	assert.NotNil(t, first["zone"])
	assert.Equal(t, zoneData(t, nodeTypeRequest(t, f.router, f.token, http.MethodGet, path, "")), first, "answers like GET")

	rec = f.enable(t, f.site.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, first, zoneData(t, rec), "neither records nor serial change")
	assert.Equal(t, f.wantRecords(true), f.records(t))
	require.Len(t, f.pushed, 2, "a repeated request sends the zone again")
	assert.True(t, f.pushed[1].Replay, "webhooks hear only of changes")
	assert.Equal(t, 1, f.audits(t))
}

// A failed CAA step keeps the zone and publishes it, as for a hosting
// domain; the same request made again adds the missing records.
func TestAdminEnableStaticZoneRepeatAddsCAA(t *testing.T) {
	f := newStaticZoneAPI(t)
	f.exec(t, `INSERT INTO system_settings (key, value) VALUES ($1, 'not json')
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, service.CAAIssuersKey)
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM system_settings WHERE key = $1`, service.CAAIssuersKey) })

	rec := f.enable(t, f.site.ID.String())
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Equal(t, f.wantRecords(false), f.records(t))
	require.Len(t, f.pushed, 1)

	f.exec(t, `DELETE FROM system_settings WHERE key = $1`, service.CAAIssuersKey)
	rec = f.enable(t, f.site.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, f.wantRecords(true), f.records(t))
	require.Len(t, f.pushed, 2)
	assert.False(t, f.pushed[1].Replay)
}

// The nameserver that joined the fleet after the zone gets its address, and
// the change is published and audited as one.
func TestAdminEnableStaticZoneAddsNameserver(t *testing.T) {
	f := newStaticZoneAPI(t)
	f.bindFleet(t, "ns2")
	require.Equal(t, http.StatusCreated, f.enable(t, f.site.ID.String()).Code)
	f.bindFleet(t, "ns1", "ns2")

	rec := f.enable(t, f.site.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, f.records(t), "ns1 A 192.0.2.10")
	require.Len(t, f.pushed, 2)
	assert.False(t, f.pushed[1].Replay)
	path := "/domains/" + f.site.ID.String() + "/dns"
	assert.Equal(t, zoneData(t, nodeTypeRequest(t, f.router, f.token, http.MethodGet, path, "")), zoneData(t, rec))

	require.Equal(t, http.StatusOK, f.enable(t, f.site.ID.String()).Code)
	require.Len(t, f.pushed, 3)
	assert.True(t, f.pushed[2].Replay)
	f.audit.Flush()
	var details []string
	rows, err := f.db.Query(`SELECT a.details->>'nameservers' FROM audit_logs a JOIN dns_zones z ON a.resource_id = z.id::text
		WHERE a.resource_type = 'dns_zone' AND a.action = 'update' AND z.domain_id = $1`, f.site.ID)
	require.NoError(t, err)
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		var d string
		require.NoError(t, rows.Scan(&d))
		details = append(details, d)
	}
	require.NoError(t, rows.Err())
	require.Equal(t, []string{"ns1." + f.site.Name}, details)
	assert.Equal(t, 1, f.audits(t))
}

// What the refusal tells the owner to do works: delete the CNAME, then turn
// DNS on again.
func TestAdminEnableStaticZoneNameserverConflict(t *testing.T) {
	f := newStaticZoneAPI(t)
	f.bindFleet(t, "ns2")
	require.Equal(t, http.StatusCreated, f.enable(t, f.site.ID.String()).Code)
	zone, err := repo.NewDnsZoneRepo(f.db).FindByDomainID(t.Context(), f.site.ID)
	require.NoError(t, err)
	cname := models.DnsRecord{ZoneID: zone.ID, Type: "CNAME", Name: "ns1", Content: "elsewhere.example.", TTL: 3600}
	require.NoError(t, repo.NewDnsRecordRepo(f.db).Create(t.Context(), &cname))
	f.bindFleet(t, "ns1", "ns2")
	pushed := len(f.pushed)

	rec := f.enable(t, f.site.ID.String())
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	require.Equal(t, "nameserver_record_conflict", errorCode(t, rec))
	require.Contains(t, rec.Body.String(), "ns1."+f.site.Name)
	require.Len(t, f.pushed, pushed)
	require.NotContains(t, f.records(t), "ns1 A 192.0.2.10")

	tenant := chi.NewRouter()
	tenant.Use(mw.Authenticator([]string{"test-secret"}, repo.NewUserRepo(f.db), nil))
	tenant.Use(mw.AccountScope(f.db))
	account.NewHandler(f.db, config.Load(), f.audit, service.NewEventDispatcher(), nil).Routes(tenant)
	token, err := auth.GenerateAccessToken("test-secret", time.Minute, f.userID, f.userID.String(), f.userID.String(), models.RoleAccount, 0)
	require.NoError(t, err)
	rec = nodeTypeRequest(t, tenant, token, http.MethodDelete, "/domains/"+f.site.ID.String()+"/dns/records/"+cname.ID.String(), "")
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

	rec = f.enable(t, f.site.ID.String())
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, f.records(t), "ns1 A 192.0.2.10")
	require.NotContains(t, f.records(t), "ns1 CNAME elsewhere.example.")
}

func TestAdminEnableStaticZoneRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		code   string
		// prepare returns the domain id to use when it is not the site's.
		prepare func(*testing.T, *staticZoneAPI) string
	}{
		"hosting account": {http.StatusConflict, "not_static_account", func(t *testing.T, f *staticZoneAPI) string {
			user, account, domain := uuid.New(), uuid.New(), uuid.New()
			f.exec(t, `INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $2, 'x', 'account')`, user, user.String())
			t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM users WHERE id = $1`, user) })
			f.exec(t, `INSERT INTO accounts (id, user_id, reseller_id, main_domain, status) VALUES ($1, $2, $2, $3, 'active')`, account, user, account.String()+".example")
			t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM accounts WHERE id = $1`, account) })
			f.exec(t, `INSERT INTO domains (id, account_id, name, document_root) VALUES ($1, $2, $3, '/x')`, domain, account, account.String()+".example")
			return domain.String()
		}},
		"alias": {http.StatusConflict, "domain_is_alias", func(t *testing.T, f *staticZoneAPI) string {
			alias, err := repo.NewDomainRepo(f.db).FindActiveByName(t.Context(), "www."+f.site.Name)
			require.NoError(t, err)
			return alias.ID.String()
		}},
		"below a registrable name": {http.StatusConflict, "domain_not_registrable", func(t *testing.T, f *staticZoneAPI) string {
			return f.addSite(t, "shop."+f.site.Name).ID.String()
		}},
		"node without DNS": {http.StatusConflict, "node_dns_disabled", func(t *testing.T, f *staticZoneAPI) string {
			f.exec(t, `UPDATE nodes SET dns_enabled = false WHERE id = $1`, f.web.ID)
			return ""
		}},
		"no fleet nameservers": {http.StatusServiceUnavailable, "dns_setup_required", func(t *testing.T, f *staticZoneAPI) string {
			f.exec(t, `DELETE FROM system_settings WHERE key = $1`, service.FleetNameserversKey)
			return ""
		}},
		"nameserver without an address": {http.StatusServiceUnavailable, "dns_setup_required", func(t *testing.T, f *staticZoneAPI) string {
			f.exec(t, `UPDATE nodes SET ip_address = '', ipv6_address = '' WHERE id = $1`, f.ns2.ID)
			return ""
		}},
		"zone still being removed": {http.StatusConflict, "dns_zone_deletion_pending", func(t *testing.T, f *staticZoneAPI) string {
			f.exec(t, `INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted, primary_delete)
				VALUES ($1, $2, $3, $4, false, false, 'none')`, uuid.New(), f.site.Name, f.ns2.ID, f.accountID)
			t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM dns_cluster_tombstones WHERE zone = $1`, f.site.Name) })
			return ""
		}},
		"removed domain": {http.StatusNotFound, "domain_not_found", func(t *testing.T, f *staticZoneAPI) string {
			f.exec(t, `UPDATE domains SET status = 'deleted' WHERE id = $1`, f.site.ID)
			return ""
		}},
		"unknown domain": {http.StatusNotFound, "domain_not_found", func(*testing.T, *staticZoneAPI) string { return uuid.NewString() }},
		"bad id":         {http.StatusBadRequest, "invalid_domain_id", func(*testing.T, *staticZoneAPI) string { return "x" }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStaticZoneAPI(t)
			id := tc.prepare(t, f)
			if id == "" {
				id = f.site.ID.String()
			}
			rec := f.enable(t, id)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Equal(t, tc.code, errorCode(t, rec))
			require.Empty(t, f.pushed)
			require.Zero(t, f.audits(t))
		})
	}
}

// The panel's own router, since the role check sits on the mount.
func TestEnableStaticZoneIsForOwners(t *testing.T) {
	f := newStaticZoneAPI(t)
	cfg := config.Load()
	cfg.HeartbeatStaleAfter = time.Minute
	shutdown := api.NewShutdownHooks()
	router := api.NewRouter(api.Deps{DB: f.db, Config: cfg, OnShutdown: shutdown})
	t.Cleanup(shutdown.Run)
	reseller := uuid.New()
	f.exec(t, `INSERT INTO users (id, username, email, password_hash, role, status) VALUES ($1, $2, $2, 'x', 'reseller', 'active')`, reseller, reseller.String())
	t.Cleanup(func() { _, _ = f.db.Exec(`DELETE FROM users WHERE id = $1`, reseller) })

	for role, user := range map[string]uuid.UUID{models.RoleAccount: f.userID, models.RoleReseller: reseller} {
		token, err := auth.GenerateAccessToken(cfg.JWTSecret, time.Minute, user, user.String(), user.String(), role, 0)
		require.NoError(t, err)
		rec := doJSON(t, router, http.MethodPost, "/api/admin/domains/"+f.site.ID.String()+"/dns/enable", token, nil)
		require.Equal(t, http.StatusForbidden, rec.Code, "%s: %s", role, rec.Body.String())
		require.Equal(t, "forbidden", errorCode(t, rec))
	}
	require.Empty(t, f.records(t))

	token, err := auth.GenerateAccessToken(cfg.JWTSecret, time.Minute, f.ownerID, "owner@example.test", "owner", models.RoleOwner, 0)
	require.NoError(t, err)
	rec := doJSON(t, router, http.MethodPost, "/api/admin/domains/"+f.site.ID.String()+"/dns/enable", token, nil)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
}
