package account_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// staticDNSFixture is a static account with one site, on a node that also
// serves DNS, behind the account router.
type staticDNSFixture struct {
	db      *sql.DB
	router  *chi.Mux
	handler *account.Handler
	token   string
	site    models.Domain
	agent   *staticSiteAgent
	checker *pointedChecker
}

func newStaticDNSFixture(t *testing.T) *staticDNSFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := t.Context()
	_, db, _, _ := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	marker := "s" + uuid.NewString()[:8]
	node := &models.Node{Name: marker, Hostname: marker + ".node.test", IPAddress: "192.0.2.10", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0", NodeType: "static", MaxAccounts: 1, DNSEnabled: true}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, node))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(ctx, &models.NodeHealth{
		NodeID: node.ID, ReceivedAt: time.Now(), Capabilities: []string{"static_sites_v1", "node_profile_static_v1", "dns_cluster_v1"},
	}))
	plan := &models.Plan{Name: marker, Kind: "static", MaxDomains: 2}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, plan))
	owner, err := repo.NewUserRepo(db).FindByUsername(ctx, "test-acc-owner")
	require.NoError(t, err)
	acct, user, err := service.NewAccountService(db, nil, nil).CreateAccount(ctx, service.CreateAccountInput{
		Username: marker, Email: marker + "@example.test", Password: "testpass", MainDomain: marker + ".test",
		PlanID: &plan.ID, NodeID: &node.ID, ResellerID: owner.ID,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		// A node with DNS left behind would join the fleet of other tests.
		for _, del := range []struct {
			query string
			id    uuid.UUID
		}{
			{`DELETE FROM accounts WHERE id = $1`, acct.ID}, {`DELETE FROM users WHERE id = $1`, user.ID},
			{`DELETE FROM nodes WHERE id = $1`, node.ID}, {`DELETE FROM plans WHERE id = $1`, plan.ID},
		} {
			_, err := db.Exec(del.query, del.id)
			assert.NoError(t, err)
		}
	})
	domains, err := repo.NewDomainRepo(db).ListByAccount(ctx, acct.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)

	f := &staticDNSFixture{db: db, token: accountToken(t, user.ID), site: domains[0],
		agent: newStaticSiteAgent(), checker: &pointedChecker{calls: map[string]int{}}}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	pusher := service.NewApplyChangePusher(db, quiet, nil)
	pusher.WithDialer(startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterProvisioningServiceServer(srv, f.agent) }))
	events := service.NewEventDispatcher()
	hooks := service.NewAgentPushHooks(pusher, db, nil, quiet)
	hooks.WithSpawn(service.InlineSpawn(nil))
	service.RegisterAgentPushHooks(events, hooks)
	delegation := service.NewDelegationService(db, f.checker, nil)
	t.Cleanup(delegation.Close)

	f.router = chi.NewRouter()
	f.router.Use(mw.APITokenAuthenticator(repo.NewAPITokenRepo(db), repo.NewUserRepo(db), []string{testSecret}, nil))
	f.router.Use(mw.RequireRole(models.RoleAccount))
	f.router.Use(mw.AccountScope(db))
	f.handler = account.NewHandler(db, config.Load(), service.NewAuditLogger(db), events, pusher).WithDelegation(delegation)
	f.handler.Routes(f.router)
	return f
}

func (f *staticDNSFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, f.router, f.token, method, "/domains/"+f.site.ID.String()+path, body)
}

func (f *staticDNSFixture) enableDNS(t *testing.T) {
	t.Helper()
	_, _, err := service.NewZoneCreator(f.db).EnableStaticZone(t.Context(), f.site.ID)
	require.NoError(t, err)
}

func (f *staticDNSFixture) zones(t *testing.T) int {
	t.Helper()
	return countRows(t, f.db, `SELECT count(*) FROM dns_zones WHERE domain_id = $1`, f.site.ID)
}

// takePushed returns the records of the one domain push since the last call.
func (f *staticDNSFixture) takePushed(t *testing.T) []string {
	t.Helper()
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	require.Len(t, f.agent.pushedDomains, 1)
	var out []string
	for _, rec := range f.agent.pushedDomains[0].GetDnsRecords() {
		out = append(out, rec.GetName()+" "+rec.GetType()+" "+rec.GetData())
	}
	f.agent.pushedDomains = nil
	return out
}

func requireData(t *testing.T, rec *httptest.ResponseRecorder, into any) {
	t.Helper()
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &struct{ Data any }{into}), rec.Body.String())
}

type dnsRoute struct{ method, path, body string }

func importBody(t *testing.T, file string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"bind_data": file})
	require.NoError(t, err)
	return string(body)
}

func TestStaticAccountDNSRoutesWithoutZone(t *testing.T) {
	f := newStaticDNSFixture(t)
	file := importBody(t, "www."+f.site.Name+". 300 IN A 192.0.2.5")
	record := "/dns/records/" + uuid.NewString()
	for _, route := range []dnsRoute{
		{http.MethodGet, "/dns", ""},
		{http.MethodGet, "/dns/", ""},
		{http.MethodGet, "/dns/records", ""},
		{http.MethodPost, "/dns/records", `{"type":"A","name":"www","content":"192.0.2.5"}`},
		// What the request asks for does not matter without a zone.
		{http.MethodPost, "/dns/records", `{"type":"NS","name":"@","content":"ns1.elsewhere.example"}`},
		{http.MethodPost, "/dns/records", `not json`},
		{http.MethodPut, record, `{"content":"192.0.2.6"}`},
		{http.MethodDelete, record, ""},
		{http.MethodGet, "/dns/export", ""},
		{http.MethodPost, "/dns/import", file},
		{http.MethodPost, "/dns/import", importBody(t, "nothing to import")},
		{http.MethodPost, "/dns/import/preview", file},
		{http.MethodGet, "/delegation", ""},
		{http.MethodPost, "/delegation/check", ""},
	} {
		rec := f.do(t, route.method, route.path, route.body)
		assert.Equal(t, http.StatusNotFound, rec.Code, "%s %s: %s", route.method, route.path, rec.Body.String())
		assert.JSONEq(t, `{"error":"dns_not_enabled"}`, rec.Body.String(), "%s %s", route.method, route.path)
	}
	assert.Zero(t, f.zones(t))
	assert.Zero(t, f.checker.callsFor(f.site.Name), "no DNS check for a site without a zone")
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	assert.Empty(t, f.agent.pushedDomains)
}

func TestStaticAccountDNSRoutesWithZone(t *testing.T) {
	f := newStaticDNSFixture(t)
	f.enableDNS(t)
	var records []models.DnsRecord
	list := func() []string {
		t.Helper()
		rec := f.do(t, http.MethodGet, "/dns/records", "")
		requireStatus(t, rec, http.StatusOK)
		records = nil
		requireData(t, rec, &records)
		var out []string
		for _, r := range records {
			out = append(out, r.Name+" "+r.Type+" "+r.Content)
		}
		return out
	}
	require.Subset(t, list(), []string{"@ A 192.0.2.10", "@ NS ns1.fleet.test.", "@ NS ns2.fleet.test."})
	require.False(t, slices.ContainsFunc(records, func(r models.DnsRecord) bool { return r.Type == "MX" || r.Type == "TXT" }),
		"a static site gets no mail records")

	var zone struct {
		Nameservers []string `json:"nameservers"`
		RecordCount int      `json:"record_count"`
	}
	for _, path := range []string{"/dns", "/dns/"} {
		rec := f.do(t, http.MethodGet, path, "")
		requireStatus(t, rec, http.StatusOK)
		requireData(t, rec, &zone)
		assert.Equal(t, []string{"ns1.fleet.test.", "ns2.fleet.test."}, zone.Nameservers)
		assert.Equal(t, len(records), zone.RecordCount)
	}

	var made models.DnsRecord
	rec := f.do(t, http.MethodPost, "/dns/records", `{"type":"A","name":"shop","content":"192.0.2.5"}`)
	requireStatus(t, rec, http.StatusCreated)
	requireData(t, rec, &made)
	require.Contains(t, f.takePushed(t), "shop A 192.0.2.5")
	requireStatus(t, f.do(t, http.MethodPut, "/dns/records/"+made.ID.String(), `{"content":"192.0.2.6"}`), http.StatusOK)
	require.Contains(t, f.takePushed(t), "shop A 192.0.2.6")

	var export struct {
		BindData string `json:"bind_data"`
	}
	rec = f.do(t, http.MethodGet, "/dns/export", "")
	requireStatus(t, rec, http.StatusOK)
	requireData(t, rec, &export)
	require.Regexp(t, `shop\s+3600 IN A\s+192\.0\.2\.6`, export.BindData)

	requireStatus(t, f.do(t, http.MethodDelete, "/dns/records/"+made.ID.String(), ""), http.StatusNoContent)
	require.NotContains(t, f.takePushed(t), "shop A 192.0.2.6")
	require.NotContains(t, list(), "shop A 192.0.2.6")

	// The exported zone goes back in, the deleted record included.
	before := len(records)
	rec = f.do(t, http.MethodPost, "/dns/import/preview", importBody(t, export.BindData))
	requireStatus(t, rec, http.StatusOK)
	var preview struct{ Import, Replace int }
	requireData(t, rec, &preview)
	assert.Equal(t, before-2, preview.Replace, "all but the two NS records of the panel")
	assert.Equal(t, before-1, preview.Import)
	require.Len(t, list(), before, "a preview changes nothing")
	f.agent.mu.Lock()
	require.Empty(t, f.agent.pushedDomains)
	f.agent.mu.Unlock()
	requireStatus(t, f.do(t, http.MethodPost, "/dns/import", importBody(t, export.BindData)), http.StatusOK)
	require.Contains(t, f.takePushed(t), "shop A 192.0.2.6")
	require.Contains(t, list(), "shop A 192.0.2.6")

	var check struct {
		DomainID string `json:"domain_id"`
		Status   string `json:"status"`
	}
	requireStatus(t, f.do(t, http.MethodGet, "/delegation", ""), http.StatusOK)
	rec = f.do(t, http.MethodPost, "/delegation/check", "{}")
	requireStatus(t, rec, http.StatusOK)
	requireData(t, rec, &check)
	assert.Equal(t, f.site.ID.String(), check.DomainID)
	assert.Equal(t, "pointed", check.Status)
	assert.Equal(t, 1, f.zones(t))
}

// A zone opens only the routes that edit it.
func TestStaticAccountDNSRoutesStillRefused(t *testing.T) {
	f := newStaticDNSFixture(t)
	f.enableDNS(t)
	site := "/domains/" + f.site.ID.String()
	for _, route := range []dnsRoute{
		{http.MethodGet, "/dns/zones", ""},
		{http.MethodGet, "/dns/nameservers", ""},
		{http.MethodPatch, site + "/caa", `{"enabled":false}`},
		{http.MethodGet, site + "/ownership", ""},
		{http.MethodPost, site + "/ownership/check", ""},
		{http.MethodGet, site + "/deliverability", ""},
		{http.MethodPatch, site + "/mail-routing", `{"mail_routing":"remote"}`},
		{http.MethodPatch, site + "/mta-sts", `{"mode":"testing"}`},
		{http.MethodGet, site + "/mail-client-settings", ""},
		{http.MethodGet, site + "/email-accounts", ""},
		{http.MethodGet, site + "/email-forwarders", ""},
	} {
		rec := doJSON(t, f.router, f.token, route.method, route.path, route.body)
		assert.Equal(t, http.StatusConflict, rec.Code, "%s %s: %s", route.method, route.path, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "not_available_on_static", fmt.Sprint(route))
	}
	d, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), f.site.ID)
	require.NoError(t, err)
	assert.True(t, d.CAAEnabled)
}

// An import preview creates no zone for a hosting domain either, but answers.
func TestHostingImportPreviewWithoutZone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	id := mainDomainID(t, db, accountID)
	rec := doJSON(t, router, accountToken(t, userID), http.MethodPost, "/domains/"+id+"/dns/import/preview",
		importBody(t, "www 300 IN A 192.0.2.5"))
	requireStatus(t, rec, http.StatusOK)
	var preview struct{ Import, Replace int }
	requireData(t, rec, &preview)
	assert.Equal(t, 1, preview.Import)
	assert.Zero(t, preview.Replace)
	assert.Zero(t, countRows(t, db, `SELECT count(*) FROM dns_zones WHERE domain_id = $1`, id))
}

// One account may have a site with a zone next to one without.
func TestStaticAccountZoneIsPerSite(t *testing.T) {
	f := newStaticDNSFixture(t)
	f.enableDNS(t)
	alias := &models.Domain{AccountID: f.site.AccountID, Name: "alias-" + f.site.Name, Type: models.DomainTypeParked,
		Status: models.DomainStatusActive, DocumentRoot: f.site.DocumentRoot, AliasTargetDomainID: &f.site.ID,
		MailRouting: models.DomainMailRoutingRemote, MTASTSMode: models.MTASTSModeNone}
	other := &models.Domain{AccountID: f.site.AccountID, Name: "other-" + f.site.Name, Type: models.DomainTypeAddon,
		Status: models.DomainStatusActive, DocumentRoot: f.site.DocumentRoot + "-other",
		MailRouting: models.DomainMailRoutingRemote, MTASTSMode: models.MTASTSModeNone}
	for _, d := range []*models.Domain{alias, other} {
		require.NoError(t, repo.NewDomainRepo(f.db).Create(t.Context(), d))
	}
	hasZone := func(id uuid.UUID) bool {
		t.Helper()
		rec := doJSON(t, f.router, f.token, http.MethodGet, "/domains/"+id.String(), "")
		requireStatus(t, rec, http.StatusOK)
		var detail struct {
			HasDNSZone *bool `json:"has_dns_zone"`
		}
		requireData(t, rec, &detail)
		require.NotNil(t, detail.HasDNSZone, rec.Body.String())
		return *detail.HasDNSZone
	}
	assert.True(t, hasZone(f.site.ID))
	assert.False(t, hasZone(other.ID))

	for _, route := range []dnsRoute{
		{http.MethodGet, "/dns", ""},
		{http.MethodGet, "/dns/records", ""},
		{http.MethodPost, "/dns/records", `{"type":"A","name":"shop","content":"192.0.2.5"}`},
		{http.MethodPost, "/dns/import", importBody(t, "shop 300 IN A 192.0.2.5")},
		{http.MethodGet, "/dns/export", ""},
		{http.MethodGet, "/delegation", ""},
	} {
		for id, want := range map[uuid.UUID]string{other.ID: "dns_not_enabled", alias.ID: "domain_not_found"} {
			rec := doJSON(t, f.router, f.token, route.method, "/domains/"+id.String()+route.path, route.body)
			assert.Equal(t, http.StatusNotFound, rec.Code, "%s %s: %s", route.method, route.path, rec.Body.String())
			assert.JSONEq(t, `{"error":"`+want+`"}`, rec.Body.String(), "%s %s", route.method, route.path)
		}
	}
	assert.Equal(t, 1, countRows(t, f.db, `SELECT count(*) FROM dns_zones z JOIN domains d ON d.id = z.domain_id WHERE d.account_id = $1`, f.site.AccountID))
	requireStatus(t, f.do(t, http.MethodGet, "/dns/records", ""), http.StatusOK)
}

// The panel's own records are as closed to a static site as to a hosting one.
func TestStaticAccountCannotChangeNameserverRecords(t *testing.T) {
	f := newStaticDNSFixture(t)
	f.enableDNS(t)
	// From here on the site's own zone holds the name of a panel nameserver.
	useFleetNameservers(t, "ns1."+f.site.Name, "ns2.fleet.test")
	zone, err := repo.NewDnsZoneRepo(f.db).FindByDomainID(t.Context(), f.site.ID)
	require.NoError(t, err)
	address := &models.DnsRecord{ZoneID: zone.ID, Type: "A", Name: "ns1", Content: "192.0.2.10", TTL: 3600}
	require.NoError(t, repo.NewDnsRecordRepo(f.db).Create(t.Context(), address))
	before, err := repo.NewDnsRecordRepo(f.db).ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	apex := slices.IndexFunc(before, func(r models.DnsRecord) bool { return r.Type == "NS" })
	require.GreaterOrEqual(t, apex, 0)

	for _, tc := range []struct {
		dnsRoute
		status int
		code   string
	}{
		{dnsRoute{http.MethodPost, "/dns/records", `{"type":"NS","name":"@","content":"ns1.elsewhere.example"}`}, 422, "apex_managed"},
		{dnsRoute{http.MethodPut, "/dns/records/" + before[apex].ID.String(), `{"content":"ns1.elsewhere.example"}`}, 422, "apex_managed"},
		{dnsRoute{http.MethodDelete, "/dns/records/" + before[apex].ID.String(), ""}, 422, "apex_managed"},
		{dnsRoute{http.MethodPost, "/dns/records", `{"type":"A","name":"ns1","content":"192.0.2.66"}`}, 409, "nameserver_record"},
		{dnsRoute{http.MethodPut, "/dns/records/" + address.ID.String(), `{"content":"192.0.2.66"}`}, 409, "nameserver_record"},
		{dnsRoute{http.MethodDelete, "/dns/records/" + address.ID.String(), ""}, 409, "nameserver_record"},
	} {
		rec := f.do(t, tc.method, tc.path, tc.body)
		assert.Equal(t, tc.status, rec.Code, "%s %s: %s", tc.method, tc.path, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"error":"`+tc.code+`"`, "%s %s", tc.method, tc.path)
	}
	after, err := repo.NewDnsRecordRepo(f.db).ListByZone(t.Context(), zone.ID)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	assert.Empty(t, f.agent.pushedDomains)
}

func TestGetDomainWithoutZoneLookup(t *testing.T) {
	f := newStaticDNSFixture(t)
	f.enableDNS(t)
	closed, err := sql.Open("postgres", "postgres://invalid")
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	f.handler.UseZoneReader(closed)

	rec := f.do(t, http.MethodGet, "", "")
	requireStatus(t, rec, http.StatusOK)
	var detail struct {
		Domain     models.Domain `json:"domain"`
		HasDNSZone *bool         `json:"has_dns_zone"`
	}
	requireData(t, rec, &detail)
	assert.Equal(t, f.site.Name, detail.Domain.Name)
	require.NotNil(t, detail.HasDNSZone)
	assert.False(t, *detail.HasDNSZone, "an unknown zone counts as none")
}
