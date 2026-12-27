package staticsite_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// holdPass keeps every runner from confirming a choice until the test ends or
// the returned function is called.
func (f *siteFixture) holdPass(t *testing.T) (free func()) {
	t.Helper()
	tx, err := f.db.BeginTx(context.WithoutCancel(t.Context()), nil)
	require.NoError(t, err)
	free = sync.OnceFunc(func() { _ = tx.Rollback() })
	t.Cleanup(free)
	_, err = tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('static-revisions-due', 0))`)
	require.NoError(t, err)
	return free
}

// store stores the choice as a request in another panel process does.
func (f *siteFixture) store(enabled bool) error {
	_, err := repo.NewStaticRevisionsRepo(f.db).Set(context.Background(), f.account.ID, enabled)
	return err
}

// published is a site with two versions, on a node that confirmed that it
// keeps no earlier ones. No pass sends a later choice.
func (f *siteFixture) published(t *testing.T) (site *models.Domain, first, second *models.StaticDeploy, stop func()) {
	t.Helper()
	f.node.set(func(n *deployNode) { n.keep = 10 })
	site = f.addSite(t)
	_, stop = f.start(t)
	first = f.finish(t, site)
	f.waitState(t, first.ID, models.StaticDeployActive)
	second = f.finish(t, site)
	f.waitState(t, second.ID, models.StaticDeployActive)
	require.False(t, f.waitConfirmed(t).Enabled)
	require.Zero(t, *f.node.keepSetting())
	f.holdPass(t)
	f.node.takeKept()
	f.node.takeCalls()
	return site, first, second, stop
}

func TestDeployWaitsForTheChoice(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site, _, _, _ := f.published(t)
	f.choose(t, true)
	f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
	assert.Equal(t, []int{5}, f.node.takeKept())
	assert.True(t, f.choice(t).Pending(), "only ApplyRevisions confirms it")
}

func TestActivateWaitsForTheChoice(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site, first, _, _ := f.published(t)
	f.choose(t, true)
	out, err := f.svc.Activate(t.Context(), site, first.ID, false, nil)
	require.NoError(t, err)
	assert.Equal(t, first.ID.String(), out.ID)
	assert.Equal(t, []int{5}, f.node.takeKept())
}

// A panel that takes an activation over sends the choice too.
func TestFinishedActivationWaitsForTheChoice(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site, first, _, stop := f.published(t)
	stop()
	f.exec(t, `UPDATE static_sites SET active_release=NULL, confirmed=false WHERE domain_id=$1`, site.ID)
	f.exec(t, `INSERT INTO static_activations (domain_id, release_id, holder, running_until) VALUES ($1, $2, gen_random_uuid(), NOW())`, site.ID, first.ID)
	f.choose(t, true)
	require.NoError(t, f.svc.FinishAbandoned(t.Context()))
	assert.Equal(t, []int{5}, f.node.takeKept())
	assert.Equal(t, first.ID, *f.site(t, site.ID).ActiveRelease)
}

// The first releases of an account would go to the release volume of a node
// that does not have its choice, also when that is off.
func TestFirstDeploySendsOff(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	f.holdPass(t)
	f.start(t)
	f.waitState(t, f.finish(t, f.addSite(t)).ID, models.StaticDeployActive)
	assert.Equal(t, []int{0}, f.node.takeKept())
}

// The claim on the earlier choice lasts until its call ends, which can take
// minutes.
func TestDeployDuringApplyOfAnEarlierChoice(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site := f.addSite(t)
	f.choose(t, true)
	f.start(t)
	f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
	f.waitConfirmed(t)
	entered, leave := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(leave) })
	defer free()
	var once sync.Once
	f.node.set(func(n *deployNode) {
		n.onApply = func(context.Context) (*agentv1.RevisionsState, error) {
			once.Do(func() { close(entered); <-leave })
			return nil, nil
		}
	})
	f.choose(t, false)
	<-entered
	require.Zero(t, *f.node.keepSetting())
	f.choose(t, true)
	f.node.takeKept()
	f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
	assert.Equal(t, []int{5}, f.node.takeKept())
	free()
	assert.True(t, f.waitConfirmed(t).Enabled)
	assert.EqualValues(t, 5, *f.node.keepSetting())
}

func TestNothingIsReplacedWithoutTheChoice(t *testing.T) {
	down := status.Error(codes.Unavailable, "down")
	unknown := status.Error(codes.Unimplemented, "unknown")
	for name, fail := range map[string]func(n *deployNode){
		"no answer":        func(n *deployNode) { n.dropTenant = down },
		"unknown call":     func(n *deployNode) { n.dropTenant = unknown },
		"no answer at all": func(n *deployNode) { n.dropTenant = down; n.onRevisions = func(context.Context) error { return down } },
		"refused and not stored": func(n *deployNode) {
			n.refuseTenant = true
			n.onTenant = func() { n.set(func(n *deployNode) { n.keeps = new(uint32(0)) }) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupRevisions(t, models.KindHosting)
			site, first, second, _ := f.published(t)
			f.choose(t, true)
			f.node.set(fail)

			_, err := f.svc.Activate(t.Context(), site, first.ID, false, nil)
			require.ErrorIs(t, err, staticsite.ErrNodeUnavailable)
			require.NotErrorIs(t, err, staticsite.ErrNodeUnsupported)

			dep := f.finish(t, site)
			require.Eventually(t, func() bool { return f.stored(t, dep.ID).Attempts == 1 }, revisionsWait, 5*time.Millisecond)
			assert.Equal(t, models.StaticDeployApplying, f.stored(t, dep.ID).State)
			assert.Empty(t, f.node.takeKept(), "neither Deploy nor Activate")
			f.requireLive(t, site, second.ID)
			assert.Equal(t, second.ID, *f.site(t, site.ID).ActiveRelease)

			f.node.set(func(n *deployNode) { n.dropTenant, n.onRevisions, n.refuseTenant, n.onTenant = nil, nil, false, nil })
			f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, dep.ID)
			f.waitState(t, dep.ID, models.StaticDeployActive)
			assert.Equal(t, []int{5}, f.node.takeKept())
		})
	}
}

// A push also fails for a stage that has nothing to do with static sites,
// which can last. The node has the choice all the same.
func TestDeployAfterARefusalThatStoredTheChoice(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site, first, _, _ := f.published(t)
	f.choose(t, true)
	f.node.set(func(n *deployNode) { n.refuseTenant = true })
	f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
	_, err := f.svc.Activate(t.Context(), site, first.ID, false, nil)
	require.NoError(t, err)
	assert.Equal(t, []int{5, 5}, f.node.takeKept())
}

// The customer changes the choice while the one before is on its way.
func TestChoiceChangesDuringThePush(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site, first, _, _ := f.published(t)
	for _, publish := range []func(){
		func() { f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive) },
		func() {
			_, err := f.svc.Activate(t.Context(), site, first.ID, false, nil)
			require.NoError(t, err)
		},
	} {
		f.choose(t, true)
		f.choose(t, false)
		var once sync.Once
		var failed error
		f.node.set(func(n *deployNode) { n.onTenant = func() { once.Do(func() { failed = f.store(true) }) } })
		publish()
		require.NoError(t, failed)
		assert.Equal(t, []int{5}, f.node.takeKept())
	}
}

// Deploy can end with another version live. The one it activates then
// replaces that one, with the choice of that moment.
func TestActivateAfterDeployWaitsForTheChoice(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site, _, _, _ := f.published(t)
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(_ context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			n.releases[site.Name] = append(n.releases[site.Name], req.GetReleaseId())
			return &agentv1.DeploySiteResponse{Release: n.release(site.Name, req.GetReleaseId())}, f.store(true)
		}
	})
	f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
	assert.Equal(t, []int{0, 5}, f.node.takeKept())
}

func TestConfirmedChoiceIsNotSentAgain(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site, first, _, _ := f.published(t)
	before, _ := f.node.seen()
	f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
	_, err := f.svc.Activate(t.Context(), site, first.ID, false, nil)
	require.NoError(t, err)
	after, _ := f.node.seen()
	assert.Equal(t, before, after)
}

// A panel that stops during the push leaves the deploy to the next one, which
// sends the choice again.
func TestStopDuringThePushBeforeADeploy(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site, _, _, stop := f.published(t)
	f.choose(t, true)
	entered, leave := make(chan struct{}), make(chan struct{})
	var pushes atomic.Int32
	f.node.set(func(n *deployNode) {
		n.onTenant = func() {
			if pushes.Add(1) == 1 {
				close(entered)
				<-leave
			}
		}
	})
	dep := f.finish(t, site)
	select {
	case <-entered:
	case <-time.After(revisionsWait):
		require.FailNow(t, "the choice was not sent")
	}
	stop()
	close(leave)
	assert.Empty(t, f.node.takeKept())
	assert.Zero(t, f.stored(t, dep.ID).Attempts)
	f.start(t)
	f.waitState(t, dep.ID, models.StaticDeployActive)
	assert.Equal(t, []int{5}, f.node.takeKept())
	assert.EqualValues(t, 2, pushes.Load())
}
