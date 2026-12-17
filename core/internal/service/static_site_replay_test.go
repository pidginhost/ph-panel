package service_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// staticNode keeps each account's domains as the agent does: a Domain
// CREATE or UPDATE replaces the stored domain by name, a Tenant CREATE
// creates the account or adds only the domains it does not hold yet. Like
// the agent, it refuses an account's whole message when a domain names a
// static site that is not a static domain of that account, and then keeps
// what it held.
type staticNode struct {
	agentv1.UnimplementedProvisioningServiceServer

	mu       sync.Mutex
	accounts map[string][]*agentv1.Domain
	down     bool
	refused  []string
	// sent lists the domain names of every domain message, in order, those
	// of a removal as "remove <name>".
	sent []string
	// keeps are domains whose removal the node refuses.
	keeps []string
	// listErr fails the list of what the node holds.
	listErr error
}

func newStaticNode() *staticNode { return &staticNode{accounts: map[string][]*agentv1.Domain{}} }

func (n *staticNode) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down {
		return nil, status.Error(codes.Unavailable, "node down")
	}
	held, exists := n.accounts[req.TenantId]
	next := slices.Clone(held)
	put := func(d *agentv1.Domain) {
		for i, old := range next {
			if old.GetName() == d.GetName() {
				next[i] = d
				return
			}
		}
		next = append(next, d)
	}
	switch req.Type {
	case agentv1.ChangeType_CREATE, agentv1.ChangeType_UPDATE:
		if d := req.GetDomain(); d != nil {
			n.sent = append(n.sent, d.GetName())
			put(d)
		}
		if tenant := req.GetTenant(); tenant != nil && req.Type == agentv1.ChangeType_CREATE {
			for _, d := range tenant.GetDomains() {
				n.sent = append(n.sent, d.GetName())
				if !exists || !slices.ContainsFunc(next, func(o *agentv1.Domain) bool { return o.GetName() == d.GetName() }) {
					next = append(next, d)
				}
			}
		}
	}
	if d := req.GetDomain(); d != nil && req.Type == agentv1.ChangeType_DELETE {
		n.sent = append(n.sent, "remove "+d.GetName())
		i := slices.IndexFunc(next, func(o *agentv1.Domain) bool { return o.GetName() == d.GetName() })
		if i < 0 || slices.Contains(n.keeps, d.GetName()) {
			return &agentv1.ChangeResult{Success: false, Message: "domain not found for delete"}, nil
		}
		next = slices.Delete(slices.Clone(next), i, i+1)
	}
	if err := staticRule(next); err != nil {
		n.refused = append(n.refused, err.Error())
		return &agentv1.ChangeResult{Success: false, Message: err.Error()}, nil
	}
	n.accounts[req.TenantId] = next
	return &agentv1.ChangeResult{Success: true}, nil
}

func (n *staticNode) ListResources(context.Context, *agentv1.ListResourcesRequest) (*agentv1.ListResourcesResponse, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.listErr != nil {
		return nil, n.listErr
	}
	resp := &agentv1.ListResourcesResponse{}
	for tenant, domains := range n.accounts {
		resp.Resources = append(resp.Resources, &agentv1.ResourceRef{TenantId: tenant, ResourceType: "tenant", ResourceId: tenant})
		for _, d := range domains {
			resp.Resources = append(resp.Resources, &agentv1.ResourceRef{TenantId: tenant, ResourceType: "domain", ResourceId: d.GetName()})
		}
	}
	return resp, nil
}

// staticRule is the node's check: a static domain names a domain of the
// account that is itself that static site.
func staticRule(domains []*agentv1.Domain) error {
	for _, d := range domains {
		site := d.GetStaticSite().GetSite()
		if site == "" {
			continue
		}
		i := slices.IndexFunc(domains, func(o *agentv1.Domain) bool { return o.GetName() == site })
		if i < 0 || domains[i].GetStaticSite().GetSite() != site {
			return fmt.Errorf("static site of %s: %s is not a static site of this account", d.GetName(), site)
		}
	}
	return nil
}

// held gives, for each domain the node holds for account, the site it
// serves ("" for an ordinary domain).
func (n *staticNode) held(account uuid.UUID) map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]string{}
	for _, d := range n.accounts[account.String()] {
		out[d.GetName()] = d.GetStaticSite().GetSite()
	}
	return out
}

func (n *staticNode) take() (sent, refused []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	sent, refused = n.sent, n.refused
	n.sent, n.refused = nil, nil
	return sent, refused
}

func (n *staticNode) setDown(down bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.down = down
}

// staticReplay wires a fixture's account to a staticNode through the real
// push hooks and the resync.
type staticReplay struct {
	*staticPushFixture
	node   *staticNode
	events *service.EventDispatcher
	hooks  *service.AgentPushHooks
	resync *service.NodePushService
	// replay is the resync's, or that of the account repair.
	replay func(context.Context, uuid.UUID) error
}

func newStaticReplay(t *testing.T) *staticReplay {
	t.Helper()
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	return wireStaticReplay(t, newStaticPushFixture(t, db))
}

func wireStaticReplay(t *testing.T, f *staticPushFixture) *staticReplay {
	t.Helper()
	db := f.db
	r := &staticReplay{staticPushFixture: f, node: newStaticNode()}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, r.node))
	r.events = service.NewEventDispatcher()
	r.hooks = service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	r.hooks.WithSpawn(service.InlineSpawn(nil))
	service.RegisterAgentPushHooks(r.events, r.hooks)
	r.resync = service.NewNodePushService(db, nil, r.events).WithPusher(pusher)
	r.replay = r.resync.PushAccountState
	return r
}

// live makes site live at a new release with its parked domains on its
// current link, and records the deploy that did it.
func (r *staticReplay) live(t *testing.T, site *models.Domain, parked ...*models.Domain) {
	t.Helper()
	release := uuid.New()
	previous := site.DocumentRoot
	root := models.StaticDocumentRoot(site.Name)
	for _, p := range parked {
		_, err := r.db.Exec(`UPDATE domains SET document_root=$2 WHERE id=$1`, p.ID, root)
		require.NoError(t, err)
	}
	_, err := r.db.Exec(`UPDATE domains SET document_root=$2 WHERE id=$1`, site.ID, root)
	require.NoError(t, err)
	require.NoError(t, repo.NewStaticSiteRepo(r.db).Upsert(t.Context(), &models.StaticSite{
		DomainID: site.ID, SPAMode: models.StaticSPAModeAuto, PreviousDocumentRoot: &previous,
		ActiveRelease: &release, Confirmed: true,
	}))
	hash := sha256.Sum256([]byte(release.String()))
	require.NoError(t, repo.NewStaticDeployRepo(r.db).Insert(t.Context(), &models.StaticDeploy{
		DomainID: site.ID, AccountID: r.accountID, TicketHash: hash[:],
		TicketExpiresAt: time.Now().Add(time.Hour), StatusExpiresAt: time.Now().Add(24 * time.Hour),
		Source: models.StaticDeploySourceSession,
	}))
}

// off turns static hosting off in the panel only, roots back to folder.
func (r *staticReplay) off(t *testing.T, site *models.Domain, folder string, parked ...*models.Domain) {
	t.Helper()
	for _, d := range append([]*models.Domain{site}, parked...) {
		_, err := r.db.Exec(`UPDATE domains SET document_root=$2 WHERE id=$1`, d.ID, folder)
		require.NoError(t, err)
	}
	require.NoError(t, repo.NewStaticSiteRepo(r.db).Delete(t.Context(), site.ID))
}

func (r *staticReplay) repair(t *testing.T) {
	t.Helper()
	require.NoError(t, r.replay(t.Context(), r.accountID))
	_, refused := r.node.take()
	require.Empty(t, refused)
}

// The node refuses a message that leaves a parked domain naming a site that
// is not static, and a resync stops at an account's first refused message.
// So the replay sends parked domains that stop naming a site before the
// site, and sites that become static before the parked domains that name
// them.
func TestReplayKeepsEveryMessageValidForTheNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newStaticReplay(t)
	// Names sort the parked domain before its site, the old order sends
	// the site first.
	site := r.domain(t, "mm-site.example", models.DomainTypeMain, "public_html", nil)
	parked := r.domain(t, "zz-parked.example", models.DomainTypeParked, "public_html", &site.ID)
	other := r.domain(t, "aa-other.example", models.DomainTypeAddon, "public_html/other", nil)

	r.repair(t)
	require.Equal(t, map[string]string{site.Name: "", parked.Name: "", other.Name: ""}, r.node.held(r.accountID))

	r.live(t, site, parked)
	r.repair(t)
	require.Equal(t, map[string]string{site.Name: site.Name, parked.Name: site.Name, other.Name: ""}, r.node.held(r.accountID))

	r.off(t, site, "public_html", parked)
	r.repair(t)
	require.Equal(t, map[string]string{site.Name: "", parked.Name: "", other.Name: ""}, r.node.held(r.accountID))

	r.live(t, site, parked)
	r.repair(t)
	require.Equal(t, map[string]string{site.Name: site.Name, parked.Name: site.Name, other.Name: ""}, r.node.held(r.accountID))
}

// A parked domain that moves from a site turned off to a live one still
// reaches the node in an order it accepts.
func TestReplayMovesAParkedDomainBetweenSites(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newStaticReplay(t)
	first := r.domain(t, "aa-first.example", models.DomainTypeAddon, "public_html/first", nil)
	second := r.domain(t, "bb-second.example", models.DomainTypeAddon, "public_html/second", nil)
	parked := r.domain(t, "cc-parked.example", models.DomainTypeParked, "public_html/first", &first.ID)
	r.live(t, first, parked)
	r.live(t, second)
	r.repair(t)
	require.Equal(t, first.Name, r.node.held(r.accountID)[parked.Name])

	r.off(t, first, "public_html/first")
	_, err := r.db.Exec(`UPDATE domains SET alias_target_domain_id=$2, document_root=$3 WHERE id=$1`,
		parked.ID, second.ID, models.StaticDocumentRoot(second.Name))
	require.NoError(t, err)
	r.repair(t)
	require.Equal(t, map[string]string{first.Name: "", second.Name: second.Name, parked.Name: second.Name}, r.node.held(r.accountID))
}

// On a fresh node the PHP pool takes its directory from the first ordinary
// domain the node got, so an account that never had a static site keeps
// the order it always had.
func TestReplayKeepsTheOrderOfAccountsWithoutStaticSites(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newStaticReplay(t)
	main := r.domain(t, "mm-main.example", models.DomainTypeMain, "public_html", nil)
	r.domain(t, "aa-parked.example", models.DomainTypeParked, "public_html", &main.ID)
	r.domain(t, "zz-addon.example", models.DomainTypeAddon, "public_html/addon", nil)
	require.NoError(t, r.resync.PushAccountState(t.Context(), r.accountID))
	sent, refused := r.node.take()
	require.Empty(t, refused)
	require.Equal(t, []string{"mm-main.example", "zz-addon.example", "aa-parked.example"}, sent, "type order, then name")
}

// Turning a site off pushes its parked domains, then the site. When that
// push is lost, the account repair must still bring the node to the
// stored state.
func TestTurnOffIsRepairedByTheReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newStaticReplay(t)
	site := r.domain(t, "mm-site.example", models.DomainTypeAddon, r.home+"/public_html", nil)
	parked := r.domain(t, "zz-parked.example", models.DomainTypeParked, r.home+"/public_html", &site.ID)
	r.live(t, site, parked)
	r.repair(t)
	require.Equal(t, map[string]string{site.Name: site.Name, parked.Name: site.Name}, r.node.held(r.accountID))

	repaired := make(chan error, 4)
	release := make(chan struct{})
	repairer := service.NewAccountRepairer(func(ctx context.Context, id uuid.UUID) error {
		<-release
		err := r.resync.PushAccountState(ctx, id)
		repaired <- err
		return err
	}, quietLogger())
	repairer.RunAtOnce()
	r.hooks.WithRepair(repairer)

	r.node.setDown(true)
	sites := staticsite.NewService(r.db, r.events, nil, nil, nil, time.Minute)
	require.NoError(t, sites.Disable(t.Context(), r.reload(t, site.ID), false))
	require.Equal(t, map[string]string{site.Name: site.Name, parked.Name: site.Name}, r.node.held(r.accountID),
		"the node missed the turn-off")
	r.node.setDown(false)
	close(release)

	select {
	case err := <-repaired:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the failed turn-off push scheduled no repair")
	}
	_, refused := r.node.take()
	require.Empty(t, refused)
	require.Equal(t, map[string]string{site.Name: "", parked.Name: ""}, r.node.held(r.accountID))
}

// A Tenant CREATE for a parked domain of a live site carries the site
// before it, so the node accepts it whether it creates the account or adds
// to the one it holds.
func TestTenantCreateCarriesTheSiteOfAParkedDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newStaticReplay(t)
	site := r.domain(t, "mm-site.example", models.DomainTypeAddon, "public_html", nil)
	parked := r.domain(t, "zz-parked.example", models.DomainTypeParked, "public_html", &site.ID)
	r.live(t, site, parked)
	account := &models.Account{ID: r.accountID, Status: models.StatusActive}
	send := func(t *testing.T) {
		t.Helper()
		req, err := r.hooks.TenantCreateRequest(t.Context(), r.accountID, account, "alice", r.reload(t, parked.ID))
		require.NoError(t, err)
		var names []string
		for _, d := range req.GetTenant().GetDomains() {
			names = append(names, d.GetName())
			require.Equal(t, site.Name, d.GetStaticSite().GetSite(), d.GetName())
		}
		require.Equal(t, []string{site.Name, parked.Name}, names)
		ctx, result := service.SynchronousAgentPushes(t.Context())
		r.events.Emit(ctx, service.Event{
			Type: service.EventAccountCreated, AccountID: r.accountID, Account: account,
			User: &models.User{Username: "alice"}, Domain: r.reload(t, parked.ID),
		})
		require.NoError(t, result())
		_, refused := r.node.take()
		require.Empty(t, refused)
	}

	t.Run("node without the account", func(t *testing.T) {
		send(t)
		require.Equal(t, map[string]string{site.Name: site.Name, parked.Name: site.Name}, r.node.held(r.accountID))
	})

	t.Run("node with the site only", func(t *testing.T) {
		r.node.mu.Lock()
		r.node.accounts[r.accountID.String()] = r.node.accounts[r.accountID.String()][:1]
		r.node.mu.Unlock()
		send(t)
		require.Equal(t, map[string]string{site.Name: site.Name, parked.Name: site.Name}, r.node.held(r.accountID))
	})

	t.Run("site that cannot be read", func(t *testing.T) {
		r.hooks.UseReaderDB("domains", closedDB(t))
		_, err := r.hooks.TenantCreateRequest(t.Context(), r.accountID, account, "alice", r.reload(t, parked.ID))
		require.Error(t, err)
	})
}

// gone removes a domain in the panel only, as when its push is lost.
func (r *staticReplay) gone(t *testing.T, d *models.Domain) {
	t.Helper()
	require.NoError(t, repo.NewStaticSiteRepo(r.db).Delete(t.Context(), d.ID))
	require.NoError(t, repo.NewDomainRepo(r.db).Delete(t.Context(), d.ID))
}

// A domain the panel removed, and the node did not, names its site for
// good. The node then refuses to turn that site off, and everything after
// it would never be sent.
func TestReplayRemovesDomainsTheNodeMissed(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, wired := range []bool{false, true} {
		t.Run(fmt.Sprintf("wired=%t", wired), func(t *testing.T) {
			r := newStaticReplay(t)
			if wired {
				pusher := service.NewApplyChangePusher(r.db, quietLogger(), nil)
				pusher.WithDialer(startRecordingStub(t, r.node))
				wiring := service.WireEvents(r.db, pusher, nil, "https://panel.example", quietLogger())
				r.replay = wiring.Repair.PushNow
			}
			site := r.domain(t, "mm-site.example", models.DomainTypeAddon, "public_html", nil)
			parked := r.domain(t, "zz-parked.example", models.DomainTypeParked, "public_html", &site.ID)
			removed := r.domain(t, "nn-removed.example", models.DomainTypeAddon, "public_html/r", nil)
			follower := r.domain(t, "yy-follower.example", models.DomainTypeParked, "public_html/r", &removed.ID)
			goneToo := r.domain(t, "zz-gone-too.example", models.DomainTypeParked, "public_html/r", &removed.ID)
			other := r.domain(t, "oo-other.example", models.DomainTypeAddon, "public_html/other", nil)
			r.live(t, site, parked)
			r.live(t, removed, follower, goneToo)
			r.repair(t)

			// The parked domain goes and its site is turned off; the other
			// site goes with one parked domain, and the other one stays.
			r.gone(t, parked)
			r.off(t, site, "public_html")
			r.gone(t, goneToo)
			r.gone(t, removed)
			r.repair(t)
			require.Equal(t, map[string]string{site.Name: "", follower.Name: "", other.Name: ""}, r.node.held(r.accountID))

			r.repair(t)
			require.Equal(t, map[string]string{site.Name: "", follower.Name: "", other.Name: ""}, r.node.held(r.accountID))
		})
	}
}

func TestReplayRemovesOnlyWhatThePanelRemoved(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newStaticReplay(t)
	site := r.domain(t, "mm-site.example", models.DomainTypeAddon, "public_html", nil)
	again := r.domain(t, "again.example", models.DomainTypeAddon, "public_html/a", nil)
	r.live(t, site)
	r.gone(t, again)
	again = r.domain(t, "again.example", models.DomainTypeAddon, "public_html/b", nil)
	// An orphan the panel never had is for the operator to decide.
	r.node.accounts[r.accountID.String()] = []*agentv1.Domain{{Name: "orphan.example"}, {Name: again.Name}}
	// Another account of the node has a domain that this one had before.
	moved := r.domain(t, "moved.example", models.DomainTypeAddon, "public_html/m", nil)
	r.gone(t, moved)
	stranger := uuid.NewString()
	r.node.accounts[stranger] = []*agentv1.Domain{{Name: moved.Name}}
	require.NoError(t, r.replay(t.Context(), r.accountID))
	sent, _ := r.node.take()
	require.Equal(t, []string{site.Name, again.Name}, sent)
	require.Contains(t, r.node.held(r.accountID), "orphan.example")
}

// What could not be removed, or asked for, does not hold up the rest, and
// the replay still fails so that it is repeated.
func TestReplayGoesOnPastARemovalThatFails(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r := newStaticReplay(t)
	site := r.domain(t, "mm-site.example", models.DomainTypeAddon, "public_html", nil)
	removed := r.domain(t, "nn-removed.example", models.DomainTypeAddon, "public_html/r", nil)
	r.live(t, site)
	r.repair(t)
	r.gone(t, removed)
	last := r.domain(t, "zz-last.example", models.DomainTypeAddon, "public_html/last", nil)
	r.node.keeps = []string{removed.Name}
	require.ErrorContains(t, r.replay(t.Context(), r.accountID), "domain.deleted")
	require.Contains(t, r.node.held(r.accountID), last.Name)

	r.node.keeps, r.node.listErr = nil, status.Error(codes.Unavailable, "restarting")
	r.node.take()
	require.ErrorContains(t, r.replay(t.Context(), r.accountID), "restarting")
	sent, _ := r.node.take()
	require.Equal(t, []string{site.Name, last.Name}, sent)

	r.node.listErr = nil
	r.repair(t)
	require.NotContains(t, r.node.held(r.accountID), removed.Name)
}
