package staticsite_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// deployNode is a node with the rules of the agent a deploy depends on:
// Deploy stores a version and makes it live, the same version again gives
// the same answer, only so many versions are kept, and the static vhost is
// loaded once the domain was pushed as a static site.
type deployNode struct {
	agentv1.UnimplementedProvisioningServiceServer
	agentv1.UnimplementedSiteServiceServer
	agentv1.UnimplementedFileServiceServer

	mu sync.Mutex
	// gone are the domains whose removal the node applied: it knows no site
	// of them. keepsDomains fails every removal.
	gone         map[string]bool
	keepsDomains bool
	// sitesIsLink makes the folder sites a link of the customer's.
	sitesIsLink bool
	// removeErr fails RemoveSite before it looks at the site.
	removeErr error
	// onDeleteFolder runs before a folder is deleted; an answer or an error is
	// Delete's.
	onDeleteFolder func(context.Context, *agentv1.DeleteRequest) (*agentv1.DeleteResponse, error)
	// calls lists pushes, Deploy and Activate in the order they arrived.
	calls    []string
	pushed   map[string]*agentv1.Domain
	releases map[string][]string
	live     map[string]string
	previous map[string]string
	// keep is how many versions of a site the node keeps.
	keep int
	// neverLoads keeps the vhost from loading, as a web server that
	// refuses its configuration.
	neverLoads bool
	// refusePush applies a push and reports a failure, as an unrelated
	// stage of the same push that failed.
	refusePush bool
	// dropPush fails a push that changes nothing on the node, when it
	// returns an answer or an error.
	dropPush func(*agentv1.Domain) (*agentv1.ChangeResult, error)
	// staysLoaded is a domain whose vhost the node reports as static and
	// loaded whatever was pushed.
	staysLoaded string
	// listErr fails ListReleases; listTime is how long it takes.
	listErr  error
	listTime time.Duration
	// locks are the sites' locks: a Deploy holds its site's, DeleteRelease
	// waits for it and RemoveSite gives up.
	locks map[string]*sync.RWMutex
	// refuseDeletes is how many DeleteRelease calls fail before one works.
	refuseDeletes int
	// follows makes DeleteRelease answer as for a domain that was parked on
	// another site since.
	follows bool
	// removeTime is how long the last RemoveSite was given.
	removeTime time.Duration
	// onExtract runs while Deploy holds the lock of its site.
	onExtract func()
	// onDeploy runs before Deploy has the lock or stores anything; an
	// answer or an error is Deploy's. beforePush runs when a push arrived and onPush after it
	// was applied.
	onDeploy   func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error)
	beforePush func(*agentv1.Domain)
	onPush     func(*agentv1.Domain)
	// activateAs is the version Activate names instead of the one asked for.
	// activateIdle makes it answer without making the version live.
	activateAs   string
	activateIdle bool
	// onActivate runs before Activate changes anything; an answer or an
	// error is Activate's.
	onActivate func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error)
	// onRemove runs before RemoveSite does anything, and onDelete once
	// DeleteRelease is done; an error is the call's.
	onRemove func(context.Context) error
	onDelete func() error
	// siteErr fails GetSite.
	siteErr  error
	requests []*agentv1.DeploySiteRequest

	// keeps is the stored setting for earlier versions, nil until a tenant
	// push has it. tenants are the tenant pushes; dropTenant fails one that
	// changes nothing on the node.
	keeps      *uint32
	tenants    []*agentv1.ChangeRequest
	dropTenant error
	// refuseTenant applies a tenant push and reports a failure, as a stage of
	// it that has nothing to do with static sites. onTenant runs once a tenant
	// push was applied.
	refuseTenant bool
	onTenant     func()
	// keptAt is the setting each Deploy and Activate found, -1 for none.
	keptAt []int
	// revisions and revisionBytes are what the earlier versions take.
	revisions     uint32
	revisionBytes uint64
	// onRevisions runs before GetRevisions answers, and onApply before
	// ApplyRevisions, in place of which an answer or an error counts.
	onRevisions func(context.Context) error
	onApply     func(context.Context) (*agentv1.RevisionsState, error)
	applies     int
}

func (n *deployNode) state() *agentv1.RevisionsState {
	if n.keeps == nil {
		return &agentv1.RevisionsState{}
	}
	return &agentv1.RevisionsState{Set: true, Keep: *n.keeps, Revisions: n.revisions, Bytes: n.revisionBytes}
}

func (n *deployNode) GetRevisions(ctx context.Context, _ *agentv1.GetRevisionsRequest) (*agentv1.RevisionsState, error) {
	n.mu.Lock()
	hook := n.onRevisions
	n.mu.Unlock()
	if hook != nil {
		if err := hook(ctx); err != nil {
			return nil, err
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.state(), nil
}

func (n *deployNode) ApplyRevisions(ctx context.Context, _ *agentv1.ApplyRevisionsRequest) (*agentv1.RevisionsState, error) {
	n.mu.Lock()
	n.applies++
	hook := n.onApply
	n.mu.Unlock()
	if hook != nil {
		if resp, err := hook(ctx); resp != nil || err != nil {
			return resp, err
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.keeps != nil && *n.keeps == 0 {
		n.revisions, n.revisionBytes = 0, 0
	}
	state := n.state()
	state.Settled = state.GetSet()
	return state, nil
}

func newDeployNode() *deployNode {
	return &deployNode{
		pushed: map[string]*agentv1.Domain{}, releases: map[string][]string{}, live: map[string]string{}, previous: map[string]string{}, keep: 2,
		locks: map[string]*sync.RWMutex{}, gone: map[string]bool{},
	}
}

func (n *deployNode) set(fn func(n *deployNode)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	fn(n)
}

func (n *deployNode) takeCalls() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.calls
	n.calls = nil
	return out
}

func (n *deployNode) seenCalls() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.calls)
}

func (n *deployNode) deployCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.requests)
}

func pushCall(d *models.Domain, root, site string) string {
	call := "push " + d.Name + " root=" + root
	if site != "" {
		call += " static=" + site
	}
	return call
}

func (n *deployNode) applyTenant(req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	n.mu.Lock()
	n.tenants = append(n.tenants, req)
	if n.dropTenant != nil {
		defer n.mu.Unlock()
		return nil, n.dropTenant
	}
	if set := req.GetTenant().GetStaticRevisions(); set != nil {
		n.keeps = new(set.GetKeep())
	}
	hook, refuse := n.onTenant, n.refuseTenant
	n.mu.Unlock()
	if hook != nil {
		hook()
	}
	return &agentv1.ChangeResult{Success: !refuse, Message: "an unrelated stage"}, nil
}

// noteKeep records the setting a call that makes a version live finds. The
// caller holds n.mu.
func (n *deployNode) noteKeep() {
	keep := -1
	if n.keeps != nil {
		keep = int(*n.keeps)
	}
	n.keptAt = append(n.keptAt, keep)
}

func (n *deployNode) takeKept() []int {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := n.keptAt
	n.keptAt = nil
	return out
}

func (n *deployNode) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	d := req.GetDomain()
	if req.GetTenant() != nil {
		return n.applyTenant(req)
	}
	if d == nil {
		return &agentv1.ChangeResult{Success: true}, nil
	}
	if req.GetType() == agentv1.ChangeType_DELETE {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.calls = append(n.calls, "remove "+d.GetName())
		if n.keepsDomains {
			return &agentv1.ChangeResult{Message: "nginx did not reload"}, nil
		}
		delete(n.pushed, d.GetName())
		n.gone[d.GetName()] = true
		return &agentv1.ChangeResult{Success: true}, nil
	}
	n.mu.Lock()
	before := n.beforePush
	n.mu.Unlock()
	if before != nil {
		before(d)
	}
	n.mu.Lock()
	call := "push " + d.GetName() + " root=" + d.GetDocumentRoot()
	if s := d.GetStaticSite(); s != nil {
		call += " static=" + s.GetSite()
	}
	n.calls = append(n.calls, call)
	if n.dropPush != nil {
		if result, err := n.dropPush(d); result != nil || err != nil {
			n.mu.Unlock()
			return result, err
		}
	}
	n.pushed[d.GetName()] = d
	delete(n.gone, d.GetName())
	hook, refuse := n.onPush, n.refusePush
	n.mu.Unlock()
	if hook != nil {
		hook(d)
	}
	return &agentv1.ChangeResult{Success: !refuse, Message: "an unrelated stage"}, nil
}

func (n *deployNode) GetResource(_ context.Context, req *agentv1.GetResourceRequest) (*agentv1.GetResourceResponse, error) {
	if req.GetResourceType() == "tenant" {
		return &agentv1.GetResourceResponse{
			Resource: &agentv1.GetResourceResponse_Tenant{Tenant: &agentv1.Tenant{Id: req.GetTenantId()}},
		}, nil
	}
	return nil, status.Error(codes.NotFound, "resource not found")
}

func (n *deployNode) Deploy(ctx context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
	n.mu.Lock()
	n.calls = append(n.calls, "Deploy "+req.GetDomain())
	n.requests = append(n.requests, req)
	n.noteKeep()
	hook := n.onDeploy
	n.mu.Unlock()
	if hook != nil {
		if resp, err := hook(ctx, req); resp != nil || err != nil {
			return resp, err
		}
	}
	lock := n.lockOf(req.GetDomain())
	lock.RLock()
	defer lock.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err // given up before its turn came
	}
	n.mu.Lock()
	extract := n.onExtract
	n.mu.Unlock()
	if extract != nil {
		extract()
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	site, id := req.GetDomain(), req.GetReleaseId()
	if !slices.Contains(n.releases[site], id) {
		n.releases[site] = append(n.releases[site], id)
		n.live[site] = id
		if extra := len(n.releases[site]) - n.keep; extra > 0 {
			n.releases[site] = n.releases[site][extra:]
		}
	}
	return &agentv1.DeploySiteResponse{
		Release: n.release(site, id), Skipped: 2, Notices: []string{"_headers: 1 line skipped"},
	}, nil
}

func (n *deployNode) lockOf(site string) *sync.RWMutex {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.locks[site] == nil {
		n.locks[site] = &sync.RWMutex{}
	}
	return n.locks[site]
}

func (n *deployNode) DeleteRelease(_ context.Context, req *agentv1.DeleteSiteReleaseRequest) (*agentv1.DeleteSiteReleaseResponse, error) {
	site, id := req.GetDomain(), req.GetReleaseId()
	lock := n.lockOf(site)
	lock.Lock()
	defer lock.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, "DeleteRelease "+site)
	if n.refuseDeletes > 0 {
		n.refuseDeletes--
		return nil, status.Error(codes.Unavailable, "busy")
	}
	if n.follows {
		return nil, status.Error(codes.FailedPrecondition, "the domain is served from another site")
	}
	if n.live[site] == id {
		return &agentv1.DeleteSiteReleaseResponse{Error: &agentv1.SiteError{Code: "release_live", Message: "The version is live."}}, nil
	}
	n.releases[site] = slices.DeleteFunc(n.releases[site], func(r string) bool { return r == id })
	if n.onDelete != nil {
		if err := n.onDelete(); err != nil {
			return nil, err
		}
	}
	return &agentv1.DeleteSiteReleaseResponse{}, nil
}

func (n *deployNode) RemoveSite(ctx context.Context, req *agentv1.RemoveSiteRequest) (*agentv1.RemoveSiteResponse, error) {
	site := req.GetDomain()
	n.mu.Lock()
	hook := n.onRemove
	n.mu.Unlock()
	if hook != nil {
		if err := hook(ctx); err != nil {
			return nil, err
		}
	}
	lock := n.lockOf(site)
	if !lock.TryLock() {
		return nil, status.Error(codes.Unavailable, "the site is busy")
	}
	defer lock.Unlock()
	n.mu.Lock()
	defer n.mu.Unlock()
	n.calls = append(n.calls, "RemoveSite "+site)
	if deadline, ok := ctx.Deadline(); ok {
		n.removeTime = time.Until(deadline)
	}
	if n.removeErr != nil {
		return nil, n.removeErr
	}
	if n.gone[site] {
		return nil, status.Error(codes.NotFound, "domain not found")
	}
	for _, d := range n.pushed {
		if d.GetStaticSite().GetSite() == site {
			return nil, status.Error(codes.FailedPrecondition, "the site is served")
		}
	}
	delete(n.releases, site)
	delete(n.live, site)
	return &agentv1.RemoveSiteResponse{}, nil
}

// Browse lists the home and its folder sites, which is all a removal asks.
func (n *deployNode) Browse(_ context.Context, req *agentv1.BrowseRequest) (*agentv1.BrowseResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	resp := &agentv1.BrowseResponse{}
	switch req.GetPath() {
	case "":
		resp.Entries = append(resp.Entries, &agentv1.FileEntry{Name: "public_html", IsDir: true})
		if len(n.releases) > 0 || n.sitesIsLink {
			resp.Entries = append(resp.Entries, &agentv1.FileEntry{Name: "sites", IsDir: !n.sitesIsLink})
		}
	case "sites":
		for site := range n.releases {
			resp.Entries = append(resp.Entries, &agentv1.FileEntry{Name: site, IsDir: true})
		}
	default:
		return nil, status.Error(codes.Unknown, "file worker browse failed: no such file or directory")
	}
	return resp, nil
}

// Delete removes a folder; one that is missing is deleted already.
func (n *deployNode) Delete(ctx context.Context, req *agentv1.DeleteRequest) (*agentv1.DeleteResponse, error) {
	n.mu.Lock()
	n.calls = append(n.calls, "Delete "+req.GetPath())
	hook := n.onDeleteFolder
	n.mu.Unlock()
	if hook != nil {
		if resp, err := hook(ctx, req); resp != nil || err != nil {
			return resp, err
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	site := strings.TrimPrefix(req.GetPath(), "sites/")
	delete(n.releases, site)
	delete(n.live, site)
	return &agentv1.DeleteResponse{Success: true}, nil
}

func (n *deployNode) releasesOf(site string) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.releases[site])
}

func (n *deployNode) release(site, id string) *agentv1.SiteRelease {
	return &agentv1.SiteRelease{Id: id, Files: 3, Bytes: 4096, Live: n.live[site] == id, Previous: n.previous[site] == id}
}

func (n *deployNode) Activate(ctx context.Context, req *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
	site, id := req.GetDomain(), req.GetReleaseId()
	n.mu.Lock()
	n.calls = append(n.calls, "Activate "+site)
	n.noteKeep()
	hook := n.onActivate
	n.mu.Unlock()
	if hook != nil {
		if resp, err := hook(ctx, req); resp != nil || err != nil {
			return resp, err
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !slices.Contains(n.releases[site], id) {
		return &agentv1.ActivateSiteResponse{Error: &agentv1.SiteError{Code: "release_missing", Message: "No such version."}}, nil
	}
	if n.activateAs != "" {
		return &agentv1.ActivateSiteResponse{Release: &agentv1.SiteRelease{Id: n.activateAs, Live: true}}, nil
	}
	if !n.activateIdle {
		n.makeLive(site, id)
	}
	return &agentv1.ActivateSiteResponse{Release: n.release(site, id), Notices: []string{"a single HTML file"}}, nil
}

// makeLive moves the site's links as the node does. The caller holds n.mu.
func (n *deployNode) makeLive(site, id string) {
	if n.live[site] != id {
		n.previous[site], n.live[site] = n.live[site], id
	}
}

func (n *deployNode) ListReleases(_ context.Context, req *agentv1.ListSiteReleasesRequest) (*agentv1.ListSiteReleasesResponse, error) {
	n.mu.Lock()
	wait := n.listTime
	n.mu.Unlock()
	time.Sleep(wait)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.listErr != nil {
		return nil, n.listErr
	}
	resp := &agentv1.ListSiteReleasesResponse{}
	for _, id := range slices.Backward(n.releases[req.GetDomain()]) {
		resp.Releases = append(resp.Releases, n.release(req.GetDomain(), id))
	}
	return resp, nil
}

func (n *deployNode) GetSite(_ context.Context, req *agentv1.GetSiteRequest) (*agentv1.GetSiteResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.siteErr != nil {
		return nil, n.siteErr
	}
	site := req.GetDomain()
	resp := &agentv1.GetSiteResponse{VhostLoaded: n.staysLoaded == site || n.pushed[site].GetStaticSite() != nil && !n.pushed[site].GetStaticSite().GetPlaceholder() && !n.neverLoads}
	if id := n.live[site]; id != "" {
		resp.Live = n.release(site, id)
	}
	return resp, nil
}

// siteFixture is an account on a node that serves static sites, with the
// panel's push hooks between them.
type siteFixture struct {
	db      *sql.DB
	node    *deployNode
	dial    func() (*grpc.ClientConn, error)
	svc     *staticsite.Service
	account *models.Account

	mu      sync.Mutex
	events  []service.Event
	notices []string
}

func openSiteDB(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	db, err := sql.Open("postgres", url)
	require.NoError(t, err)
	if err := db.Ping(); err != nil {
		t.Skipf("database unavailable: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func setupSites(t *testing.T) *siteFixture {
	t.Helper()
	return setupSitesForKind(t, models.KindHosting)
}

func setupSitesForKind(t *testing.T, kind string) *siteFixture {
	t.Helper()
	db := openSiteDB(t)
	ctx := t.Context()
	suffix := uuid.NewString()[:8]
	hash, err := auth.HashPassword("testpass")
	require.NoError(t, err)
	owner := &models.User{
		Email: "sr-owner-" + suffix + "@test.local", Username: "sr-owner-" + suffix, PasswordHash: hash,
		Role: models.RoleOwner, DisplayName: "Owner", Status: models.StatusActive,
	}
	require.NoError(t, repo.NewUserRepo(db).Create(ctx, owner))
	node := &models.Node{
		Name: "sr-node-" + suffix, Hostname: "sr-node.test", IPAddress: "127.0.0.1", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusActive, MaxAccounts: 100, AgentURL: "bufnet", AgentToken: "test",
	}
	var planID *uuid.UUID
	caps := []string{models.StaticSitesCapability}
	if kind == models.KindStatic {
		node.NodeType = models.NodeTypeStatic
		caps = append(caps, models.StaticProfileCapability)
		p := &models.Plan{Name: "static-" + suffix, Kind: models.KindStatic, MaxDomains: 2}
		require.NoError(t, repo.NewPlanRepo(db).Create(ctx, p))
		planID = &p.ID
		t.Cleanup(func() { _, err := db.Exec("DELETE FROM plans WHERE id=$1", p.ID); require.NoError(t, err) })
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, node))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(ctx, &models.NodeHealth{
		NodeID: node.ID, ReceivedAt: time.Now().UTC(), Capabilities: caps,
	}))
	acct, user, err := service.NewAccountService(db, nil, nil).CreateAccount(ctx, service.CreateAccountInput{
		Username: "sr-" + suffix, Email: "sr-" + suffix + "@test.local", Password: "testpass",
		ResellerID: owner.ID, PlanID: planID, NodeID: &node.ID, MainDomain: "sr-" + suffix + ".example.test",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		bg := context.WithoutCancel(ctx)
		_, _ = db.ExecContext(bg, `DELETE FROM accounts WHERE id=$1`, acct.ID)
		_, _ = db.ExecContext(bg, `DELETE FROM users WHERE id IN ($1, $2)`, user.ID, owner.ID)
		_, _ = db.ExecContext(bg, `DELETE FROM nodes WHERE id=$1`, node.ID)
	})
	acct, err = repo.NewAccountRepo(db).FindByID(ctx, acct.ID)
	require.NoError(t, err)
	// A test that was stopped leaves its account, and the queue is the panel's.
	_, err = db.ExecContext(ctx, `DELETE FROM static_site_removals`)
	require.NoError(t, err)

	f := &siteFixture{db: db, node: newDeployNode(), account: acct}
	f.dial = f.node.serve(t)
	f.svc = f.newService(db)
	return f
}

// newService is the service of one panel process whose database is db.
func (f *siteFixture) newService(db *sql.DB) *staticsite.Service {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	pusher := service.NewApplyChangePusher(db, quiet, nil)
	pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := f.dial()
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	})
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, service.NewAgentPushHooks(pusher, db, nil, quiet))
	for _, typ := range []service.EventType{service.EventStaticSiteDeployed, service.EventStaticSiteDeployFailed} {
		events.On(typ, func(_ context.Context, e service.Event) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.events = append(f.events, e)
		})
	}
	events.On(service.EventDomainUpdated, func(_ context.Context, e service.Event) {
		if e.Replay {
			return // the customer's webhooks skip it
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.notices = append(f.notices, e.Domain.Name)
	})
	events.On(service.EventAccountUpdated, func(_ context.Context, e service.Event) {
		if e.Replay {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.notices = append(f.notices, "account")
	})
	sites := func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
		conn, err := f.dial()
		if err != nil {
			return nil, nil, err
		}
		return agentv1.NewSiteServiceClient(conn), conn.Close, nil
	}
	files := func(context.Context, uuid.UUID) (agentv1.FileServiceClient, func() error, error) {
		conn, err := f.dial()
		if err != nil {
			return nil, nil, err
		}
		return agentv1.NewFileServiceClient(conn), conn.Close, nil
	}
	return staticsite.NewService(db, events, service.NewLimitChecker(db), sites, files, time.Minute).
		WithConfirmTime(time.Second, 10*time.Millisecond)
}

// serve starts n over bufconn and returns what connects to it.
func (n *deployNode) serve(t *testing.T) func() (*grpc.ClientConn, error) {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	agentv1.RegisterSiteServiceServer(srv, n)
	agentv1.RegisterProvisioningServiceServer(srv, n)
	agentv1.RegisterFileServiceServer(srv, n)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	return func() (*grpc.ClientConn, error) {
		return grpc.NewClient("passthrough:///deploy-node",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
	}
}

func (f *siteFixture) addDomain(t *testing.T, typ, root string, target *uuid.UUID) *models.Domain {
	t.Helper()
	d := &models.Domain{
		AccountID: f.account.ID, Name: typ + "-" + uuid.NewString()[:8] + ".static.test",
		Type: typ, DocumentRoot: root, Status: models.DomainStatusActive, AliasTargetDomainID: target,
	}
	require.NoError(t, repo.NewDomainRepo(f.db).Create(t.Context(), d))
	return d
}

// addSite adds a domain with static hosting turned on and no version yet.
func (f *siteFixture) addSite(t *testing.T) *models.Domain {
	t.Helper()
	name := "site-" + uuid.NewString()[:8]
	d := f.addDomain(t, models.DomainTypeAddon, f.account.HomeDir+"/"+name+"/", nil)
	f.turnOn(t, d)
	return d
}

func (f *siteFixture) turnOn(t *testing.T, d *models.Domain) {
	t.Helper()
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(),
		&models.StaticSite{DomainID: d.ID, SPAMode: models.StaticSPAModeAuto}))
}

// uploaded opens and uploads a deploy of d, as the ticket routes do, and
// returns it with the hash to finish it with.
func (f *siteFixture) uploaded(t *testing.T, d *models.Domain) (*models.StaticDeploy, []byte) {
	t.Helper()
	ctx := t.Context()
	sum := sha256.Sum256([]byte(uuid.NewString()))
	dep := &models.StaticDeploy{
		DomainID: d.ID, AccountID: d.AccountID, TicketHash: sum[:],
		TicketExpiresAt: time.Now().Add(time.Hour), StatusExpiresAt: time.Now().Add(24 * time.Hour),
		Source: models.StaticDeploySourceSession, Note: "note of " + d.Name,
	}
	deploys := repo.NewStaticDeployRepo(f.db)
	require.NoError(t, deploys.Insert(ctx, dep))
	upload := func(cur *models.StaticDeploy) error {
		if cur.State != models.StaticDeployPending {
			return nil // turning the site off ended it
		}
		cur.State, cur.StagingID = models.StaticDeployUploading, "slot-"+dep.ID.String()
		cur.TotalBytes, cur.ReceivedBytes = 4, 4
		return nil
	}
	err := deploys.WithUpload(ctx, dep.ID, upload)
	for errors.Is(err, repo.ErrUploadBusy) { // another change holds the row; a client asks again
		time.Sleep(time.Millisecond)
		err = deploys.WithUpload(ctx, dep.ID, upload)
	}
	require.NoError(t, err)
	return dep, sum[:]
}

func (f *siteFixture) finish(t *testing.T, d *models.Domain) *models.StaticDeploy {
	t.Helper()
	dep, sum := f.uploaded(t, d)
	require.NoError(t, repo.NewStaticDeployRepo(f.db).MarkFinished(t.Context(), dep.ID, sum))
	return dep
}

func (f *siteFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	_, err := f.db.ExecContext(t.Context(), query, args...)
	require.NoError(t, err)
}

func (f *siteFixture) stored(t *testing.T, id uuid.UUID) *models.StaticDeploy {
	t.Helper()
	d, err := repo.NewStaticDeployRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, d)
	return d
}

func (f *siteFixture) domain(t *testing.T, id uuid.UUID) *models.Domain {
	t.Helper()
	d, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, d)
	return d
}

func (f *siteFixture) site(t *testing.T, id uuid.UUID) *models.StaticSite {
	t.Helper()
	s, err := repo.NewStaticSiteRepo(f.db).Find(t.Context(), id)
	require.NoError(t, err)
	return s
}

// takeNotices returns the domains whose change the customer's webhooks were
// told of so far, in order.
func (f *siteFixture) takeNotices() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.notices
	f.notices = nil
	return out
}

// takeEvents returns "<type> <deploy id>" of the deploy events so far.
func (f *siteFixture) takeEvents() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, e := range f.events {
		out = append(out, fmt.Sprintf("%s %s", e.Type, e.StaticDeploy.ID))
	}
	f.events = nil
	return out
}

// waitState waits until the deploy is in state with no runner holding it.
func (f *siteFixture) waitState(t *testing.T, id uuid.UUID, state string) *models.StaticDeploy {
	t.Helper()
	var last *models.StaticDeploy
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		last = f.stored(t, id)
		if last.State == state && last.ClaimedBy == "" {
			return last
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.FailNowf(t, "deploy did not get there", "want %s, is %s (%s %s), held by %q, last error %q",
		state, last.State, last.ErrorCode, last.ErrorMessage, last.ClaimedBy, last.LastError)
	return nil
}

// start runs a runner until the test ends or the returned stop is called;
// stop waits for it, as the panel's shutdown does.
func (f *siteFixture) start(t *testing.T, change ...func(*staticsite.RunnerConfig)) (*staticsite.Runner, func()) {
	t.Helper()
	cfg := staticsite.RunnerConfig{
		Claimant: "runner-" + uuid.NewString()[:8], Tick: 20 * time.Millisecond, LeaseRefresh: 20 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, fn := range change {
		fn(&cfg)
	}
	r := staticsite.NewRunner(f.svc, cfg)
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Start(ctx)
	}()
	stop := func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return r, stop
}
