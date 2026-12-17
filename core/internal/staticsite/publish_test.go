package staticsite_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// onNode gives the node a version the panel has no deploy of, live.
func (f *siteFixture) onNode(site *models.Domain) uuid.UUID {
	id := uuid.New()
	f.node.set(func(n *deployNode) {
		n.releases[site.Name] = append(n.releases[site.Name], id.String())
		n.live[site.Name] = id.String()
	})
	return id
}

// Publish makes a version live that has no deploy, as one kept from before
// the site was turned off.
func TestPublish(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	release := f.onNode(site)
	require.NoError(t, f.svc.Publish(t.Context(), site, release))
	f.requireLive(t, site, release)
	static := models.StaticDocumentRoot(site.Name)
	assert.Equal(t, []string{pushCall(site, static, site.Name), pushCall(parked, static, site.Name)}, f.node.takeCalls())

	// A site already switched only records the version.
	next := f.onNode(site)
	require.NoError(t, f.svc.Publish(t.Context(), site, next))
	f.requireLive(t, site, next)
	assert.Empty(t, f.node.takeCalls())
}

func TestPublishTakesBackWhatTheNodeDoesNotConfirm(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	require.ErrorIs(t, f.svc.Publish(t.Context(), site, f.onNode(site)), staticsite.ErrVhostNotConfirmed)
	f.requireTakenBack(t, site, parked)

	// A loaded vhost that serves another version confirms nothing.
	f.node.set(func(n *deployNode) { n.neverLoads = false })
	f.onNode(site)
	require.ErrorIs(t, f.svc.Publish(t.Context(), site, uuid.New()), staticsite.ErrVhostNotConfirmed)
	f.requireTakenBack(t, site, parked)

	// A caller that goes away leaves no half-made switch.
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, f.svc.Publish(ctx, site, f.onNode(site)), context.DeadlineExceeded)
	f.requireTakenBack(t, site, parked)
	calls := f.node.takeCalls()
	assert.Equal(t, []string{pushCall(parked, site.DocumentRoot, ""), pushCall(site, site.DocumentRoot, "")}, calls[len(calls)-2:])
}

func TestPublishRefusesWhatIsNotThere(t *testing.T) {
	f := setupSites(t)
	off := f.addDomain(t, models.DomainTypeAddon, "plain", nil)
	require.ErrorIs(t, f.svc.Publish(t.Context(), off, uuid.New()), staticsite.ErrStaticSiteOff)

	suspended := f.addSite(t)
	f.exec(t, `UPDATE accounts SET status='suspended' WHERE id=$1`, f.account.ID)
	require.ErrorIs(t, f.svc.Publish(t.Context(), suspended, uuid.New()), staticsite.ErrAccountSuspended)
	f.requireTakenBack(t, suspended)
	f.exec(t, `UPDATE accounts SET status='active' WHERE id=$1`, f.account.ID)

	gone := f.addSite(t)
	require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), gone.ID))
	require.ErrorIs(t, f.svc.Publish(t.Context(), gone, uuid.New()), staticsite.ErrDomainGone)
	assert.Empty(t, f.node.takeCalls())
}

// Sync reads the versions from the node and follows it: the live one, the
// kept ones and those that are gone.
func TestPublishSync(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	releases, err := f.svc.Sync(t.Context(), site)
	require.NoError(t, err)
	assert.Empty(t, releases)
	assert.NotNil(t, releases)

	first := f.finish(t, site)
	_, stop := f.start(t)
	f.waitState(t, first.ID, models.StaticDeployActive)
	second := f.finish(t, site)
	f.waitState(t, second.ID, models.StaticDeployActive)
	stop()

	// The customer went back to the first version over SFTP, and put one
	// of their own there.
	own := uuid.New()
	f.node.set(func(n *deployNode) {
		n.live[site.Name] = first.ID.String()
		n.releases[site.Name] = append(n.releases[site.Name], own.String())
	})
	releases, err = f.svc.Sync(t.Context(), site)
	require.NoError(t, err)
	require.Len(t, releases, 3)
	assert.Equal(t, own.String(), releases[0].ID, "in the node's order, newest first")
	assert.Empty(t, releases[0].Note)
	assert.Equal(t, second.ID.String(), releases[1].ID)
	assert.False(t, releases[1].Live)
	assert.Equal(t, first.ID.String(), releases[2].ID)
	assert.True(t, releases[2].Live)
	assert.Equal(t, "note of "+site.Name, releases[2].Note)
	assert.Equal(t, uint32(3), releases[2].Files)
	f.requireLive(t, site, first.ID)
	assert.Equal(t, models.StaticDeployActive, f.stored(t, first.ID).State)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, second.ID).State)

	// No live version named: the panel keeps the one it knows.
	f.node.set(func(n *deployNode) {
		n.live[site.Name] = ""
		n.releases[site.Name] = []string{first.ID.String()}
	})
	_, err = f.svc.Sync(t.Context(), site)
	require.NoError(t, err)
	f.requireLive(t, site, first.ID)
	assert.Equal(t, models.StaticDeployActive, f.stored(t, first.ID).State)
	assert.Equal(t, models.StaticDeployRemoved, f.stored(t, second.ID).State)

	f.node.set(func(n *deployNode) { n.listErr = status.Error(codes.Unavailable, "down") })
	_, err = f.svc.Sync(t.Context(), site)
	require.ErrorIs(t, err, staticsite.ErrNodeUnavailable)
}

// The node's link stays after a site is turned off; none of its versions
// is live then, and turning the site on again publishes none.
func TestPublishSyncOfASiteNotPublished(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	dep := f.finish(t, site)
	_, stop := f.start(t)
	f.waitState(t, dep.ID, models.StaticDeployActive)
	stop()
	require.NoError(t, f.svc.Disable(t.Context(), f.domain(t, site.ID), false))
	for range 2 {
		releases, err := f.svc.Sync(t.Context(), site)
		require.NoError(t, err)
		require.Len(t, releases, 1)
		assert.False(t, releases[0].Live)
		assert.Equal(t, models.StaticDeployKept, f.stored(t, dep.ID).State)
		f.turnOn(t, site)
	}
	assert.Nil(t, f.site(t, site.ID).ActiveRelease)
}

// A version made live while Sync asked the node is not written over with
// the older answer.
func TestPublishSyncDoesNotOverwriteANewerVersion(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	first := f.onNode(site)
	require.NoError(t, f.svc.Publish(t.Context(), site, first))
	second := uuid.New()
	asked := 0
	f.svc.WithSiteDialer(func(next staticsite.SiteDialer) staticsite.SiteDialer {
		return func(ctx context.Context, node uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			client, closeClient, err := next(ctx, node)
			return publishingClient{client, func() {
				if asked++; asked > 1 {
					return
				}
				f.node.set(func(n *deployNode) {
					n.releases[site.Name] = append(n.releases[site.Name], second.String())
					n.live[site.Name] = second.String()
				})
				assert.NoError(t, f.svc.Publish(ctx, site, second))
			}}, closeClient, err
		}
	})
	releases, err := f.svc.Sync(t.Context(), site)
	require.NoError(t, err)
	assert.Equal(t, 2, asked, "asked again after the change")
	assert.Equal(t, second.String(), releases[0].ID)
	assert.True(t, releases[0].Live)
	f.requireLive(t, site, second)
}

// publishingClient runs after between the node's answer and its reading.
type publishingClient struct {
	agentv1.SiteServiceClient
	after func()
}

func (c publishingClient) ListReleases(ctx context.Context, in *agentv1.ListSiteReleasesRequest, opts ...grpc.CallOption) (*agentv1.ListSiteReleasesResponse, error) {
	resp, err := c.SiteServiceClient.ListReleases(ctx, in, opts...)
	c.after()
	return resp, err
}
