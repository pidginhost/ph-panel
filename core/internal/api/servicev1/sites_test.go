package servicev1

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

type siteFixture struct {
	db          *sql.DB
	client      *models.ServiceClient
	credential  *models.ServiceCredential
	raw, domain string
	node        *models.Node
	handler     *Handler
	router      chi.Router
}

func newSiteFixture(t *testing.T) *siteFixture {
	t.Helper()
	return newProviderFixture(t, false)
}
func newProviderFixture(t *testing.T, direct bool) *siteFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	ctx := t.Context()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL required")
	}
	db, err := sql.Open("postgres", url)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, coredb.RunMigrations(url, os.DirFS("../../../migrations")))
	marker := "b" + uuid.NewString()[:8]
	n := &models.Node{Name: marker, Hostname: marker + ".test", IPAddress: "192.0.2.10", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0", NodeType: "static", MaxAccounts: 10}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, n))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(ctx, &models.NodeHealth{NodeID: n.ID, ReceivedAt: time.Now(), Capabilities: []string{"static_sites_v1", "node_profile_static_v1"}}))
	u := &models.User{Username: marker, Email: marker + "@example.invalid", PasswordHash: "x", Role: "reseller", Status: "active", AllowedNodeIDs: []string{n.ID.String()}}
	if direct {
		u.Role = models.RoleOwner
		u.AllowedNodeIDs = nil
	}
	require.NoError(t, repo.NewUserRepo(db).Create(ctx, u))
	p := &models.Plan{Kind: "static", Name: marker, MaxDomains: 10, CreatedBy: &u.ID}
	if direct {
		p.MaxDomains, p.DiskSpaceMB, p.BandwidthMB = 5, 1024, 10240
	}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, p))
	c := &models.ServiceClient{ID: uuid.New(), ResellerID: u.ID, PlanID: p.ID}
	if direct {
		c, err = (serviceaccess.Management{DB: db}).CreateDirect(ctx, marker, u.ID, n.ID, p.ID)
	} else {
		_, err = db.Exec("INSERT INTO service_clients(id,name,reseller_id,plan_id) VALUES($1,$2,$3,$4)", c.ID, marker, u.ID, p.ID)
	}
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, q := range []struct {
			query string
			id    uuid.UUID
		}{
			{"DELETE FROM service_accounts WHERE client_id=$1", c.ID},
			{"DELETE FROM accounts WHERE reseller_id=$1", u.ID},
			{"DELETE FROM users WHERE parent_id=$1", u.ID},
			{"DELETE FROM service_clients WHERE id=$1", c.ID},
			{"DELETE FROM plans WHERE created_by=$1", u.ID},
			{"DELETE FROM users WHERE id=$1", u.ID},
			{"DELETE FROM nodes WHERE id=$1", n.ID},
		} {
			_, err := db.Exec(q.query, q.id)
			require.NoError(t, err)
		}
	})
	store := repo.NewServiceClientRepo(db)
	k, raw, err := store.IssueCredential(ctx, c.ID, []string{"192.0.2.1"}, nil)
	require.NoError(t, err)
	cfg := &config.Config{AccountPublicURL: "https://panel.example.org/", HeartbeatStaleAfter: time.Minute}
	h := New(db, &service.EventWiring{Events: service.NewEventDispatcher()}, staticsite.NewDeploys(db, nil, time.Minute), cfg, nil, nil)
	t.Cleanup(h.Shutdown)
	r := chi.NewRouter()
	r.Use(mw.ServiceClientAuth(store, nil))
	h.Routes(r)
	return &siteFixture{db: db, node: n, client: c, credential: k, raw: raw, handler: h, router: r, domain: marker + ".ro"}
}

func TestDirectProviderScope(t *testing.T) {
	f := newProviderFixture(t, true)
	other := newSiteFixture(t)
	var nodes []serviceaccess.Destination
	require.NoError(t, json.Unmarshal(f.call(t, "GET", "/nodes", "", 200).Body.Bytes(), &nodes))
	require.Len(t, nodes, 1)
	require.Equal(t, f.node.Hostname, nodes[0].Name)
	id := f.ensure(t, "direct", "customer", 5)
	var provider, parent, node uuid.UUID
	require.NoError(t, f.db.QueryRow(`SELECT a.reseller_id,u.parent_id,a.node_id FROM accounts a JOIN users u ON a.user_id=u.id WHERE a.id=$1`, id).Scan(&provider, &parent, &node))
	require.Equal(t, f.client.OwnerID, provider)
	require.Equal(t, provider, parent)
	require.Equal(t, f.node.ID, node)
	other.call(t, "GET", "/accounts/direct", "", 404)
	f.call(t, "GET", "/accounts/direct", "", 200)
	f.handler.audit = service.NewAuditLogger(f.db)
	f.call(t, "PUT", "/accounts/direct/sites/"+f.domain, "{}", 200)
	f.handler.audit.Flush()
	var auditProvider uuid.UUID
	require.NoError(t, f.db.QueryRow("SELECT user_id FROM audit_logs WHERE actor_type='service' AND action='service.site.put' AND actor_credential_id=$1", f.credential.ID).Scan(&auditProvider))
	require.Equal(t, provider, auditProvider)
	for _, limits := range []string{
		`{"sites":6,"disk_mb":1024,"bandwidth_mb":10240}`,
		`{"sites":5,"disk_mb":1025,"bandwidth_mb":10240}`,
		`{"sites":5,"disk_mb":1024,"bandwidth_mb":10241}`,
	} {
		f.call(t, "PUT", "/accounts/direct/limits", limits, 422)
	}
	_, err := f.db.Exec("UPDATE service_clients SET reseller_id=$1 WHERE id=$2", other.client.ResellerID, f.client.ID)
	require.Error(t, err)
	_, err = f.db.Exec("UPDATE nodes SET max_accounts=1 WHERE id=$1", f.node.ID)
	require.NoError(t, err)
	w := f.call(t, "PUT", "/accounts/overflow", `{"owner":"customer","limits":{"sites":1,"disk_mb":100,"bandwidth_mb":1000}}`, 503)
	require.Equal(t, "no_capacity", siteJSON(t, w)["code"])
	f.call(t, "GET", "/accounts/overflow", "", 404)
	_, err = f.db.Exec("UPDATE users SET status='suspended' WHERE id=$1", provider)
	require.NoError(t, err)
	f.call(t, "GET", "/nodes", "", 401)
}

func (f *siteFixture) ensure(t *testing.T, ref, owner string, sites int64) uuid.UUID {
	t.Helper()
	v, _, err := f.handler.accounts.Ensure(t.Context(), f.client, ref, owner, serviceaccess.Limits{Sites: sites, DiskMB: 100, BandwidthMB: 1000})
	require.NoError(t, err)
	_, err = f.db.Exec("UPDATE service_accounts SET operation='',next_attempt_at=NULL WHERE account_id=$1", v.ID)
	require.NoError(t, err)
	return v.ID
}

func (f *siteFixture) call(t *testing.T, method, path, body string, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+f.raw)
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	require.Equal(t, status, w.Code, "%s %s: %s", method, path, w.Body.String())
	return w
}

func siteJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var result map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	return result
}

func TestServiceSites(t *testing.T) {
	f := newSiteFixture(t)
	f.ensure(t, "a", "same", 1)
	f.ensure(t, "b", "same", 2)
	f.ensure(t, "c", "other", 2)
	prefix := "/accounts/a/sites/"
	domain := "xn--bcher-kva." + f.domain
	site := prefix + domain
	require.JSONEq(t, "[]", f.call(t, "GET", "/accounts/a/sites", "", 200).Body.String())
	f.call(t, "PUT", site, `{"unknown":true}`, 400)
	f.call(t, "PUT", site, `{"canonical":"other.ro"}`, 422)
	first := f.call(t, "PUT", prefix+"B%C3%9CCHER."+f.domain+".", "{}", 200)
	require.JSONEq(t, fmt.Sprintf(`{"domain":%q,"spa":"auto","canonical":%q,"names":[],"live_release":null,"certificate_expires_at":null}`, domain, domain), first.Body.String())
	require.JSONEq(t, first.Body.String(), f.call(t, "PUT", site, "{}", 200).Body.String())
	require.JSONEq(t, "["+first.Body.String()+"]", f.call(t, "GET", "/accounts/a/sites", "", 200).Body.String())
	require.Equal(t, "site_limit", siteJSON(t, f.call(t, "PUT", prefix+f.domain, "{}", 409))["code"])
	require.Equal(t, "on", siteJSON(t, f.call(t, "PUT", site, `{"spa":"on"}`, 200))["spa"])
	f.call(t, "PUT", site, `{"canonical":"other.ro","spa":"off"}`, 422)
	require.Equal(t, "on", siteJSON(t, f.call(t, "GET", site, "", 200))["spa"])
	alias := "www." + domain
	f.call(t, "PUT", site+"/names/"+alias, `{"unknown":true}`, 400)
	f.call(t, "PUT", site+"/names/WWW."+domain+".", "", 200)
	f.call(t, "PUT", site+"/names/"+alias, "", 200)
	f.call(t, "PUT", "/accounts/b/sites/"+f.domain, "{}", 200)
	require.Equal(t, "domain_taken", siteJSON(t, f.call(t, "PUT", "/accounts/b/sites/"+f.domain+"/names/"+alias, "", 409))["code"])
	changed := siteJSON(t, f.call(t, "PUT", site, `{"canonical":"WWW.`+domain+`."}`, 200))
	require.Equal(t, alias, changed["canonical"])
	require.Equal(t, []any{alias}, changed["names"])
	f.call(t, "DELETE", site+"/names/"+alias, "", 200)
	require.Equal(t, domain, siteJSON(t, f.call(t, "GET", site, "", 200))["canonical"])
	require.Nil(t, siteJSON(t, f.call(t, "PUT", site, `{"canonical":""}`, 200))["canonical"])
	require.Equal(t, "domain_not_found", siteJSON(t, f.call(t, "GET", "/accounts/b/sites/"+domain, "", 404))["code"])
	require.Equal(t, "domain_taken", siteJSON(t, f.call(t, "PUT", "/accounts/b/sites/"+domain, "{}", 409))["code"])
	f.call(t, "PUT", "/accounts/b/sites/"+f.domain, "{}", 200)
	require.Equal(t, "domain_overlap", siteJSON(t, f.call(t, "PUT", "/accounts/c/sites/abc."+f.domain, "{}", 409))["code"])
	other := newSiteFixture(t)
	other.ensure(t, "other", "same", 2)
	require.Equal(t, "domain_overlap", siteJSON(t, other.call(t, "PUT", "/accounts/other/sites/xyz."+f.domain, "{}", 409))["code"])
	require.Equal(t, "account_not_found", siteJSON(t, other.call(t, "GET", site, "", 404))["code"])
	outside := other.ensure(t, "outside", "same", 2)
	other.call(t, "PUT", "/accounts/outside/sites/"+other.domain, "{}", 200)
	_, err := other.db.Exec("DELETE FROM service_accounts WHERE account_id=$1", outside)
	require.NoError(t, err)
	require.ErrorIs(t, repo.NewDomainRepo(f.db).CheckNameOwnership(t.Context(), outside, "new."+f.domain), service.ErrDomainNameForeignParent)
	require.Equal(t, "domain_overlap", siteJSON(t, other.call(t, "PUT", "/accounts/other/sites/new."+other.domain, "{}", 409))["code"])
}

func TestServiceRemovalLimits(t *testing.T) {
	f := newSiteFixture(t)
	f.ensure(t, "a", "owner", 2)
	path := "/accounts/a/sites/" + f.domain
	f.call(t, "PUT", path, "{}", 200)
	f.call(t, "PUT", path+"/names/www."+f.domain, "", 200)
	second := "/accounts/a/sites/second." + f.domain
	f.call(t, "PUT", second, "{}", 200)
	for what, count := range map[string]int{"site": 99, "account": 20} {
		_, err := f.db.Exec("INSERT INTO service_removals(client_id,what) SELECT $1,$2 FROM generate_series(1,$3::int)", f.client.ID, what, count)
		require.NoError(t, err)
	}
	f.call(t, "DELETE", path, "", 204)
	f.call(t, "DELETE", path, "", 204)
	for _, p := range []string{second, "/accounts/a"} {
		w := f.call(t, "DELETE", p, "", 429)
		require.NotEmpty(t, w.Header().Get("Retry-After"))
		require.Equal(t, "removal_limit", siteJSON(t, w)["code"])
	}
	f.call(t, "GET", second, "", 200)
	var count int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM service_removals WHERE client_id=$1 AND what='site'", f.client.ID).Scan(&count))
	require.Equal(t, 100, count)
}

func TestServiceDeployAndToken(t *testing.T) {
	f := newSiteFixture(t)
	id := f.ensure(t, "a", "owner", 2)
	path := "/accounts/a/sites/" + f.domain
	f.call(t, "PUT", path, "{}", 200)
	other := "/accounts/a/sites/other." + f.domain
	f.call(t, "PUT", other, "{}", 200)
	d, err := repo.NewDomainRepo(f.db).FindActiveByName(t.Context(), f.domain)
	require.NoError(t, err)
	a, err := repo.NewAccountRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	f.call(t, "POST", path+"/inventory", "", 503)
	ticket := siteJSON(t, f.call(t, "POST", path+"/deploys", `{"size":12,"sha256":"`+strings.Repeat("a", 64)+`","note":"abc"}`, 201))
	dep := ticket["id"].(string)
	require.Equal(t, "https://panel.example.org/api/static-deploys/"+dep, ticket["upload_url"])
	require.NotEmpty(t, ticket["ticket"])
	var credential uuid.UUID
	require.NoError(t, f.db.QueryRow("SELECT service_credential_id FROM static_deploys WHERE id=$1 AND source='service'", dep).Scan(&credential))
	require.Equal(t, f.credential.ID, credential)
	state := f.call(t, "GET", path+"/deploys/"+dep, "", 200)
	require.Equal(t, float64(12), siteJSON(t, state)["size"])
	require.Equal(t, float64(0), siteJSON(t, state)["received"])
	require.JSONEq(t, "["+state.Body.String()+"]", f.call(t, "GET", path+"/deploys", "", 200).Body.String())
	f.call(t, "GET", other+"/deploys/"+dep, "", 404)
	_, err = f.handler.deploys.Finish(t.Context(), uuid.MustParse(dep), make([]byte, 32))
	require.ErrorIs(t, err, staticsite.ErrInvalidSHA256)
	for _, tc := range []struct {
		method, suffix string
		status         int
		code           string
	}{
		{"GET", "/releases", 503, "node_unavailable"},
		{"POST", "/releases/x/activate", 404, "release_missing"},
		{"DELETE", "/releases/x", 404, "release_missing"},
	} {
		require.Equal(t, tc.code, siteJSON(t, f.call(t, tc.method, path+tc.suffix, "", tc.status))["code"])
	}
	body := `{"name":"ci","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`
	tok := siteJSON(t, f.call(t, "POST", path+"/tokens", body, 201))
	token := tok["token"].(string)
	url := tok["deploy_url"].(string)
	require.Equal(t, "https://panel.example.org/api/account/domains/"+d.ID.String()+"/static-site/deploys", url)
	record, err := repo.NewAPITokenRepo(f.db).FindByID(t.Context(), uuid.MustParse(tok["id"].(string)))
	require.NoError(t, err)
	require.Equal(t, a.UserID, record.UserID)
	require.Equal(t, []string{"sites:domain:" + d.ID.String()}, []string(record.Scopes))
	require.NoError(t, f.db.QueryRow("SELECT service_credential_id FROM api_tokens WHERE id=$1", record.ID).Scan(&credential))
	require.Equal(t, f.credential.ID, credential)
	list := f.call(t, "GET", path+"/tokens", "", 200)
	require.NotContains(t, list.Body.String(), token)
	require.Contains(t, list.Body.String(), record.ID.String())
	f.call(t, "DELETE", other+"/tokens/"+record.ID.String(), "", 404)
	cfg := &config.Config{EncryptionKey: strings.Repeat("a", 64), HeartbeatStaleAfter: time.Minute}
	ah := account.NewHandler(f.db, cfg, service.NewAuditLogger(f.db), service.NewEventDispatcher(), nil)
	t.Cleanup(ah.Shutdown)
	r := chi.NewRouter()
	r.Route("/api/account", func(r chi.Router) {
		r.Use(mw.APITokenAuthenticator(repo.NewAPITokenRepo(f.db), repo.NewUserRepo(f.db), nil, nil), mw.RequireRole(models.RoleAccount), mw.AccountScope(f.db))
		ah.Routes(r)
	})
	open := func(status int) {
		req := httptest.NewRequest("POST", url, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, status, w.Code, w.Body.String())
	}
	open(201)
	f.call(t, "DELETE", path+"/tokens/"+record.ID.String(), "", 204)
	open(401)
	_, _, err = f.handler.deploys.Open(t.Context(), staticsite.OpenInput{Domain: d, Source: models.StaticDeploySourceAPIToken, CreatedBy: record.UserID, APITokenID: &record.ID})
	require.ErrorIs(t, err, staticsite.ErrInvalidIssuer)
	require.JSONEq(t, "[]", f.call(t, "GET", path+"/tokens", "", 200).Body.String())
}

func TestServiceConcurrentSite(t *testing.T) {
	f := newSiteFixture(t)
	f.ensure(t, "a", "owner", 1)
	site := "/accounts/a/sites/" + f.domain
	for _, tc := range []struct {
		method, body string
		status       int
	}{{"PUT", "{}", 200}, {"DELETE", "", 204}} {
		var wg sync.WaitGroup
		var results [6]*httptest.ResponseRecorder
		for i := range results {
			wg.Go(func() {
				r := httptest.NewRequest(tc.method, site, strings.NewReader(tc.body))
				r.Header.Set("Authorization", "Bearer "+f.raw)
				w := httptest.NewRecorder()
				f.router.ServeHTTP(w, r)
				results[i] = w
			})
		}
		wg.Wait()
		for _, w := range results {
			require.Equal(t, tc.status, w.Code, w.Body.String())
		}
	}
	var count int
	require.NoError(t, f.db.QueryRow("SELECT count(*) FROM service_removals WHERE client_id=$1 AND what='site'", f.client.ID).Scan(&count))
	require.Equal(t, 1, count)
}

func TestServiceStaleIssuer(t *testing.T) {
	f := newSiteFixture(t)
	ctx := t.Context()
	f.ensure(t, "a", "owner", 1)
	site := "/accounts/a/sites/" + f.domain
	f.call(t, "PUT", site, "{}", 200)
	d, err := repo.NewDomainRepo(f.db).FindActiveByName(ctx, f.domain)
	require.NoError(t, err)
	issuer := &staticsite.ServiceIssuer{ClientID: f.client.ID, CredentialID: f.credential.ID, Ref: "a", Owner: "owner"}
	check := func() {
		t.Helper()
		_, _, err := f.handler.deploys.Open(ctx, staticsite.OpenInput{Domain: d, Source: models.StaticDeploySourceService, Issuer: issuer, Size: 1, SHA256: make([]byte, 32)})
		require.ErrorIs(t, err, staticsite.ErrInvalidIssuer)
		err = f.handler.issueToken(ctx, d, issuer, &tokenView{Name: "ci", Expires: time.Now().Add(time.Hour)})
		require.ErrorIs(t, err, staticsite.ErrInvalidIssuer)
	}
	require.NoError(t, f.handler.accounts.Transfer(ctx, f.client, "a", "new"))
	check()
	issuer.Owner = "new"
	require.NoError(t, (serviceaccess.Management{DB: f.db}).Revoke(ctx, f.client.ID, f.credential.ID, nil))
	check()
}

type testSiteNode struct {
	agentv1.SiteServiceClient
	releases []*agentv1.SiteRelease
	live     *agentv1.SiteRelease
	// revisions answers GetRevisions, and nil is a node that is down.
	revisions *agentv1.RevisionsState
	// lacks is the refusal of a version without accept_incomplete.
	lacks *agentv1.SiteError
}

func (n *testSiteNode) GetRevisions(context.Context, *agentv1.GetRevisionsRequest, ...grpc.CallOption) (*agentv1.RevisionsState, error) {
	if n.revisions == nil {
		return nil, status.Error(codes.Unavailable, "down")
	}
	return n.revisions, nil
}

func (n *testSiteNode) ListReleases(_ context.Context, req *agentv1.ListSiteReleasesRequest, _ ...grpc.CallOption) (*agentv1.ListSiteReleasesResponse, error) {
	if req.GetInventoryOnly() {
		return &agentv1.ListSiteReleasesResponse{InventoryFormat: "phd1"}, nil
	}
	return &agentv1.ListSiteReleasesResponse{Releases: n.releases}, nil
}
func (n *testSiteNode) GetSite(context.Context, *agentv1.GetSiteRequest, ...grpc.CallOption) (*agentv1.GetSiteResponse, error) {
	return &agentv1.GetSiteResponse{Live: n.live, VhostLoaded: true, Settings: &agentv1.SiteSettings{SpaSource: "file"}}, nil
}
func (n *testSiteNode) Activate(_ context.Context, req *agentv1.ActivateSiteRequest, _ ...grpc.CallOption) (*agentv1.ActivateSiteResponse, error) {
	if n.lacks != nil && !req.GetAcceptIncomplete() {
		return &agentv1.ActivateSiteResponse{Error: n.lacks}, nil
	}
	for _, rel := range n.releases {
		rel.Live = rel.Id == req.ReleaseId
		if rel.Live {
			n.live = rel
		}
	}
	return &agentv1.ActivateSiteResponse{Release: n.live}, nil
}
func (n *testSiteNode) DeleteRelease(_ context.Context, req *agentv1.DeleteSiteReleaseRequest, _ ...grpc.CallOption) (*agentv1.DeleteSiteReleaseResponse, error) {
	for i, rel := range n.releases {
		if rel.Id != req.ReleaseId {
			continue
		}
		if rel.Live {
			return &agentv1.DeleteSiteReleaseResponse{Error: &agentv1.SiteError{Code: "release_live"}}, nil
		}
		n.releases = append(n.releases[:i], n.releases[i+1:]...)
		break
	}
	return &agentv1.DeleteSiteReleaseResponse{}, nil
}

// serve makes node the one the handler asks.
func (f *siteFixture) serve(node *testSiteNode) {
	dial := func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
		return node, func() error { return nil }, nil
	}
	f.handler.sites = staticsite.NewService(f.db, f.handler.events, service.NewLimitChecker(f.db), dial, nil, time.Minute)
}

func TestServiceReleases(t *testing.T) {
	f := newSiteFixture(t)
	f.ensure(t, "a", "owner", 1)
	site := "/accounts/a/sites/" + f.domain
	f.call(t, "PUT", site, "{}", 200)
	first, second := uuid.NewString(), uuid.NewString()
	node := &testSiteNode{releases: []*agentv1.SiteRelease{
		{Id: second, CreatedAt: timestamppb.Now(), Bytes: 123},
		{Id: first, CreatedAt: timestamppb.Now(), Bytes: 12},
	}}
	f.serve(node)
	inv := f.call(t, "POST", site+"/inventory", "", 200)
	require.JSONEq(t, `{"format":"phd1","base":"","hashes":"","complete":false}`, inv.Body.String())
	require.Equal(t, "no-store", inv.Header().Get("Cache-Control"))
	f.call(t, "POST", "/accounts/missing/sites/"+f.domain+"/inventory", "", 404)
	f.call(t, "POST", site+"/inventory", `{"domain":"other.example"}`, 400)
	path := site + "/releases"
	f.call(t, "POST", path+"/"+first+"/activate", "", 200)
	current := siteJSON(t, f.call(t, "GET", site, "", 200))
	require.Equal(t, first, current["live_release"])
	require.Equal(t, "file", current["spa_source"])
	require.JSONEq(t, "["+f.call(t, "GET", site, "", 200).Body.String()+"]", f.call(t, "GET", "/accounts/a/sites", "", 200).Body.String())
	require.Equal(t, "release_live", siteJSON(t, f.call(t, "DELETE", path+"/"+first, "", 409))["code"])
	f.call(t, "DELETE", path+"/"+second, "", 204)
	var releases []map[string]any
	require.NoError(t, json.Unmarshal(f.call(t, "GET", path, "", 200).Body.Bytes(), &releases))
	require.Len(t, releases, 1)
	require.Equal(t, first, releases[0]["id"])
	require.Equal(t, float64(12), releases[0]["size"])
	require.Equal(t, true, releases[0]["live"])
}
