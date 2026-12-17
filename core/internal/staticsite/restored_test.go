package staticsite_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// suspend suspends the fixture's account, as a restore does.
func (f *siteFixture) suspend(t *testing.T) {
	t.Helper()
	f.exec(t, `UPDATE accounts SET status='suspended' WHERE id=$1`, f.account.ID)
}

func TestAccountRestoredFollowsTheNode(t *testing.T) {
	f := setupSites(t)
	changed, first, second := f.served(t)
	same, _, live := f.served(t)
	never := f.addSite(t)
	f.node.set(func(n *deployNode) { n.live[changed.Name] = first.String() })
	f.suspend(t)

	require.NoError(t, f.svc.AccountRestored(t.Context(), f.account.ID))
	f.requireLive(t, changed, first)
	f.requireLive(t, same, live)
	assert.NotEqual(t, first, second)
	assert.Nil(t, f.site(t, never.ID).ActiveRelease)
	assert.Equal(t, never.DocumentRoot, f.domain(t, never.ID).DocumentRoot)
	assert.Empty(t, f.node.takeCalls(), "the resume sends the version")
}

// A backup from before the first deploy brings back the folder of then, and
// no version to serve.
func TestAccountRestoredWithoutAnyVersion(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	release := f.onNode(site)
	require.NoError(t, f.svc.Publish(t.Context(), site, release))
	f.requireLive(t, site, release)
	f.node.takeCalls()
	f.node.set(func(n *deployNode) {
		delete(n.releases, site.Name)
		delete(n.live, site.Name)
	})
	f.suspend(t)

	require.NoError(t, f.svc.AccountRestored(t.Context(), f.account.ID))
	f.requireTakenBack(t, site, parked)
	assert.Equal(t, []string{pushCall(parked, site.DocumentRoot, ""), pushCall(site, site.DocumentRoot, "")}, f.node.takeCalls())

	// The feature is still on: the next deploy is a first one again.
	f.exec(t, `UPDATE accounts SET status='active' WHERE id=$1`, f.account.ID)
	next := f.onNode(site)
	require.NoError(t, f.svc.Publish(t.Context(), site, next))
	f.requireLive(t, site, next)
}

// A version the panel cannot name is a version all the same.
func TestAccountRestoredKeepsASiteWithOnlyForeignVersions(t *testing.T) {
	f := setupSites(t)
	site, _, live := f.served(t)
	f.node.set(func(n *deployNode) {
		n.releases[site.Name] = []string{"by-hand"}
		n.live[site.Name] = "by-hand"
	})
	f.suspend(t)
	require.NoError(t, f.svc.AccountRestored(t.Context(), f.account.ID))
	f.requireLive(t, site, live)
	assert.Empty(t, f.node.takeCalls())
}

// No answer is not an answer without versions.
func TestAccountRestoredWithoutAnAnswer(t *testing.T) {
	f := setupSites(t)
	site, _, live := f.served(t)
	other, _, otherLive := f.served(t)
	f.node.set(func(n *deployNode) { n.listErr = status.Error(codes.Unavailable, "restarting") })
	f.suspend(t)
	err := f.svc.AccountRestored(t.Context(), f.account.ID)
	require.ErrorContains(t, err, site.Name)
	require.ErrorContains(t, err, other.Name, "one site must not hide the next")
	f.requireLive(t, site, live)
	f.requireLive(t, other, otherLive)

	require.NoError(t, f.svc.AccountRestored(t.Context(), uuid.New()), "an account without domains")
}
