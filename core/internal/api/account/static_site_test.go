package account_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// staticSiteAgent is a node for the static site routes: it records the
// domain pushes and RemoveSite calls in the order they arrive, serves a
// file tree for the wp-config.php checks, and answers GetSite.
type staticSiteAgent struct {
	agentv1.UnimplementedProvisioningServiceServer
	agentv1.UnimplementedAppInstallerServiceServer
	agentv1.UnimplementedFileServiceServer
	agentv1.UnimplementedSiteServiceServer

	mu sync.Mutex
	// files holds the paths, relative to the home, of the files on the node.
	files map[string]bool
	// browseErr fails every Browse, as a node that cannot answer.
	browseErr error
	// browseDelay slows every Browse, as a busy node.
	browseDelay time.Duration
	// calls lists domain pushes and RemoveSite calls in order.
	calls          []string
	pushedDomains  []*agentv1.Domain
	pushedTenants  []*agentv1.Tenant
	installs       int
	getSite        *agentv1.GetSiteResponse
	getSiteErr     error
	removeSiteErr  error
	removeSiteSeen []string
	deleted        []string
	// installErr fails InstallApp, as a node that refuses the install.
	installErr error
	// onInstall and onPush run inside InstallApp and inside each domain
	// push, so a test can look at the panel while the node is working.
	onInstall func()
	onPush    func(call string)
	// uninstalled lists the document roots UninstallApp was asked to clear.
	uninstalled []string
	// releases holds the site's versions, newest first. releaseErr fails
	// every call about them, and refusal is the node's answer to a change.
	releases   []*agentv1.SiteRelease
	releaseErr error
	refusal    *agentv1.SiteError
	// linked is the version the node's link names on a site that serves
	// none.
	linked string
	// revisions answers GetRevisions; nil is a node that has no setting yet.
	revisions *agentv1.RevisionsState
	// lacks is the refusal of a version without accept_incomplete.
	lacks *agentv1.SiteError
}

func newStaticSiteAgent() *staticSiteAgent {
	return &staticSiteAgent{files: map[string]bool{}}
}

func (a *staticSiteAgent) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	if tenant := req.GetTenant(); tenant != nil {
		a.mu.Lock()
		a.pushedTenants = append(a.pushedTenants, tenant)
		a.mu.Unlock()
	}
	if d := req.GetDomain(); d != nil {
		a.mu.Lock()
		call := fmt.Sprintf("%s %s root=%s", req.GetType(), d.GetName(), d.GetDocumentRoot())
		if s := d.GetStaticSite(); s != nil {
			call += fmt.Sprintf(" static=%s/%s", s.GetSite(), s.GetSpaMode())
		}
		a.calls = append(a.calls, call)
		a.pushedDomains = append(a.pushedDomains, d)
		hook := a.onPush
		a.mu.Unlock()
		if hook != nil {
			hook(call)
		}
	}
	return &agentv1.ChangeResult{Success: true, Message: "ok"}, nil
}

func (a *staticSiteAgent) UninstallApp(_ context.Context, req *agentv1.UninstallAppRequest) (*agentv1.UninstallAppResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.uninstalled = append(a.uninstalled, req.GetDocumentRoot())
	return &agentv1.UninstallAppResponse{Success: true}, nil
}

func (a *staticSiteAgent) GetResource(_ context.Context, req *agentv1.GetResourceRequest) (*agentv1.GetResourceResponse, error) {
	if req.GetResourceType() == "tenant" {
		return &agentv1.GetResourceResponse{
			Resource: &agentv1.GetResourceResponse_Tenant{Tenant: &agentv1.Tenant{Id: req.GetTenantId()}},
		}, nil
	}
	return nil, status.Error(codes.NotFound, "resource not found")
}

func (a *staticSiteAgent) InstallApp(context.Context, *agentv1.InstallAppRequest) (*agentv1.InstallAppResponse, error) {
	a.mu.Lock()
	hook, err := a.onInstall, a.installErr
	a.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.installs++
	return &agentv1.InstallAppResponse{JobId: fmt.Sprintf("job-%d", a.installs)}, nil
}

// InstallAppStatus reports the jobs this node handed out as finished; it
// has never heard of any other.
func (a *staticSiteAgent) InstallAppStatus(_ context.Context, req *agentv1.InstallAppStatusRequest) (*agentv1.InstallAppStatusResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var n int
	if _, err := fmt.Sscanf(req.GetJobId(), "job-%d", &n); err != nil || n < 1 || n > a.installs {
		return &agentv1.InstallAppStatusResponse{}, nil
	}
	return &agentv1.InstallAppStatusResponse{Found: true, State: agentv1.InstallJobState_SUCCEEDED}, nil
}

// Browse lists one directory of the file tree. Like the node, it fails for
// a directory that does not exist.
func (a *staticSiteAgent) Browse(_ context.Context, req *agentv1.BrowseRequest) (*agentv1.BrowseResponse, error) {
	a.mu.Lock()
	delay := a.browseDelay
	a.mu.Unlock()
	time.Sleep(delay)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.browseErr != nil {
		return nil, a.browseErr
	}
	dir := strings.Trim(path.Clean("/"+req.GetPath()), "/")
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	children := map[string]bool{}
	for file := range a.files {
		if !strings.HasPrefix(file, prefix) {
			continue
		}
		rest := strings.TrimPrefix(file, prefix)
		name, _, isDir := strings.Cut(rest, "/")
		children[name] = children[name] || isDir
	}
	if dir != "" && len(children) == 0 {
		return nil, status.Error(codes.Unknown, "file worker browse failed: no such file or directory")
	}
	resp := &agentv1.BrowseResponse{}
	for name, isDir := range children {
		resp.Entries = append(resp.Entries, &agentv1.FileEntry{Name: name, IsDir: isDir, Path: prefix + name})
	}
	resp.TotalEntries = uint32(len(resp.Entries)) // #nosec G115 -- a handful of test entries
	return resp, nil
}

func (a *staticSiteAgent) GetSite(context.Context, *agentv1.GetSiteRequest) (*agentv1.GetSiteResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.getSiteErr != nil {
		return nil, a.getSiteErr
	}
	if a.getSite == nil {
		return &agentv1.GetSiteResponse{Settings: &agentv1.SiteSettings{SpaSource: "auto"}}, nil
	}
	return a.getSite, nil
}

func (a *staticSiteAgent) ListReleases(context.Context, *agentv1.ListSiteReleasesRequest) (*agentv1.ListSiteReleasesResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.releaseErr != nil {
		return nil, a.releaseErr
	}
	resp := &agentv1.ListSiteReleasesResponse{}
	for _, r := range a.releases {
		resp.Releases = append(resp.Releases, proto.CloneOf(r))
	}
	return resp, nil
}

func (a *staticSiteAgent) Activate(_ context.Context, req *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.releaseErr != nil {
		return nil, a.releaseErr
	}
	if a.refusal != nil {
		return &agentv1.ActivateSiteResponse{Error: a.refusal}, nil
	}
	if a.lacks != nil && !req.GetAcceptIncomplete() {
		return &agentv1.ActivateSiteResponse{Error: a.lacks}, nil
	}
	var found *agentv1.SiteRelease
	for _, r := range a.releases {
		if r.GetId() == req.GetReleaseId() {
			found = r
		}
	}
	if found == nil {
		return &agentv1.ActivateSiteResponse{Error: &agentv1.SiteError{Code: "release_missing", Message: "no such version"}}, nil
	}
	if !found.Live {
		for _, r := range a.releases {
			r.Previous, r.Live = r.Live, false
		}
		found.Live = true
	}
	return &agentv1.ActivateSiteResponse{Release: proto.CloneOf(found), Notices: []string{"a notice"}}, nil
}

func (a *staticSiteAgent) GetRevisions(context.Context, *agentv1.GetRevisionsRequest) (*agentv1.RevisionsState, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revisions == nil {
		return &agentv1.RevisionsState{}, nil
	}
	return proto.CloneOf(a.revisions), nil
}

func (a *staticSiteAgent) DeleteRelease(_ context.Context, req *agentv1.DeleteSiteReleaseRequest) (*agentv1.DeleteSiteReleaseResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.releaseErr != nil {
		return nil, a.releaseErr
	}
	for i, r := range a.releases {
		if r.GetId() != req.GetReleaseId() {
			continue
		}
		if r.GetLive() || r.GetId() == a.linked {
			return &agentv1.DeleteSiteReleaseResponse{Error: &agentv1.SiteError{Code: "release_live", Message: "live"}}, nil
		}
		a.releases = append(a.releases[:i:i], a.releases[i+1:]...)
		break
	}
	return &agentv1.DeleteSiteReleaseResponse{}, nil
}

func (a *staticSiteAgent) RemoveSite(_ context.Context, req *agentv1.RemoveSiteRequest) (*agentv1.RemoveSiteResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, "RemoveSite "+req.GetDomain())
	a.removeSiteSeen = append(a.removeSiteSeen, req.GetTenantId())
	if a.removeSiteErr != nil {
		return nil, a.removeSiteErr
	}
	a.releases, a.linked = nil, ""
	return &agentv1.RemoveSiteResponse{}, nil
}

// Delete records what the panel had deleted at once.
func (a *staticSiteAgent) Delete(_ context.Context, req *agentv1.DeleteRequest) (*agentv1.DeleteResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.deleted = append(a.deleted, req.GetPath())
	return &agentv1.DeleteResponse{Success: true}, nil
}

func (a *staticSiteAgent) takeDeleted() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.deleted
	a.deleted = nil
	return out
}

func (a *staticSiteAgent) addFile(p string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.files[p] = true
}

func (a *staticSiteAgent) set(fn func(a *staticSiteAgent)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a)
}

func (a *staticSiteAgent) takeCalls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.calls
	a.calls = nil
	return out
}

func (a *staticSiteAgent) installCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.installs
}

type staticSiteFixture struct {
	router    *chi.Mux
	handler   *account.Handler
	audit     *service.AuditLogger
	db        *sql.DB
	token     string
	accountID uuid.UUID
	nodeID    uuid.UUID
	home      string
	agent     *staticSiteAgent
	// site is the account's first domain, stored as the panel creates
	// accounts: type addon with an absolute document root.
	site models.Domain
	// server is the stub node; stopping it drops its connections.
	server *grpc.Server
	// failDial makes every dial to the node fail, as a node that cannot
	// be reached.
	failDial atomic.Bool
}

// setupStaticSite places a fresh account on a node that reports the
// static site capability, behind a router whose domain changes reach the
// node's push hooks at once.
func setupStaticSite(t *testing.T) *staticSiteFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, userID, acctID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	t.Cleanup(func() {
		// The account stays, and a runner of another test would find these.
		_, err := repo.NewStaticSiteRemovalRepo(db).CancelForAccount(context.WithoutCancel(t.Context()), acctID)
		assert.NoError(t, err)
	})

	agent := newStaticSiteAgent()
	var server *grpc.Server
	dial := startAgentStub(t, func(srv *grpc.Server) {
		server = srv
		agentv1.RegisterProvisioningServiceServer(srv, agent)
		agentv1.RegisterAppInstallerServiceServer(srv, agent)
		agentv1.RegisterFileServiceServer(srv, agent)
		agentv1.RegisterSiteServiceServer(srv, agent)
	})
	placeAccountOnAgentNode(t, db, acctID)
	f := &staticSiteFixture{db: db, token: accountToken(t, userID), accountID: acctID, agent: agent, server: server}
	dialer := func(node uuid.UUID, url string) (*agentclient.Client, error) {
		if f.failDial.Load() {
			return nil, errors.New("dial refused")
		}
		return dial(node, url)
	}
	f.nodeID = accountNodeID(t, db, acctID)
	f.beat(t, []string{models.StaticSitesCapability}, time.Now())

	pusher := service.NewApplyChangePusher(db, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	pusher.WithDialer(dialer)
	events := service.NewEventDispatcher()
	hooks := service.NewAgentPushHooks(pusher, db, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hooks.WithSpawn(service.InlineSpawn(nil))
	service.RegisterAgentPushHooks(events, hooks)

	router := chi.NewRouter()
	router.Use(mw.Authenticator([]string{testSecret}, repo.NewUserRepo(db), nil))
	router.Use(mw.RequireRole(models.RoleOwner, models.RoleReseller, models.RoleAccount))
	router.Use(mw.AccountScope(db))
	f.audit = service.NewAuditLogger(db)
	f.handler = account.NewHandler(db, config.Load(), f.audit, events, pusher)
	f.handler.Routes(router)
	f.router = router

	acct, err := repo.NewAccountRepo(db).FindByID(t.Context(), acctID)
	require.NoError(t, err)
	f.home = acct.HomeDir
	domains, err := repo.NewDomainRepo(db).ListByAccount(t.Context(), acctID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	f.site = domains[0]
	require.Equal(t, models.DomainTypeAddon, f.site.Type)
	require.True(t, strings.HasPrefix(f.site.DocumentRoot, "/"), f.site.DocumentRoot)
	return f
}

func (f *staticSiteFixture) beat(t *testing.T, caps []string, at time.Time) {
	t.Helper()
	// Also called from cleanups, after t.Context() ends.
	require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(context.WithoutCancel(t.Context()), &models.NodeHealth{
		NodeID: f.nodeID, ReceivedAt: at.UTC(), Capabilities: caps,
	}))
}

func (f *staticSiteFixture) do(t *testing.T, method, p, body string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, f.router, f.token, method, p, body)
}

func (f *staticSiteFixture) addDomain(t *testing.T, typ, root string, target *uuid.UUID) models.Domain {
	t.Helper()
	d := models.Domain{
		AccountID: f.accountID, Name: typ + "-" + uuid.NewString()[:8] + ".static.test",
		Type: typ, DocumentRoot: root, Status: models.DomainStatusActive, AliasTargetDomainID: target,
	}
	require.NoError(t, repo.NewDomainRepo(f.db).Create(t.Context(), &d))
	return d
}

func (f *staticSiteFixture) domain(t *testing.T, id uuid.UUID) *models.Domain {
	t.Helper()
	d, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, d)
	return d
}

func (f *staticSiteFixture) staticRow(t *testing.T, id uuid.UUID) *models.StaticSite {
	t.Helper()
	s, err := repo.NewStaticSiteRepo(f.db).Find(t.Context(), id)
	require.NoError(t, err)
	return s
}

// makeLive does what the first deploy does: it moves the site and the
// parked domains that follow it to the site's current link, in the order
// that keeps them linked, and records the previous root and the release.
func (f *staticSiteFixture) makeLive(t *testing.T, site models.Domain, parked ...models.Domain) uuid.UUID {
	t.Helper()
	static := models.StaticDocumentRoot(site.Name)
	domains := repo.NewDomainRepo(f.db)
	for _, p := range parked {
		require.NoError(t, domains.SetAliasTarget(t.Context(), p.ID, &site.ID, static))
	}
	require.NoError(t, domains.SetDocumentRoot(t.Context(), site.ID, static))
	row := f.staticRow(t, site.ID)
	require.NotNil(t, row, "the site must be turned on first")
	previous := site.DocumentRoot
	release := uuid.New()
	row.PreviousDocumentRoot = &previous
	row.ActiveRelease = &release
	row.Confirmed = true
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), row))
	return release
}

func staticSitePath(id uuid.UUID) string { return "/domains/" + id.String() + "/static-site" }

func decodeStaticStatus(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var st map[string]any
	decodeData(t, rec.Body.Bytes(), &st)
	return st
}

func TestStaticSiteTurnOnChangesNothingOnTheNode(t *testing.T) {
	f := setupStaticSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, f.site.DocumentRoot, &f.site.ID)

	rec := f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{}`)
	requireStatus(t, rec, http.StatusOK)
	st := decodeStaticStatus(t, rec)
	assert.Equal(t, true, st["enabled"])
	assert.Equal(t, models.StaticSPAModeAuto, st["spa_mode"])
	assert.Equal(t, f.site.DocumentRoot, st["document_root"])

	row := f.staticRow(t, f.site.ID)
	require.NotNil(t, row)
	assert.Nil(t, row.PreviousDocumentRoot, "turning on switches nothing")
	assert.Nil(t, row.ActiveRelease)
	assert.Equal(t, f.site.DocumentRoot, f.domain(t, f.site.ID).DocumentRoot)
	assert.Equal(t, f.site.DocumentRoot, f.domain(t, parked.ID).DocumentRoot)
	assert.Empty(t, f.agent.takeCalls(), "turning on sends nothing to the node")

	// Without a live version a new mode is only stored.
	rec = f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{"spa":"on"}`)
	requireStatus(t, rec, http.StatusOK)
	assert.Equal(t, models.StaticSPAModeOn, decodeStaticStatus(t, rec)["spa_mode"])
	assert.Equal(t, models.StaticSPAModeOn, f.staticRow(t, f.site.ID).SPAMode)
	assert.Empty(t, f.agent.takeCalls())

	// With a live version the site goes first and its parked domain after.
	f.makeLive(t, f.site, parked)
	rec = f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{"spa":"off"}`)
	requireStatus(t, rec, http.StatusOK)
	row = f.staticRow(t, f.site.ID)
	assert.Equal(t, models.StaticSPAModeOff, row.SPAMode)
	require.NotNil(t, row.PreviousDocumentRoot, "a mode change keeps the rest of the row")
	assert.Equal(t, f.site.DocumentRoot, *row.PreviousDocumentRoot)
	static := models.StaticDocumentRoot(f.site.Name)
	assert.Equal(t, []string{
		"UPDATE " + f.site.Name + " root=" + static + " static=" + f.site.Name + "/off",
		"UPDATE " + parked.Name + " root=" + static + " static=" + f.site.Name + "/off",
	}, f.agent.takeCalls())

	// The same mode again pushes nothing.
	requireStatus(t, f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{"spa":"off"}`), http.StatusOK)
	assert.Empty(t, f.agent.takeCalls())

	rec = f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{"spa":"sometimes"}`)
	requireStatus(t, rec, http.StatusUnprocessableEntity)
	requireErrorCode(t, rec.Body.Bytes(), "invalid_spa_mode")
}

func TestStaticSiteRefusesDomainsThatCannotHaveOne(t *testing.T) {
	f := setupStaticSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, "public_html", nil)
	sub := f.addDomain(t, models.DomainTypeSubdomain, "public_html/sub", nil)

	for _, d := range []models.Domain{parked, sub} {
		rec := f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`)
		requireStatus(t, rec, http.StatusUnprocessableEntity)
		requireErrorCode(t, rec.Body.Bytes(), "domain_not_eligible")
		assert.Nil(t, f.staticRow(t, d.ID))
	}

	f.beat(t, nil, time.Now())
	rec := f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{}`)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "node_unsupported")

	f.beat(t, []string{models.StaticSitesCapability}, time.Now().Add(-time.Hour))
	rec = f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{}`)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "node_unsupported")
	assert.Nil(t, f.staticRow(t, f.site.ID))
}

func TestStaticSiteRefusesADomainWithAnApplication(t *testing.T) {
	f := setupStaticSite(t)
	insertApp := func(t *testing.T, d models.Domain, sub *uuid.UUID, installPath string) {
		t.Helper()
		_, err := f.db.ExecContext(t.Context(), `INSERT INTO installed_apps
			(account_id, domain_id, subdomain_id, app_slug, app_version, install_path, status)
			VALUES ($1, $2, $3, 'blog', '1.0', $4, 'ready')`, f.accountID, d.ID, sub, installPath)
		require.NoError(t, err)
	}
	// A WordPress install leaves a databases row of the domain, and no
	// installed_apps row; age sets how long ago it was made.
	insertWordPress := func(t *testing.T, d models.Domain, installPath string, age time.Duration) {
		t.Helper()
		name := "wp_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
		_, err := f.db.ExecContext(t.Context(), `INSERT INTO databases
			(account_id, domain_id, install_path, name, engine, username, created_at)
			VALUES ($1, $2, $3, $4, 'mariadb', $4, NOW() - make_interval(secs => $5))`,
			f.accountID, d.ID, installPath, name, age.Seconds())
		require.NoError(t, err)
	}
	const old = time.Hour

	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, d models.Domain, folder string)
		status  int
		code    string
	}{
		{"app at the root", func(t *testing.T, d models.Domain, _ string) { insertApp(t, d, nil, "") },
			http.StatusConflict, "domain_has_app"},
		{"app in a sub-path", func(t *testing.T, d models.Domain, _ string) { insertApp(t, d, nil, "/shop") },
			http.StatusConflict, "domain_has_app"},
		{"WordPress at the root", func(t *testing.T, d models.Domain, folder string) {
			insertWordPress(t, d, "", old)
			f.agent.addFile(folder + "/wp-config.php")
		}, http.StatusConflict, "domain_has_app"},
		{"WordPress in a sub-path", func(t *testing.T, d models.Domain, folder string) {
			insertWordPress(t, d, "/blog", old)
			f.agent.addFile(folder + "/index.html")
			f.agent.addFile(folder + "/blog/wp-config.php")
		}, http.StatusConflict, "domain_has_app"},
		{"WordPress uploaded by hand", func(t *testing.T, _ models.Domain, folder string) {
			f.agent.addFile(folder + "/wp-config.php")
		}, http.StatusConflict, "domain_has_app"},
		{"WordPress still being installed", func(t *testing.T, d models.Domain, folder string) {
			insertWordPress(t, d, "", 0)
			f.agent.addFile(folder + "/index.html")
		}, http.StatusConflict, "domain_has_app"},
		{"app on a subdomain", func(t *testing.T, d models.Domain, folder string) {
			sub := &models.Subdomain{DomainID: d.ID, AccountID: f.accountID, Prefix: "app",
				DocumentRoot: folder + "/app", Status: models.DomainStatusActive}
			require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))
			insertApp(t, d, &sub.ID, "")
		}, http.StatusOK, ""},
		{"WordPress whose files are gone", func(t *testing.T, d models.Domain, folder string) {
			insertWordPress(t, d, "/blog", old)
			f.agent.addFile(folder + "/index.html")
		}, http.StatusOK, ""},
		{"WordPress whose folder is gone", func(t *testing.T, d models.Domain, _ string) {
			insertWordPress(t, d, "/old/blog", old)
		}, http.StatusOK, ""},
		{"node that does not answer", func(t *testing.T, _ models.Domain, _ string) {
			f.agent.set(func(a *staticSiteAgent) { a.browseErr = status.Error(codes.Unavailable, "down") })
		}, http.StatusServiceUnavailable, "node_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { f.agent.set(func(a *staticSiteAgent) { a.browseErr = nil }) })
			folder := "sites-" + uuid.NewString()[:8]
			// An absolute root in the home, as the panel stores it.
			d := f.addDomain(t, models.DomainTypeAddon, f.home+"/"+folder, nil)
			f.agent.addFile(folder + "/index.php")
			tc.prepare(t, d, folder)

			rec := f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`)
			requireStatus(t, rec, tc.status)
			if tc.code != "" {
				requireErrorCode(t, rec.Body.Bytes(), tc.code)
			}
			assert.Equal(t, tc.status == http.StatusOK, f.staticRow(t, d.ID) != nil)
		})
	}
}

func TestStaticSiteKeepsApplicationsAndFoldersAway(t *testing.T) {
	f := setupStaticSite(t)
	sub := &models.Subdomain{DomainID: f.site.ID, AccountID: f.accountID, Prefix: "shop",
		DocumentRoot: "public_html/shop", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))
	requireStatus(t, f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{}`), http.StatusOK)

	noDB := "static-nodb-" + uuid.NewString()[:8]
	m := makeNoDBManifest(noDB)
	m.Slug = noDB
	seedInstallCatalogEntry(t, f.db, noDB, m, true)
	withDB := "static-db-" + uuid.NewString()[:8]
	m = makeDBManifest(withDB)
	m.Slug = withDB
	seedInstallCatalogEntry(t, f.db, withDB, m, true)
	databases := func() int {
		var n int
		require.NoError(t, f.db.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM databases WHERE account_id=$1`, f.accountID).Scan(&n))
		return n
	}
	inputs := map[string]string{"site_title": "Static"}

	for _, slug := range []string{noDB, withDB} {
		rec := doInstall(t, f.router, f.token, f.site.ID.String(), slug, installBody(inputs, "/app", "small"))
		requireStatus(t, rec, http.StatusConflict)
		requireErrorCode(t, rec.Body.Bytes(), "static_site_enabled")
	}
	rec := f.do(t, http.MethodPost, "/domains/"+f.site.ID.String()+"/install/wordpress", mustJSON(t, map[string]string{
		"title": "Blog", "admin_user": "admin", "admin_email": "admin@example.test", "admin_password": "long-enough-1",
	}))
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "static_site_enabled")
	assert.Zero(t, f.agent.installCount(), "a refused install never reaches the node")
	assert.Zero(t, databases(), "a refused install leaves no database")

	rec = doJSON(t, f.router, f.token, http.MethodPost, "/subdomains/"+sub.ID.String()+"/apps/"+noDB+"/install",
		mustJSON(t, map[string]any{"inputs": inputs, "sizing_level": "small"}))
	requireStatus(t, rec, http.StatusAccepted)
	assert.Equal(t, 1, f.agent.installCount())

	rec = f.do(t, http.MethodPatch, "/domains/"+f.site.ID.String()+"/document-root", `{"document_root":"public_html/new"}`)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "static_site_enabled")
	assert.Equal(t, f.site.DocumentRoot, f.domain(t, f.site.ID).DocumentRoot)
}

// An install and turning the feature on, started together on one domain:
// whichever takes the account lock first wins, and the other is refused.
func TestStaticSiteAndAnInstallNeverBothSucceed(t *testing.T) {
	f := setupStaticSite(t)
	slug := "static-race-" + uuid.NewString()[:8]
	m := makeNoDBManifest(slug)
	m.Slug = slug
	seedInstallCatalogEntry(t, f.db, slug, m, true)

	outcomes := map[string]int{}
	for round := range 10 {
		// A slower node in later rounds lets the install get ahead.
		f.agent.set(func(a *staticSiteAgent) { a.browseDelay = time.Duration(round) * 2 * time.Millisecond })
		folder := fmt.Sprintf("race-%d-%s", round, uuid.NewString()[:8])
		d := f.addDomain(t, models.DomainTypeAddon, folder, nil)
		f.agent.addFile(folder + "/index.html")

		var install, enable int
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			install = doInstall(t, f.router, f.token, d.ID.String(), slug,
				installBody(map[string]string{"site_title": "Race"}, "", "small")).Code
		}()
		go func() {
			defer wg.Done()
			<-start
			enable = f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`).Code
		}()
		close(start)
		wg.Wait()

		var apps int
		require.NoError(t, f.db.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM installed_apps WHERE domain_id=$1`, d.ID).Scan(&apps))
		on := f.staticRow(t, d.ID) != nil
		switch {
		case install == http.StatusAccepted && enable == http.StatusConflict:
			outcomes["install"]++
			assert.Equal(t, 1, apps)
			assert.False(t, on)
		case enable == http.StatusOK && install == http.StatusConflict:
			outcomes["static"]++
			assert.Zero(t, apps)
			assert.True(t, on)
		default:
			t.Fatalf("round %d: install %d, turning on %d: exactly one must succeed", round, install, enable)
		}
	}
	t.Logf("winners: %v", outcomes)
}

func TestStaticSiteTurnOffRestoresThePreviousRoot(t *testing.T) {
	for _, tc := range []struct {
		name           string
		query          string
		removeErr      error
		wantRemoveCall bool
		wantDeleted    bool
	}{
		{"versions kept", "", nil, false, false},
		{"versions deleted", "?delete_releases=true", nil, true, true},
		{"versions that could not be deleted", "?delete_releases=true", status.Error(codes.FailedPrecondition, "busy"), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupStaticSite(t)
			// A root spelled in a way only a byte for byte restore keeps.
			original := f.home + "//public_html/"
			require.NoError(t, repo.NewDomainRepo(f.db).SetDocumentRoot(t.Context(), f.site.ID, original))
			f.site.DocumentRoot = original
			follower := f.addDomain(t, models.DomainTypeParked, "public_html", &f.site.ID)
			loner := f.addDomain(t, models.DomainTypeParked, "elsewhere", nil)
			requireStatus(t, f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{}`), http.StatusOK)
			f.makeLive(t, f.site, follower)

			deploys := repo.NewStaticDeployRepo(f.db)
			open := openStaticDeploy(t, f, models.StaticDeploySourceSession)
			applying := openStaticDeploy(t, f, models.StaticDeploySourceSession)
			_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='applying',
				finish_seq=nextval('static_deploys_finish_seq'), finished_at=NOW() WHERE id=$1`, applying.ID)
			require.NoError(t, err)
			live := openStaticDeploy(t, f, models.StaticDeploySourceSession)
			_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='active',
				finish_seq=nextval('static_deploys_finish_seq'), finished_at=NOW() WHERE id=$1`, live.ID)
			require.NoError(t, err)
			row := f.staticRow(t, f.site.ID)
			row.ActiveRelease = &live.ID
			require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), row))
			f.agent.set(func(a *staticSiteAgent) { a.removeSiteErr = tc.removeErr })
			f.agent.takeCalls()

			rec := f.do(t, http.MethodDelete, staticSitePath(f.site.ID)+tc.query, "")
			requireStatus(t, rec, http.StatusOK)
			var got struct {
				ReleasesDeleted bool `json:"releases_deleted"`
			}
			decodeData(t, rec.Body.Bytes(), &got)
			assert.Equal(t, tc.wantDeleted, got.ReleasesDeleted)

			assert.Nil(t, f.staticRow(t, f.site.ID))
			site := f.domain(t, f.site.ID)
			assert.Equal(t, original, site.DocumentRoot, "the previous root comes back byte for byte")
			p := f.domain(t, follower.ID)
			assert.Equal(t, original, p.DocumentRoot)
			require.NotNil(t, p.AliasTargetDomainID, "the parked domain keeps following its site")
			assert.Equal(t, f.site.ID, *p.AliasTargetDomainID)
			assert.Equal(t, "elsewhere", f.domain(t, loner.ID).DocumentRoot)

			for _, id := range []uuid.UUID{open.ID, applying.ID} {
				d, err := deploys.FindByID(t.Context(), id)
				require.NoError(t, err)
				assert.Equal(t, models.StaticDeployFailed, d.State)
				assert.Equal(t, "site_removed", d.ErrorCode)
			}
			kept, err := deploys.FindByID(t.Context(), live.ID)
			require.NoError(t, err)
			if tc.wantDeleted {
				assert.Equal(t, models.StaticDeployRemoved, kept.State, "deleted versions are recorded as removed")
			} else {
				assert.Equal(t, models.StaticDeployKept, kept.State, "the live version is kept for a later turn on")
			}

			// The parked domain stops naming the site before the site
			// stops being static; the versions go only after both.
			want := []string{
				"UPDATE " + follower.Name + " root=" + original,
				"UPDATE " + f.site.Name + " root=" + original,
			}
			if tc.wantRemoveCall {
				want = append(want, "RemoveSite "+f.site.Name)
			}
			assert.Equal(t, want, f.agent.takeCalls())

			// Off again: nothing left to restore or push.
			requireStatus(t, f.do(t, http.MethodDelete, staticSitePath(f.site.ID), ""), http.StatusOK)
			assert.Empty(t, f.agent.takeCalls())
			assert.Equal(t, original, f.domain(t, f.site.ID).DocumentRoot)
		})
	}
}

func TestStaticSiteTurnOffBeforeAnyDeploy(t *testing.T) {
	f := setupStaticSite(t)
	requireStatus(t, f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{}`), http.StatusOK)
	requireStatus(t, f.do(t, http.MethodDelete, staticSitePath(f.site.ID), ""), http.StatusOK)
	assert.Nil(t, f.staticRow(t, f.site.ID))
	assert.Equal(t, f.site.DocumentRoot, f.domain(t, f.site.ID).DocumentRoot)
	assert.Empty(t, f.agent.takeCalls(), "a site never switched needs no push")
}

func openStaticDeploy(t *testing.T, f *staticSiteFixture, source string) *models.StaticDeploy {
	t.Helper()
	hash := sha256.Sum256([]byte(uuid.NewString()))
	d := &models.StaticDeploy{
		DomainID: f.site.ID, AccountID: f.accountID, TicketHash: hash[:],
		TicketExpiresAt: time.Now().Add(time.Hour), StatusExpiresAt: time.Now().Add(24 * time.Hour),
		Source: source, Note: "note",
	}
	require.NoError(t, repo.NewStaticDeployRepo(f.db).Insert(t.Context(), d))
	return d
}

func TestStaticSiteStatus(t *testing.T) {
	f := setupStaticSite(t)
	get := func(t *testing.T, id uuid.UUID) map[string]any {
		t.Helper()
		rec := f.do(t, http.MethodGet, staticSitePath(id), "")
		requireStatus(t, rec, http.StatusOK)
		return decodeStaticStatus(t, rec)
	}
	limits := map[string]any{"archive_bytes": float64(536870912), "extracted_bytes": float64(2147483648),
		"entries": float64(50000), "slice_bytes": float64(16777216)}

	// Folder shared with the site but no recorded target: listed so the
	// customer can link it. One that follows already, or serves another
	// folder, is not.
	unlinked := f.addDomain(t, models.DomainTypeParked, "public_html", nil)
	f.addDomain(t, models.DomainTypeParked, f.site.DocumentRoot, &f.site.ID)
	f.addDomain(t, models.DomainTypeParked, "other", nil)

	t.Run("off", func(t *testing.T) {
		assert.Equal(t, map[string]any{
			"available": true, "enabled": false, "spa_mode": "auto", "document_root": f.site.DocumentRoot,
			"live": nil, "settings": nil, "warning": "", "limits": limits,
			"unlinked_parked": []any{unlinked.Name},
		}, get(t, f.site.ID))
	})

	t.Run("every domain answers", func(t *testing.T) {
		st := get(t, unlinked.ID)
		assert.Equal(t, false, st["enabled"])
		assert.Equal(t, []any{}, st["unlinked_parked"])
	})

	requireStatus(t, f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{"spa":"on"}`), http.StatusOK)
	release := openStaticDeploy(t, f, models.StaticDeploySourceSession)
	created := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	f.agent.set(func(a *staticSiteAgent) {
		a.getSite = &agentv1.GetSiteResponse{
			Live:        &agentv1.SiteRelease{Id: release.ID.String(), CreatedAt: timestamppb.New(created), Files: 12, Bytes: 90210, Live: true},
			VhostLoaded: true,
			Settings: &agentv1.SiteSettings{Spa: true, SpaSource: "file", NotFound: "404.html",
				Redirects: 3, HeaderRules: 1, HasFile: true},
		}
		a.releases = []*agentv1.SiteRelease{proto.CloneOf(a.getSite.Live)}
		// A site that serves none has no live version in the node's list.
		a.releases[0].Live = false
	})

	// The node's link names a version before one is served, and after the
	// site was turned off and on again.
	t.Run("a link without a live version", func(t *testing.T) {
		st := get(t, f.site.ID)
		assert.Nil(t, st["live"])
		assert.NotNil(t, st["settings"])
		var listed []map[string]any
		rec := f.do(t, http.MethodGet, staticReleasesPath(f.site.ID), "")
		requireStatus(t, rec, http.StatusOK)
		decodeData(t, rec.Body.Bytes(), &listed)
		require.Len(t, listed, 1)
		assert.Equal(t, false, listed[0]["live"], "the list says the same")
	})

	row := f.staticRow(t, f.site.ID)
	row.ActiveRelease, row.Confirmed = &release.ID, true
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), row))
	t.Run("live", func(t *testing.T) {
		st := get(t, f.site.ID)
		assert.Equal(t, true, st["enabled"])
		assert.Equal(t, "on", st["spa_mode"])
		assert.Equal(t, map[string]any{"id": release.ID.String(), "created_at": "2026-12-15T10:00:00Z",
			"files": float64(12), "bytes": float64(90210), "note": "note"}, st["live"])
		assert.Equal(t, map[string]any{"spa": map[string]any{"value": true, "source": "file"},
			"not_found": "404.html", "redirects": float64(3), "header_rules": float64(1), "has_file": true}, st["settings"])
		assert.Equal(t, "", st["warning"])
	})

	t.Run("the note of another domain's deploy is not shown", func(t *testing.T) {
		other := setupStaticSite(t)
		foreign := openStaticDeploy(t, other, models.StaticDeploySourceSession)
		f.agent.set(func(a *staticSiteAgent) { a.getSite.Live.Id = foreign.ID.String() })
		t.Cleanup(func() { f.agent.set(func(a *staticSiteAgent) { a.getSite.Live.Id = release.ID.String() }) })
		live, ok := get(t, f.site.ID)["live"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "", live["note"])

		rec := other.do(t, http.MethodGet, staticSitePath(f.site.ID), "")
		requireStatus(t, rec, http.StatusNotFound)
		requireErrorCode(t, rec.Body.Bytes(), "domain_not_found")
	})

	t.Run("node that does not answer", func(t *testing.T) {
		f.agent.set(func(a *staticSiteAgent) { a.getSiteErr = status.Error(codes.Unavailable, "down") })
		t.Cleanup(func() { f.agent.set(func(a *staticSiteAgent) { a.getSiteErr = nil }) })
		st := get(t, f.site.ID)
		assert.Nil(t, st["live"])
		assert.Nil(t, st["settings"])
		assert.Equal(t, "node_unavailable", st["warning"])
		assert.Equal(t, true, st["enabled"])
	})

	t.Run("stale heartbeat", func(t *testing.T) {
		f.beat(t, []string{models.StaticSitesCapability}, time.Now().Add(-time.Hour))
		t.Cleanup(func() { f.beat(t, []string{models.StaticSitesCapability}, time.Now()) })
		assert.Equal(t, false, get(t, f.site.ID)["available"])
	})

	t.Run("deleted domain", func(t *testing.T) {
		gone := f.addDomain(t, models.DomainTypeAddon, "gone", nil)
		require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), gone.ID))
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			rec := f.do(t, method, staticSitePath(gone.ID), `{}`)
			requireStatus(t, rec, http.StatusNotFound)
			requireErrorCode(t, rec.Body.Bytes(), "domain_not_found")
		}
	})
}

// Parked domains that could follow the site are listed by name.
func TestStaticSiteUnlinkedParkedAreSorted(t *testing.T) {
	f := setupStaticSite(t)
	var names []string
	for range 3 {
		names = append(names, f.addDomain(t, models.DomainTypeParked, "public_html/", nil).Name)
	}
	sort.Strings(names)
	rec := f.do(t, http.MethodGet, staticSitePath(f.site.ID), "")
	requireStatus(t, rec, http.StatusOK)
	var st struct {
		UnlinkedParked []string `json:"unlinked_parked"`
	}
	decodeData(t, rec.Body.Bytes(), &st)
	assert.Equal(t, names, st.UnlinkedParked)
}

func seedNoDBApp(t *testing.T, f *staticSiteFixture, prefix string) string {
	t.Helper()
	slug := prefix + "-" + uuid.NewString()[:8]
	m := makeNoDBManifest(slug)
	m.Slug = slug
	seedInstallCatalogEntry(t, f.db, slug, m, true)
	return slug
}

func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRowContext(t.Context(), query, args...).Scan(&n))
	return n
}

// The install row is stored, under the account lock, before the node is
// asked; the node is asked with the lock released, and the job id is
// stored after. A subdomain install takes no account lock at all.
func TestStaticSiteInstallCallsTheNodeOutsideTheAccountLock(t *testing.T) {
	f := setupStaticSite(t)
	slug := seedNoDBApp(t, f, "static-lock")
	sub := &models.Subdomain{DomainID: f.site.ID, AccountID: f.accountID, Prefix: "lock",
		DocumentRoot: "public_html/lock", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))

	var (
		lockErr error
		seen    *models.InstalledApp
	)
	f.agent.set(func(a *staticSiteAgent) {
		a.onInstall = func() {
			tx, err := f.db.BeginTx(t.Context(), nil)
			if err != nil {
				lockErr = err
				return
			}
			defer func() { _ = tx.Rollback() }()
			_, lockErr = tx.ExecContext(t.Context(), `SELECT 1 FROM accounts WHERE id=$1 FOR UPDATE NOWAIT`, f.accountID)
			seen, _ = repo.NewInstalledAppRepo(f.db).FindByDomainPath(t.Context(), f.site.ID, "/app")
		}
	})
	rec := doInstall(t, f.router, f.token, f.site.ID.String(), slug, installBody(map[string]string{"site_title": "Lock"}, "/app", "small"))
	requireStatus(t, rec, http.StatusAccepted)
	require.NoError(t, lockErr, "the node is asked with the account lock released")
	require.NotNil(t, seen, "the row is stored before the node is asked")
	assert.Equal(t, "installing", seen.Status)
	assert.Empty(t, seen.AgentJobID)
	stored, err := repo.NewInstalledAppRepo(f.db).FindByDomainPath(t.Context(), f.site.ID, "/app")
	require.NoError(t, err)
	assert.Equal(t, "job-1", stored.AgentJobID)

	f.agent.set(func(a *staticSiteAgent) { a.onInstall = nil })
	lock, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = lock.Rollback() }()
	// FOR NO KEY UPDATE waits for and blocks the account lock (FOR UPDATE)
	// but not the foreign key checks of an insert, so only a request that
	// takes the account lock waits here.
	_, err = lock.ExecContext(t.Context(), `SELECT 1 FROM accounts WHERE id=$1 FOR NO KEY UPDATE`, f.accountID)
	require.NoError(t, err)
	done := make(chan int, 1)
	go func() {
		done <- doJSON(t, f.router, f.token, http.MethodPost, "/subdomains/"+sub.ID.String()+"/apps/"+slug+"/install",
			mustJSON(t, map[string]any{"inputs": map[string]string{"site_title": "Sub"}, "sizing_level": "small"})).Code
	}()
	select {
	case code := <-done:
		assert.Equal(t, http.StatusAccepted, code)
	case <-time.After(15 * time.Second):
		_ = lock.Rollback()
		<-done
		t.Fatal("a subdomain install waited for the account lock")
	}
}

// A node that refuses the install answers as before, leaves no row and no
// database behind, and neither the next try nor turning static hosting
// on is blocked.
func TestStaticSiteInstallRefusedByTheNodeLeavesNothing(t *testing.T) {
	f := setupStaticSite(t)
	noDB := seedNoDBApp(t, f, "static-refused")
	withDB := "static-refused-db-" + uuid.NewString()[:8]
	m := makeDBManifest(withDB)
	m.Slug = withDB
	seedInstallCatalogEntry(t, f.db, withDB, m, true)
	folder := "refused-" + uuid.NewString()[:8]
	d := f.addDomain(t, models.DomainTypeAddon, folder, nil)
	f.agent.addFile(folder + "/index.html")
	inputs := map[string]string{"site_title": "Refused"}

	f.agent.set(func(a *staticSiteAgent) { a.installErr = status.Error(codes.FailedPrecondition, "disk full") })
	for _, slug := range []string{noDB, withDB} {
		rec := doInstall(t, f.router, f.token, d.ID.String(), slug, installBody(inputs, "/app", "small"))
		requireStatus(t, rec, http.StatusBadGateway)
		requireErrorCode(t, rec.Body.Bytes(), "install_failed")
	}
	assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM installed_apps WHERE domain_id=$1`, d.ID))
	assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM databases WHERE domain_id=$1`, d.ID),
		"the database made for the refused install goes too")

	requireStatus(t, f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`), http.StatusOK)
	requireStatus(t, f.do(t, http.MethodDelete, staticSitePath(d.ID), ""), http.StatusOK)

	f.agent.set(func(a *staticSiteAgent) { a.installErr = nil })
	rec := doInstall(t, f.router, f.token, d.ID.String(), noDB, installBody(inputs, "/app", "small"))
	requireStatus(t, rec, http.StatusAccepted)
}

// A row the panel stored but never gave a job id, because it stopped
// before asking the node, could not store the answer, or got no clear
// answer, ends as unconfirmed after the node's own limit on an install: in the
// status poll, and when it is uninstalled. Until then uninstall refuses
// it, since the install may still write its files. Whatever its state,
// the row keeps static hosting off until it is uninstalled.
func TestStaticSiteInstallWithoutJobIDUntilUninstalled(t *testing.T) {
	f := setupStaticSite(t)
	insert := func(d models.Domain, installPath string, age time.Duration) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		require.NoError(t, f.db.QueryRowContext(t.Context(), `INSERT INTO installed_apps
			(account_id, domain_id, app_slug, app_version, install_path, status, created_at)
			VALUES ($1, $2, 'blog', '1.0', $3, 'installing', NOW() - make_interval(secs => $4)) RETURNING id`,
			f.accountID, d.ID, installPath, age.Seconds()).Scan(&id))
		return id
	}
	age := func(id uuid.UUID, by time.Duration) {
		t.Helper()
		_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET created_at = NOW() - make_interval(secs => $2) WHERE id=$1`,
			id, by.Seconds())
		require.NoError(t, err)
	}
	poll := func(d models.Domain, id uuid.UUID) string {
		t.Helper()
		rec := f.do(t, http.MethodGet, "/domains/"+d.ID.String()+"/apps/installs/"+id.String(), "")
		requireStatus(t, rec, http.StatusOK)
		var row models.InstalledApp
		decodeData(t, rec.Body.Bytes(), &row)
		return row.Status
	}
	uninstall := func(d models.Domain, id uuid.UUID) *httptest.ResponseRecorder {
		t.Helper()
		return f.do(t, http.MethodDelete, "/domains/"+d.ID.String()+"/apps/installs/"+id.String(), "")
	}
	late := models.InstallStartTimeout + time.Minute
	assert.Greater(t, models.InstallStartTimeout, 15*time.Minute, "the node may run an install for 15 minutes")

	assert.Equal(t, "installing", poll(f.site, insert(f.site, "/young", 10*time.Second)))
	assert.Equal(t, "installing", poll(f.site, insert(f.site, "/mid", 10*time.Minute)))
	assert.Equal(t, "unconfirmed", poll(f.site, insert(f.site, "/old", late)))

	folder := "abandoned-" + uuid.NewString()[:8]
	d := f.addDomain(t, models.DomainTypeAddon, folder, nil)
	f.agent.addFile(folder + "/index.html")
	id := insert(d, "", 10*time.Second)
	rec := f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "domain_has_app")

	rec = uninstall(d, id)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "install_in_progress")

	// Past the limit, nobody polled: turning on still refuses, and the
	// row is left as it is.
	age(id, late)
	rec = f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`)
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "domain_has_app")
	poll(d, id) // ends it
	rec = f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`)
	// An ended row still counts until it is uninstalled.
	requireStatus(t, rec, http.StatusConflict)
	requireErrorCode(t, rec.Body.Bytes(), "domain_has_app")

	requireStatus(t, uninstall(d, id), http.StatusOK)
	requireStatus(t, f.do(t, http.MethodPut, staticSitePath(d.ID), `{}`), http.StatusOK)
}

// Uninstall ends a row past the limit itself, for a customer who never
// polled; a row with a job id is uninstalled once the node says how it ended.
func TestStaticSiteUninstallEndsAnInstallPastItsLimit(t *testing.T) {
	f := setupStaticSite(t)
	insert := func(path, job string, age time.Duration) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		require.NoError(t, f.db.QueryRowContext(t.Context(), `INSERT INTO installed_apps
			(account_id, domain_id, app_slug, app_version, install_path, status, agent_job_id, created_at)
			VALUES ($1, $2, 'blog', '1.0', $3, 'installing', NULLIF($4, ''), NOW() - make_interval(secs => $5)) RETURNING id`,
			f.accountID, f.site.ID, path, job, age.Seconds()).Scan(&id))
		return id
	}
	for _, id := range []uuid.UUID{
		insert("/late", "", models.InstallStartTimeout+time.Minute),
		insert("/running", "job-9", time.Second),
	} {
		rec := f.do(t, http.MethodDelete, "/domains/"+f.site.ID.String()+"/apps/installs/"+id.String(), "")
		requireStatus(t, rec, http.StatusOK)
	}
	assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM installed_apps WHERE domain_id=$1`, f.site.ID))
}

// Deleting the versions after turning off deletes only what existed when
// the site was turned off, and nothing once it is on again.
func TestStaticSiteDeleteReleasesOnlyOfTheTurnedOffSite(t *testing.T) {
	for _, tc := range []struct {
		name      string
		turnOnToo bool
	}{
		{"a new deploy meanwhile", false},
		{"turned on again meanwhile", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupStaticSite(t)
			requireStatus(t, f.do(t, http.MethodPut, staticSitePath(f.site.ID), `{}`), http.StatusOK)
			f.makeLive(t, f.site)
			finish := func(id uuid.UUID, state string) {
				_, err := f.db.ExecContext(context.WithoutCancel(t.Context()), `UPDATE static_deploys SET state=$2,
					finish_seq=nextval('static_deploys_finish_seq'), finished_at=NOW() WHERE id=$1`, id, state)
				require.NoError(t, err)
			}
			live := openStaticDeploy(t, f, models.StaticDeploySourceSession)
			finish(live.ID, models.StaticDeployActive)
			var later uuid.UUID
			// The site's push comes after the commit and before RemoveSite.
			f.agent.set(func(a *staticSiteAgent) {
				a.onPush = func(call string) {
					if !strings.HasPrefix(call, "UPDATE "+f.site.Name+" ") {
						return
					}
					if tc.turnOnToo {
						require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(context.WithoutCancel(t.Context()),
							&models.StaticSite{DomainID: f.site.ID, SPAMode: models.StaticSPAModeAuto}))
					}
					d := openStaticDeploy(t, f, models.StaticDeploySourceSession)
					finish(d.ID, models.StaticDeployKept)
					later = d.ID
				}
			})
			f.agent.takeCalls()

			rec := f.do(t, http.MethodDelete, staticSitePath(f.site.ID)+"?delete_releases=true", "")
			requireStatus(t, rec, http.StatusOK)
			var got struct {
				ReleasesDeleted bool `json:"releases_deleted"`
			}
			decodeData(t, rec.Body.Bytes(), &got)
			require.NotEqual(t, uuid.Nil, later)
			deploys := repo.NewStaticDeployRepo(f.db)
			old, err := deploys.FindByID(t.Context(), live.ID)
			require.NoError(t, err)
			fresh, err := deploys.FindByID(t.Context(), later)
			require.NoError(t, err)
			assert.Equal(t, models.StaticDeployKept, fresh.State, "a version made after turning off is not marked removed")
			calls := f.agent.takeCalls()
			if tc.turnOnToo {
				assert.False(t, got.ReleasesDeleted)
				assert.NotContains(t, calls, "RemoveSite "+f.site.Name, "a site on again keeps its versions")
				assert.Equal(t, models.StaticDeployKept, old.State)
			} else {
				assert.True(t, got.ReleasesDeleted)
				assert.Contains(t, calls, "RemoveSite "+f.site.Name)
				assert.Equal(t, models.StaticDeployRemoved, old.State)
			}
		})
	}
}

func seedDBApp(t *testing.T, f *staticSiteFixture, prefix string) string {
	t.Helper()
	slug := prefix + "-" + uuid.NewString()[:8]
	m := makeDBManifest(slug)
	m.Slug = slug
	seedInstallCatalogEntry(t, f.db, slug, m, true)
	return slug
}

// What happens to an install depends on whether the node may have started
// it. A clear refusal leaves nothing; an answer that does not say keeps
// the row, without a job id, and its database, as an install in progress,
// until it ends after InstallStartTimeout and is uninstalled.
func TestStaticSiteInstallKeepsWhatTheNodeMayHaveStarted(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(f *staticSiteFixture)
		kept    bool
	}{
		{"clear refusal", func(f *staticSiteFixture) {
			f.agent.set(func(a *staticSiteAgent) { a.installErr = status.Error(codes.InvalidArgument, "bad input") })
		}, false},
		{"accepted, then no answer in time", func(f *staticSiteFixture) {
			t.Cleanup(account.SetInstallCallTimeout(200 * time.Millisecond))
			f.agent.set(func(a *staticSiteAgent) { a.onInstall = func() { time.Sleep(time.Second) } })
		}, true},
		{"connection dropped after accepting", func(f *staticSiteFixture) {
			f.agent.set(func(a *staticSiteAgent) {
				a.onInstall = func() {
					go f.server.Stop()
					time.Sleep(500 * time.Millisecond)
				}
			})
		}, true},
		{"error the node does not explain", func(f *staticSiteFixture) {
			f.agent.set(func(a *staticSiteAgent) { a.installErr = errors.New("something broke") })
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupStaticSite(t)
			slug := seedDBApp(t, f, "static-unclear")
			tc.prepare(f)

			rec := doInstall(t, f.router, f.token, f.site.ID.String(), slug, installBody(map[string]string{"site_title": "Unclear"}, "/app", "small"))
			rows := countRows(t, f.db, `SELECT COUNT(*) FROM installed_apps WHERE domain_id=$1`, f.site.ID)
			dbs := countRows(t, f.db, `SELECT COUNT(*) FROM databases WHERE domain_id=$1`, f.site.ID)
			if !tc.kept {
				requireStatus(t, rec, http.StatusBadGateway)
				requireErrorCode(t, rec.Body.Bytes(), "install_failed")
				assert.Zero(t, rows)
				assert.Zero(t, dbs)
				return
			}
			requireStatus(t, rec, http.StatusAccepted)
			var row models.InstalledApp
			decodeData(t, rec.Body.Bytes(), &row)
			assert.Equal(t, "installing", row.Status)
			assert.Empty(t, row.AgentJobID)
			assert.Equal(t, 1, rows)
			assert.Equal(t, 1, dbs, "the database stays with the row")
			stored, err := repo.NewInstalledAppRepo(f.db).FindByID(t.Context(), row.ID)
			require.NoError(t, err)
			assert.Empty(t, stored.AgentJobID)
		})
	}
}

// A node that cannot be reached was never asked: nothing is kept.
func TestStaticSiteInstallOnANodeThatCannotBeReached(t *testing.T) {
	f := setupStaticSite(t)
	slug := seedNoDBApp(t, f, "static-dial")
	f.failDial.Store(true)
	rec := doInstall(t, f.router, f.token, f.site.ID.String(), slug, installBody(map[string]string{"site_title": "Dial"}, "/app", "small"))
	requireStatus(t, rec, http.StatusBadGateway)
	assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM installed_apps WHERE domain_id=$1`, f.site.ID))
	assert.Zero(t, f.agent.installCount())
}

// A client that goes away while the node works does not stop the install:
// it ends normally, with its job id stored.
func TestStaticSiteInstallOutlivesItsClient(t *testing.T) {
	f := setupStaticSite(t)
	slug := seedNoDBApp(t, f, "static-gone")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.agent.set(func(a *staticSiteAgent) {
		a.onInstall = func() {
			cancel()
			time.Sleep(200 * time.Millisecond)
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/domains/"+f.site.ID.String()+"/apps/"+slug+"/install",
		installBody(map[string]string{"site_title": "Gone"}, "/app", "small")).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Content-Type", "application/json")
	f.router.ServeHTTP(httptest.NewRecorder(), req)

	stored, err := repo.NewInstalledAppRepo(f.db).FindByDomainPath(t.Context(), f.site.ID, "/app")
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, "installing", stored.Status)
	assert.Equal(t, "job-1", stored.AgentJobID)
}

// Uninstalling an entry without a job id keeps the files, removes the
// app's own database and frees the path.
func TestStaticSiteUninstallARowWithoutJobID(t *testing.T) {
	f := setupStaticSite(t)
	slug := seedDBApp(t, f, "static-orphan")
	t.Cleanup(account.SetInstallCallTimeout(200 * time.Millisecond))
	f.agent.set(func(a *staticSiteAgent) { a.onInstall = func() { time.Sleep(time.Second) } })
	rec := doInstall(t, f.router, f.token, f.site.ID.String(), slug, installBody(map[string]string{"site_title": "Orphan"}, "/app", "small"))
	requireStatus(t, rec, http.StatusAccepted)
	var row models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &row)
	require.Empty(t, row.AgentJobID)
	_, err := f.db.ExecContext(t.Context(), `UPDATE installed_apps SET created_at = NOW() - make_interval(secs => $2) WHERE id=$1`,
		row.ID, (models.InstallStartTimeout + time.Minute).Seconds())
	require.NoError(t, err)
	poll := f.do(t, http.MethodGet, "/domains/"+f.site.ID.String()+"/apps/installs/"+row.ID.String(), "")
	requireStatus(t, poll, http.StatusOK)
	var polled models.InstalledApp
	decodeData(t, poll.Body.Bytes(), &polled)
	assert.Equal(t, "unconfirmed", polled.Status)
	assert.Equal(t, 1, countRows(t, f.db, `SELECT COUNT(*) FROM databases WHERE domain_id=$1`, f.site.ID),
		"an ended row keeps its database until it is uninstalled")

	rec = f.do(t, http.MethodDelete, "/domains/"+f.site.ID.String()+"/apps/installs/"+row.ID.String(), "")
	requireStatus(t, rec, http.StatusOK)
	assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM installed_apps WHERE domain_id=$1`, f.site.ID))
	assert.Zero(t, countRows(t, f.db, `SELECT COUNT(*) FROM databases WHERE domain_id=$1`, f.site.ID))
	f.agent.set(func(a *staticSiteAgent) { a.onInstall = nil })
	requireStatus(t, doInstall(t, f.router, f.token, f.site.ID.String(), slug,
		installBody(map[string]string{"site_title": "Again"}, "/app", "small")), http.StatusAccepted)
}

// Uninstalling an app of a subdomain clears the subdomain's folder, never
// its parent domain's.
func TestStaticSiteUninstallOnASubdomainClearsItsFolder(t *testing.T) {
	f := setupStaticSite(t)
	slug := seedNoDBApp(t, f, "static-sub")
	sub := &models.Subdomain{DomainID: f.site.ID, AccountID: f.accountID, Prefix: "shop",
		DocumentRoot: "public_html/shop", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), sub))
	rec := doJSON(t, f.router, f.token, http.MethodPost, "/subdomains/"+sub.ID.String()+"/apps/"+slug+"/install",
		mustJSON(t, map[string]any{"inputs": map[string]string{"site_title": "Sub"}, "sizing_level": "small"}))
	requireStatus(t, rec, http.StatusAccepted)
	var row models.InstalledApp
	decodeData(t, rec.Body.Bytes(), &row)

	rec = f.do(t, http.MethodDelete, "/domains/"+f.site.ID.String()+"/apps/installs/"+row.ID.String(), "")
	requireStatus(t, rec, http.StatusOK)
	f.agent.mu.Lock()
	defer f.agent.mu.Unlock()
	assert.Equal(t, []string{"public_html/shop"}, f.agent.uninstalled)
}

func TestDedicatedSiteNames(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	ctx := t.Context()
	events := service.NewEventDispatcher()
	router, db, hostingUser, _ := setupAccountRouterWithEvents(t, events)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	marker := "s" + uuid.NewString()[:8]
	n := &models.Node{Name: marker, Hostname: marker + ".test", IPAddress: "192.0.2.10", IPv6Address: "2001:db8::1", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0", NodeType: "static", MaxAccounts: 1}
	require.NoError(t, repo.NewNodeRepo(db).Create(ctx, n))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(ctx, &models.NodeHealth{NodeID: n.ID, ReceivedAt: time.Now(), Capabilities: []string{"static_sites_v1", "node_profile_static_v1"}}))
	plan := &models.Plan{Name: marker, Kind: "static", MaxDomains: 1}
	require.NoError(t, repo.NewPlanRepo(db).Create(ctx, plan))
	owner, err := repo.NewUserRepo(db).FindByUsername(ctx, "test-acc-owner")
	require.NoError(t, err)
	acct, user, err := service.NewAccountService(db, nil, nil).CreateAccount(ctx, service.CreateAccountInput{Username: marker, Email: marker + "@example.test", Password: "testpass", MainDomain: marker + ".example.test", PlanID: &plan.ID, NodeID: &n.ID, ResellerID: owner.ID})
	require.NoError(t, err)
	domains, err := repo.NewDomainRepo(db).ListByAccount(ctx, acct.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	base := "/domains/" + domains[0].ID.String() + "/static-site"
	alias := "www." + domains[0].Name
	agent := newStaticSiteAgent()
	dial := startAgentStub(t, func(srv *grpc.Server) { agentv1.RegisterProvisioningServiceServer(srv, agent) })
	pusher := service.NewApplyChangePusher(db, slog.Default(), nil)
	pusher.WithDialer(dial)
	hooks := service.NewAgentPushHooks(pusher, db, nil, nil)
	var jobs []func()
	hooks.WithSpawn(func(job func()) { jobs = append(jobs, job) })
	service.RegisterAgentPushHooks(events, hooks)
	token := accountToken(t, user.ID)
	check := func(method, url, body string, status int, want string) {
		t.Helper()
		rec := doJSON(t, router, token, method, url, body)
		require.Equal(t, status, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), want)
	}
	check("GET", "/profile", "", 200, `"kind":"static"`)
	_, err = db.ExecContext(ctx, "UPDATE accounts SET billing_hold=true WHERE id=$1", acct.ID)
	require.NoError(t, err)
	check("GET", "/profile", "", 200, `"billing_hold":true`)
	_, err = db.ExecContext(ctx, "UPDATE accounts SET billing_hold=false WHERE id=$1", acct.ID)
	require.NoError(t, err)
	check("GET", "/profile", "", 200, `"billing_hold":false`)
	check("GET", "/databases", "", 409, "not_available_on_static")
	check("GET", base+"/names", "", 200, "192.0.2.10")
	check("PUT", base+"/names/"+alias, "{}", 200, "")
	check("GET", base+"/names", "", 200, alias)
	// Hold a tenant creation with an initial domain until after the alias is gone.
	events.Emit(ctx, service.Event{Type: service.EventAccountCreated, AccountID: acct.ID, Account: acct, User: user, Domain: &domains[0], NodeID: acct.NodeID})
	parked, err := repo.NewDomainRepo(db).FindByName(ctx, alias)
	require.NoError(t, err)
	require.NotNil(t, parked)
	check("GET", "/domains/"+parked.ID.String(), "", 404, "domain_not_found")
	check("PATCH", "/domains/"+parked.ID.String()+"/ssl", "{}", 404, "domain_not_found")
	check("GET", "/usage", "", 200, `"domain_count":1`)
	require.NotContains(t, doJSON(t, router, token, "GET", "/onboarding", "").Body.String(), "mailbox")
	for _, suffix := range []string{"com.ro", "co.uk", "github.io"} {
		check("PUT", base+"/names/"+suffix, "{}", 422, "public_suffix")
	}
	check("PUT", base+"/canonical", "{}", 400, "")
	check("PUT", base+"/canonical", `{"name":"other.example.test"}`, 422, "invalid_canonical_name")
	check("PUT", base+"/canonical", `{"name":"`+alias+`"}`, 200, "")
	check("GET", base+"/names", "", 200, `"canonical":"`+alias+`"`)
	check("DELETE", base+"/names/"+alias, "", 200, "")
	check("DELETE", base+"/names/"+alias, "", 404, "site_name_not_found")
	check("DELETE", base, "", 409, "static_account")
	// Deliver the add last. It must not restore a removed name.
	require.Len(t, jobs, 4)
	for i := len(jobs) - 1; i >= 0; i-- {
		jobs[i]()
	}
	agent.mu.Lock()
	defer agent.mu.Unlock()
	require.Len(t, agent.pushedTenants, 1)
	require.Len(t, agent.pushedTenants[0].Domains, 1)
	require.Empty(t, agent.pushedTenants[0].Domains[0].Aliases)
	require.Len(t, agent.pushedDomains, 3)
	for _, pushed := range agent.pushedDomains {
		require.Empty(t, pushed.GetAliases())
		require.Equal(t, domains[0].Name, pushed.GetCanonicalName())
	}
	token = accountToken(t, hostingUser)
	check("GET", base+"/names", "", 404, "")
}
