package service_test

import (
	"context"
	"database/sql"
	"net"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// staticPushFixture is an account with static sites, parked domains and
// ordinary domains, all as the panel stores them.
type staticPushFixture struct {
	db        *sql.DB
	nodeID    uuid.UUID
	accountID uuid.UUID
	home      string
}

func newStaticPushFixture(t *testing.T, db *sql.DB) *staticPushFixture {
	t.Helper()
	f := &staticPushFixture{db: db, nodeID: seedNode(t, db)}
	f.accountID = seedAccountOnNode(t, f.nodeID)
	f.home = "/home/static-" + uuid.NewString()[:8]
	_, err := db.Exec(`UPDATE accounts SET home_dir=$2 WHERE id=$1`, f.accountID, f.home)
	require.NoError(t, err)
	return f
}

// domain stores a domain of the fixture's account and returns it as the
// domain repository reads it.
func (f *staticPushFixture) domain(t *testing.T, name, typ, root string, target *uuid.UUID) *models.Domain {
	t.Helper()
	return f.domainOf(t, f.accountID, name, typ, root, target)
}

func (f *staticPushFixture) domainOf(t *testing.T, accountID uuid.UUID, name, typ, root string, target *uuid.UUID) *models.Domain {
	t.Helper()
	id := uuid.New()
	_, err := f.db.Exec(`INSERT INTO domains (id, account_id, name, type, status, document_root, alias_target_domain_id)
		VALUES ($1, $2, $3, $4, 'active', $5, $6)`, id, accountID, name, typ, root, target)
	require.NoError(t, err, "seed domain %s", name)
	t.Cleanup(func() {
		_, _ = f.db.Exec(`UPDATE domains SET alias_target_domain_id=NULL WHERE alias_target_domain_id=$1`, id)
		_, _ = f.db.Exec(`DELETE FROM domains WHERE id=$1`, id)
	})
	return f.reload(t, id)
}

func (f *staticPushFixture) reload(t *testing.T, id uuid.UUID) *models.Domain {
	t.Helper()
	d, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, d)
	return d
}

// site turns static hosting on for domainID, live at release when it is
// not nil.
func (f *staticPushFixture) site(t *testing.T, domainID uuid.UUID, spaMode string, release *uuid.UUID) {
	t.Helper()
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{
		DomainID: domainID, SPAMode: spaMode, ActiveRelease: release,
	}))
}

func (f *staticPushFixture) hooks(t *testing.T, stub *recordingProvisioning) *service.AgentPushHooks {
	t.Helper()
	pusher := service.NewApplyChangePusher(f.db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	return service.NewAgentPushHooks(pusher, f.db, nil, quietLogger())
}

// pushed sends d as an event of typ and returns the Domain the node got.
func (f *staticPushFixture) pushed(t *testing.T, typ service.EventType, d *models.Domain) *agentv1.Domain {
	t.Helper()
	stub := &recordingProvisioning{}
	errs := emitSynchronously(t, f.hooks(t, stub), []service.Event{{Type: typ, AccountID: f.accountID, Domain: d}})
	require.NoError(t, errs[0])
	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 1)
	require.NotNil(t, reqs[0].GetDomain())
	return reqs[0].GetDomain()
}

func TestStaticHostingKeepsDomainSettings(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	f := newStaticPushFixture(t, db)
	root := models.StaticDocumentRoot("site.example")
	site := f.domain(t, "site.example", models.DomainTypeAddon, root, nil)
	parked := f.domain(t, "parked.example", models.DomainTypeParked, root, &site.ID)
	release := uuid.New()
	f.site(t, site.ID, models.StaticSPAModeAuto, &release)
	rules := repo.NewDomainSiteRuleRepo(db)
	for _, d := range []*models.Domain{site, parked} {
		require.NoError(t, rules.Create(t.Context(), &models.DomainSiteRule{
			AccountID: f.accountID, DomainID: d.ID, Kind: models.SiteRuleDeny, Path: "/" + d.Name,
		}))
	}
	for _, tc := range []struct {
		setting, canonical string
		aliases            []string
	}{
		{models.CanonicalWWW, "www.site.example", []string{"www.site.example"}},
		{models.CanonicalApex, "site.example", []string{"www.site.example"}},
		{"", "", nil},
	} {
		t.Run("preferred="+tc.setting, func(t *testing.T) {
			require.NoError(t, rules.SetSetting(t.Context(), f.accountID, site.ID, models.SiteRuleCanonicalName, tc.setting))
			got := f.pushed(t, service.EventDomainUpdated, site)
			require.Equal(t, release.String(), got.GetStaticSite().GetReleaseId())
			require.Equal(t, []string{"/site.example"}, got.GetSiteRules().GetDenyPaths())
			require.Equal(t, tc.canonical, got.GetCanonicalName())
			require.Equal(t, tc.aliases, got.GetAliases())
			var legacy []byte
			if tc.canonical != "" {
				legacy = protowire.AppendString(protowire.AppendTag(nil, 5, protowire.BytesType), tc.canonical)
			}
			require.Equal(t, legacy, []byte(got.GetStaticSite().ProtoReflect().GetUnknown()))

			other := f.pushed(t, service.EventDomainUpdated, parked)
			require.Equal(t, site.Name, other.GetStaticSite().GetSite())
			require.Equal(t, []string{"/parked.example"}, other.GetSiteRules().GetDenyPaths())
			require.Empty(t, other.GetAliases())
			require.Empty(t, other.GetCanonicalName())
			require.Empty(t, other.GetStaticSite().ProtoReflect().GetUnknown())
		})
	}

	t.Run("failed rule read", func(t *testing.T) {
		stub := &recordingProvisioning{}
		hooks := f.hooks(t, stub)
		hooks.UseReaderDB("site rules", closedDB(t))
		errs := emitSynchronously(t, hooks, []service.Event{
			{Type: service.EventDomainUpdated, AccountID: f.accountID, Domain: site},
		})
		require.ErrorIs(t, errs[0], service.ErrAgentPush)
		require.Empty(t, stub.snapshotRequests())
	})
}

func TestDomainProtoStaticSite(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	f := newStaticPushFixture(t, db)
	live, liveAbs, liveOther := uuid.New(), uuid.New(), uuid.New()

	// A static site with a relative root, one with the absolute root the
	// panel stores for the main domain, and one never deployed.
	site := f.domain(t, "site.example", models.DomainTypeAddon, "sites/site.example/current", nil)
	f.site(t, site.ID, models.StaticSPAModeOn, &live)
	main := f.domain(t, "main.example", models.DomainTypeMain, f.home+"/sites/main.example/current/", nil)
	f.site(t, main.ID, models.StaticSPAModeAuto, &liveAbs)
	never := f.domain(t, "never.example", models.DomainTypeAddon, "sites/never.example/current", nil)
	f.site(t, never.ID, models.StaticSPAModeAuto, nil)
	plain := f.domain(t, "plain.example", models.DomainTypeAddon, "public_html", nil)
	// Live in the panel, but its root was never switched: the node would
	// refuse the account's whole message.
	unswitched := f.domain(t, "unswitched.example", models.DomainTypeAddon, "public_html/unswitched", nil)
	f.site(t, unswitched.ID, models.StaticSPAModeOn, &live)
	gone := f.domain(t, "gone.example", models.DomainTypeAddon, "sites/gone.example/current", nil)
	f.site(t, gone.ID, models.StaticSPAModeOn, &live)
	other := seedAccountOnNode(t, f.nodeID)
	_, err := db.Exec(`UPDATE accounts SET home_dir=$2 WHERE id=$1`, other, f.home)
	require.NoError(t, err)
	foreign := f.domainOf(t, other, "foreign.example", models.DomainTypeAddon, "sites/foreign.example/current", nil)
	f.site(t, foreign.ID, models.StaticSPAModeOn, &liveOther)

	parked := f.domain(t, "parked.example", models.DomainTypeParked, f.home+"//sites/site.example/current", &site.ID)
	parkedMain := f.domain(t, "parked-main.example", models.DomainTypeParked, "sites/main.example/current", &main.ID)
	parkedLeft := f.domain(t, "parked-left.example", models.DomainTypeParked, "public_html", &site.ID)
	parkedNever := f.domain(t, "parked-never.example", models.DomainTypeParked, "sites/never.example/current", &never.ID)
	parkedUnswitched := f.domain(t, "parked-unswitched.example", models.DomainTypeParked, "sites/unswitched.example/current", &unswitched.ID)
	parkedUnlinked := f.domain(t, "parked-unlinked.example", models.DomainTypeParked, "sites/site.example/current", nil)
	parkedGone := f.domain(t, "parked-gone.example", models.DomainTypeParked, "sites/gone.example/current", &gone.ID)
	_, err = db.Exec(`UPDATE domains SET status='deleted' WHERE id=$1`, gone.ID)
	require.NoError(t, err)
	parkedForeign := f.domain(t, "parked-foreign.example", models.DomainTypeParked, "sites/foreign.example/current", nil)
	// No panel path links a target of another account; the row is written
	// directly to prove the push does not trust the link alone.
	_, err = db.Exec(`UPDATE domains SET alias_target_domain_id=$2 WHERE id=$1`, parkedForeign.ID, foreign.ID)
	require.NoError(t, err)
	parkedForeign = f.reload(t, parkedForeign.ID)

	for _, tc := range []struct {
		name   string
		domain *models.Domain
		want   *agentv1.StaticSite
	}{
		{"no row", plain, nil},
		{"row without an active release", never, nil},
		{"live site", site, &agentv1.StaticSite{SpaMode: "on", ReleaseId: live.String(), Site: "site.example"}},
		{"live site with an absolute root", main, &agentv1.StaticSite{SpaMode: "auto", ReleaseId: liveAbs.String(), Site: "main.example"}},
		{"live site whose root was not switched", unswitched, nil},
		{"parked on a live site", parked, &agentv1.StaticSite{SpaMode: "on", ReleaseId: live.String(), Site: "site.example"}},
		{"parked on a live main domain", parkedMain, &agentv1.StaticSite{SpaMode: "auto", ReleaseId: liveAbs.String(), Site: "main.example"}},
		{"parked whose folder left the site", parkedLeft, nil},
		{"parked on a site never deployed", parkedNever, nil},
		{"parked on a site whose root was not switched", parkedUnswitched, nil},
		{"parked without a target", parkedUnlinked, nil},
		{"parked on a deleted site", parkedGone, nil},
		{"parked on a site of another account", parkedForeign, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, typ := range []service.EventType{service.EventDomainCreated, service.EventDomainUpdated} {
				got := f.pushed(t, typ, tc.domain)
				require.True(t, proto.Equal(tc.want, got.GetStaticSite()), "%s: got %v, want %v", typ, got.GetStaticSite(), tc.want)
			}
		})
	}

	t.Run("every other field stays as before", func(t *testing.T) {
		for _, d := range []*models.Domain{site, parked} {
			withSite := f.pushed(t, service.EventDomainUpdated, d)
			require.NotNil(t, withSite.GetStaticSite())
			require.NoError(t, repo.NewStaticSiteRepo(db).Delete(t.Context(), site.ID))
			without := f.pushed(t, service.EventDomainUpdated, d)
			f.site(t, site.ID, models.StaticSPAModeOn, &live)
			require.Nil(t, without.GetStaticSite())
			withSite.StaticSite = nil
			require.True(t, proto.Equal(without, withSite), "%s: only static_site may change", d.Name)
		}
	})

	t.Run("tenant create", func(t *testing.T) {
		hooks := f.hooks(t, &recordingProvisioning{})
		account := &models.Account{ID: f.accountID, Status: models.StatusActive}
		req, err := hooks.TenantCreateRequest(t.Context(), f.accountID, account, "alice", site)
		require.NoError(t, err)
		require.Equal(t, "site.example", req.GetTenant().GetDomains()[0].GetStaticSite().GetSite())
		// A parked domain comes after its site, with both carrying it.
		req, err = hooks.TenantCreateRequest(t.Context(), f.accountID, account, "alice", parked)
		require.NoError(t, err)
		got := req.GetTenant().GetDomains()
		require.Len(t, got, 2)
		require.Equal(t, []string{"site.example", "parked.example"}, []string{got[0].GetName(), got[1].GetName()})
		require.Equal(t, "site.example", got[0].GetStaticSite().GetSite())
		require.Equal(t, "site.example", got[1].GetStaticSite().GetSite())
		// An ordinary parked domain comes alone.
		req, err = hooks.TenantCreateRequest(t.Context(), f.accountID, account, "alice", parkedLeft)
		require.NoError(t, err)
		require.Len(t, req.GetTenant().GetDomains(), 1)
	})
}

// A resync and an account repair send each domain on its own, so the node
// must already hold the site when a parked domain names it.
func TestResyncSendsStaticSiteBeforeItsParkedDomains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	f := newStaticPushFixture(t, db)
	live := uuid.New()
	// Names sort the parked domain first.
	site := f.domain(t, "zz-site.example", models.DomainTypeMain, "sites/zz-site.example/current", nil)
	f.site(t, site.ID, models.StaticSPAModeOff, &live)
	f.domain(t, "aa-parked.example", models.DomainTypeParked, "sites/zz-site.example/current", &site.ID)

	stub := &recordingProvisioning{}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	events := service.NewEventDispatcher()
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	hooks.WithSpawn(func(func()) { t.Fatal("resync must wait for delivery") })
	service.RegisterAgentPushHooks(events, hooks)
	svc := service.NewNodePushService(db, nil, events).WithPusher(pusher)

	for name, push := range map[string]func(context.Context) error{
		"node":    func(ctx context.Context) error { return svc.PushNodeState(ctx, f.nodeID) },
		"account": func(ctx context.Context) error { return svc.PushAccountState(ctx, f.accountID) },
	} {
		t.Run(name, func(t *testing.T) {
			before := len(stub.snapshotRequests())
			require.NoError(t, push(t.Context()))
			var sent []*agentv1.Domain
			for _, req := range stub.snapshotRequests()[before:] {
				if req.TenantId == f.accountID.String() && req.GetDomain() != nil {
					sent = append(sent, req.GetDomain())
				}
			}
			require.Len(t, sent, 2)
			want := &agentv1.StaticSite{SpaMode: "off", ReleaseId: live.String(), Site: "zz-site.example"}
			require.Equal(t, "zz-site.example", sent[0].GetName(), "the site goes first")
			require.True(t, proto.Equal(want, sent[0].GetStaticSite()))
			require.Equal(t, "aa-parked.example", sent[1].GetName())
			require.True(t, proto.Equal(want, sent[1].GetStaticSite()))
		})
	}
}

// A static site that cannot be read must not reach the node as an ordinary
// domain: the push fails and is recovered like any other failed read.
func TestStaticSiteReadFailureFailsThePush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	f := newStaticPushFixture(t, db)
	live := uuid.New()
	site := f.domain(t, "read.example", models.DomainTypeAddon, "sites/read.example/current", nil)
	f.site(t, site.ID, models.StaticSPAModeAuto, &live)
	parked := f.domain(t, "read-parked.example", models.DomainTypeParked, "sites/read.example/current", &site.ID)

	t.Run("event", func(t *testing.T) {
		for _, d := range []*models.Domain{site, parked} {
			stub := &recordingProvisioning{}
			hooks := f.hooks(t, stub)
			hooks.UseReaderDB("static sites", closedDB(t))
			errs := emitSynchronously(t, hooks, []service.Event{
				{Type: service.EventDomainCreated, AccountID: f.accountID, Domain: d},
				{Type: service.EventDomainUpdated, AccountID: f.accountID, Domain: d},
			})
			for _, err := range errs {
				require.ErrorIs(t, err, service.ErrAgentPush, d.Name)
			}
			require.Empty(t, stub.snapshotRequests(), "%s must not be sent without its static site", d.Name)
		}
	})

	t.Run("resync", func(t *testing.T) {
		stub := &recordingProvisioning{}
		pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
		pusher.WithDialer(startRecordingStub(t, stub))
		var mu sync.Mutex
		emitted := 0
		events := service.NewEventDispatcher()
		events.On(service.EventDomainCreated, func(context.Context, service.Event) {
			mu.Lock()
			emitted++
			mu.Unlock()
		})
		svc := service.NewNodePushService(db, nil, events).WithPusher(pusher)
		svc.UseReaderDB("static sites", closedDB(t))
		require.Error(t, svc.PushAccountState(t.Context(), f.accountID))
		require.Empty(t, stub.snapshotRequests())
		require.Zero(t, emitted)
	})
}

// sitesStub answers GetSite with the domain it was asked about.
type sitesStub struct {
	agentv1.UnimplementedSiteServiceServer
}

func (sitesStub) GetSite(_ context.Context, req *agentv1.GetSiteRequest) (*agentv1.GetSiteResponse, error) {
	return &agentv1.GetSiteResponse{Warning: req.GetTenantId() + "/" + req.GetDomain()}, nil
}

func TestApplyChangePusherSitesClient(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID := seedNode(t, db)

	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterSiteServiceServer(srv, sitesStub{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-done
	})
	var dialed []uuid.UUID
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(func(id uuid.UUID, _ string) (*agentclient.Client, error) {
		dialed = append(dialed, id)
		return agentclient.Dial("passthrough:///bufnet", agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
				return lis.DialContext(ctx)
			})},
		})
	})
	var dial staticsite.SiteDialer = pusher.SitesClient

	sites, closeConn, err := dial(t.Context(), nodeID)
	require.NoError(t, err)
	resp, err := sites.GetSite(t.Context(), &agentv1.GetSiteRequest{TenantId: "t1", Domain: "example.com"})
	require.NoError(t, err)
	require.Equal(t, "t1/example.com", resp.GetWarning())
	require.Equal(t, []uuid.UUID{nodeID}, dialed, "the dial is pinned to the node asked for")

	require.NoError(t, closeConn())
	_, err = sites.GetSite(t.Context(), &agentv1.GetSiteRequest{TenantId: "t1", Domain: "example.com"})
	require.Equal(t, codes.Canceled, status.Code(err), "the close function must close the connection: %v", err)

	_, _, err = dial(t.Context(), uuid.New())
	require.Error(t, err, "an unknown node has no agent to dial")
}
