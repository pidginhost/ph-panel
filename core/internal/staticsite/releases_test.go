package staticsite_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// served returns a site that serves the second of two versions, neither of
// which has a deploy, and the versions.
func (f *siteFixture) served(t *testing.T) (*models.Domain, uuid.UUID, uuid.UUID) {
	t.Helper()
	site := f.addSite(t)
	first := f.onNode(site)
	require.NoError(t, f.svc.Publish(t.Context(), site, first))
	second := f.onNode(site)
	require.NoError(t, f.svc.Publish(t.Context(), site, second))
	f.node.takeCalls()
	return site, first, second
}

// kept returns a site with two versions on the node and none live, as one
// that was turned off and on again.
func (f *siteFixture) kept(t *testing.T) (*models.Domain, uuid.UUID, uuid.UUID) {
	t.Helper()
	site := f.addSite(t)
	first, second := f.onNode(site), f.onNode(site)
	return site, first, second
}

func (f *siteFixture) activation(t *testing.T, site *models.Domain) *models.StaticActivation {
	t.Helper()
	a, err := repo.NewStaticActivationRepo(f.db).Find(t.Context(), site.ID)
	require.NoError(t, err)
	return a
}

// listed returns the version id as the list shows it.
func (f *siteFixture) listed(t *testing.T, site *models.Domain, id uuid.UUID) staticsite.Release {
	t.Helper()
	releases, err := f.svc.Releases(t.Context(), site)
	require.NoError(t, err)
	for _, r := range releases {
		if r.ID == id.String() {
			return r
		}
	}
	require.FailNow(t, "the version is not listed")
	return staticsite.Release{}
}

// holdActivate keeps the first Activate waiting until the returned function
// is called. With after set the version is live on the node by then.
func (f *siteFixture) holdActivate(t *testing.T, after bool) (<-chan struct{}, func()) {
	arrived, leave := make(chan struct{}), make(chan struct{})
	var once, left sync.Once
	f.node.set(func(n *deployNode) {
		n.onActivate = func(_ context.Context, req *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
			once.Do(func() {
				if after {
					n.set(func(n *deployNode) { n.makeLive(req.GetDomain(), req.GetReleaseId()) })
				}
				close(arrived)
				<-leave
			})
			return nil, nil
		}
	})
	release := func() { left.Do(func() { close(leave) }) }
	t.Cleanup(release)
	return arrived, release
}

type activated struct {
	out *staticsite.Activated
	err error
}

func (f *siteFixture) activateAsync(t *testing.T, site *models.Domain, release uuid.UUID) <-chan activated {
	t.Helper()
	done := make(chan activated, 1)
	ctx := context.WithoutCancel(t.Context())
	go func() {
		out, err := f.svc.Activate(ctx, site, release, false, nil)
		done <- activated{out, err}
	}()
	return done
}

func TestActivateReleaseOfAServedSite(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	first := f.finish(t, site)
	_, stop := f.start(t)
	f.waitState(t, first.ID, models.StaticDeployActive)
	second := f.finish(t, site)
	f.waitState(t, second.ID, models.StaticDeployActive)
	stop()
	f.node.takeCalls()

	got, err := f.svc.Activate(t.Context(), site, first.ID, false, nil)
	require.NoError(t, err)
	assert.False(t, got.Running)
	assert.Equal(t, first.ID.String(), got.ID)
	assert.True(t, got.Live)
	assert.Equal(t, "note of "+site.Name, got.Note)
	assert.Equal(t, uint32(3), got.Files)
	assert.Equal(t, []string{"a single HTML file"}, got.Notices)
	assert.Equal(t, []string{"Activate " + site.Name}, f.node.takeCalls(), "no root changes, so nothing is pushed")
	f.requireLive(t, site, first.ID)
	assert.Equal(t, models.StaticDeployActive, f.stored(t, first.ID).State)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, second.ID).State)
	assert.Nil(t, f.activation(t, site))
	assert.True(t, f.listed(t, site, second.ID).Previous)

	// The shape has nothing more than the list promises.
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	var keys map[string]any
	require.NoError(t, json.Unmarshal(raw, &keys))
	assert.Len(t, keys, 10)
	for _, key := range []string{"id", "created_at", "files", "bytes", "note", "live", "previous", "stored_bytes", "incomplete", "notices"} {
		assert.Contains(t, keys, key)
	}
}

// What is stored and answered is what the node serves in the end, not what
// was asked for.
func TestActivateReleaseFollowsTheNode(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.served(t)
	// A change over SFTP, right after the switch.
	f.svc.WithSiteDialer(func(next staticsite.SiteDialer) staticsite.SiteDialer {
		return func(ctx context.Context, node uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			if f.site(t, site.ID).ActiveRelease.String() == first.String() {
				f.node.set(func(n *deployNode) { n.makeLive(site.Name, second.String()) })
			}
			return next(ctx, node)
		}
	})
	got, err := f.svc.Activate(t.Context(), site, first, false, nil)
	require.NoError(t, err)
	assert.Equal(t, second.String(), got.ID)
	assert.True(t, got.Live)
	f.requireLive(t, site, second)
}

func TestActivateReleaseOfASiteWithNoneLive(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	assert.False(t, f.listed(t, site, first).Live)
	got, err := f.svc.Activate(t.Context(), site, first, false, nil)
	require.NoError(t, err)
	assert.Equal(t, first.String(), got.ID)
	assert.True(t, got.Live)
	assert.False(t, got.Running)
	f.requireLive(t, site, first)
	static := models.StaticDocumentRoot(site.Name)
	assert.Equal(t, []string{
		"Activate " + site.Name, pushCall(site, static, site.Name), pushCall(parked, static, site.Name),
	}, f.node.takeCalls())
	assert.Nil(t, f.activation(t, site))

	// The version has no deploy. The account is still known to have had a
	// static site once this one is off, which decides the order of a resync.
	require.NoError(t, f.svc.Disable(t.Context(), f.domain(t, site.ID), false))
	has, err := repo.NewStaticSiteRepo(f.db).AccountHasAny(t.Context(), f.account.ID)
	require.NoError(t, err)
	assert.True(t, has)
}

// A first version can take minutes. The request is answered before, the
// work goes on without it and the list tells how it stands.
func TestActivateReleaseGoesOnAfterTheAnswer(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.kept(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond).WithAnswerTime(200*time.Millisecond, 5*time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	got, err := f.svc.Activate(ctx, site, first, false, nil)
	cancel()
	require.NoError(t, err)
	assert.True(t, got.Running)
	assert.Equal(t, first.String(), got.ID)
	assert.False(t, got.Live)
	assert.Equal(t, uint32(3), got.Files)
	assert.Equal(t, []string{"a single HTML file"}, got.Notices)
	require.NotNil(t, got.Activation)
	assert.Equal(t, staticsite.ActivationRunning, got.Activation.State)

	now := f.listed(t, site, first)
	assert.False(t, now.Live, "the node does not serve it yet")
	require.NotNil(t, now.Activation)
	assert.Equal(t, staticsite.ActivationRunning, now.Activation.State)
	assert.Nil(t, now.Activation.Error)
	assert.Nil(t, f.listed(t, site, second).Activation)

	f.node.set(func(n *deployNode) { n.neverLoads = false })
	require.Eventually(t, func() bool { return f.site(t, site.ID).Confirmed }, 5*time.Second, 5*time.Millisecond)
	f.requireLive(t, site, first)
	now = f.listed(t, site, first)
	assert.True(t, now.Live)
	assert.Nil(t, now.Activation)
}

// The page learns from the list why a first version did not go live, until
// another one does.
func TestActivateReleaseThatIsNotServed(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.kept(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(300*time.Millisecond, 10*time.Millisecond).WithAnswerTime(50*time.Millisecond, 5*time.Second)
	got, err := f.svc.Activate(t.Context(), site, first, false, nil)
	require.NoError(t, err)
	assert.True(t, got.Running)
	require.Eventually(t, func() bool { a := f.activation(t, site); return a != nil && !a.Running }, 5*time.Second, 5*time.Millisecond)
	f.requireTakenBack(t, site, parked)
	assert.False(t, f.isStatic(site))
	assert.False(t, f.isStatic(parked))
	now := f.listed(t, site, first)
	assert.False(t, now.Live)
	require.NotNil(t, now.Activation)
	assert.Equal(t, staticsite.ActivationFailed, now.Activation.State)
	require.NotNil(t, now.Activation.Error)
	assert.Equal(t, "vhost_not_confirmed", now.Activation.Error.Code)
	assert.NotEmpty(t, now.Activation.Error.Message)

	// A quick failure is the answer itself, and in the list as well.
	f.svc.WithAnswerTime(5*time.Second, 5*time.Second)
	_, err = f.svc.Activate(t.Context(), site, second, false, nil)
	require.ErrorIs(t, err, staticsite.ErrVhostNotConfirmed)
	assert.Nil(t, f.listed(t, site, first).Activation)
	assert.Equal(t, staticsite.ActivationFailed, f.listed(t, site, second).Activation.State)

	// The failure says nothing about a site that a deploy made live since.
	f.node.set(func(n *deployNode) { n.neverLoads = false })
	dep := f.finish(t, site)
	f.start(t)
	f.waitState(t, dep.ID, models.StaticDeployActive)
	assert.NotNil(t, f.activation(t, site))
	assert.Nil(t, f.listed(t, site, second).Activation)

	_, err = f.svc.Activate(t.Context(), site, second, false, nil)
	require.NoError(t, err)
	assert.Nil(t, f.activation(t, site))
	assert.True(t, f.listed(t, site, second).Live)
}

func TestActivateReleaseTheNodeRefuses(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.served(t)
	other, unserved, _ := f.kept(t)
	refuse := func(e *agentv1.SiteError) {
		f.node.set(func(n *deployNode) {
			n.onActivate = func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
				return &agentv1.ActivateSiteResponse{Error: e}, nil
			}
		})
	}
	for code, want := range map[string]string{
		"config_invalid": "config_invalid", "rules_rejected": "rules_rejected", "quota_exceeded": "quota_exceeded",
		"path_conflict": "path_conflict", "something_new": "deploy_refused", "": "deploy_refused",
	} {
		refuse(&agentv1.SiteError{Code: code, Message: "bad\x00 %d" + strings.Repeat("x", 5000), Line: 7})
		for _, c := range []struct {
			site    *models.Domain
			release uuid.UUID
		}{{site, first}, {other, unserved}} {
			_, err := f.svc.Activate(t.Context(), c.site, c.release, false, nil)
			var refused *staticsite.RefusedError
			require.ErrorAs(t, err, &refused, code)
			assert.Equal(t, want, refused.Why.Code)
			assert.Equal(t, 7, refused.Why.Line)
			assert.True(t, strings.HasPrefix(refused.Why.Message, "bad? %dxxx"), refused.Why.Message[:20])
			assert.LessOrEqual(t, len(refused.Why.Message), 1000)
			assert.NotContains(t, err.Error(), "xxx", "the customer's text stays out of errors, which are logged")
		}
		f.requireLive(t, site, second)
		assert.Nil(t, f.activation(t, site), "the site serves what it did")
		f.requireTakenBack(t, other)
		now := f.listed(t, other, unserved)
		require.NotNil(t, now.Activation)
		assert.Equal(t, want, now.Activation.Error.Code)
		assert.Equal(t, 7, now.Activation.Error.Line)
	}
	f.node.set(func(n *deployNode) { n.onActivate = nil })
	_, err := f.svc.Activate(t.Context(), site, uuid.New(), false, nil)
	require.ErrorIs(t, err, staticsite.ErrReleaseMissing)
	f.requireLive(t, site, second)
}

// Each call to the node can lose its answer, before or after the node did
// what was asked.
func TestActivateReleaseWhenAnAnswerIsLost(t *testing.T) {
	down := status.Error(codes.Unavailable, "connection lost")
	// lose makes the node carry out Activate, or not, and lose the answer.
	lose := func(f *siteFixture, carriedOut bool) {
		f.node.set(func(n *deployNode) {
			n.onActivate = func(_ context.Context, req *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
				if carriedOut {
					n.set(func(n *deployNode) { n.makeLive(req.GetDomain(), req.GetReleaseId()) })
				}
				return nil, down
			}
		})
	}
	for _, served := range []bool{true, false} {
		name := map[bool]string{true: "served", false: "none live"}[served]
		start := func(t *testing.T) (*siteFixture, *models.Domain, uuid.UUID, func()) {
			f := setupSites(t)
			if served {
				site, first, second := f.served(t)
				return f, site, first, func() { f.requireLive(t, site, second) }
			}
			site, first, _ := f.kept(t)
			return f, site, first, func() { f.requireTakenBack(t, site) }
		}
		t.Run(name+", switched", func(t *testing.T) {
			f, site, release, _ := start(t)
			lose(f, true)
			got, err := f.svc.Activate(t.Context(), site, release, false, nil)
			require.NoError(t, err)
			assert.True(t, got.Live)
			assert.Equal(t, []string{}, got.Notices)
			f.requireLive(t, site, release)
		})
		t.Run(name+", not switched", func(t *testing.T) {
			f, site, release, unchanged := start(t)
			lose(f, false)
			_, err := f.svc.Activate(t.Context(), site, release, false, nil)
			require.ErrorIs(t, err, staticsite.ErrNodeUnavailable)
			unchanged()
			if a := f.activation(t, site); served {
				assert.Nil(t, a)
			} else {
				assert.Equal(t, "node_unavailable", a.ErrorCode)
			}
		})
		t.Run(name+", switched and then away", func(t *testing.T) {
			f, site, release, _ := start(t)
			lose(f, true)
			f.node.set(func(n *deployNode) { n.listErr = down })
			_, err := f.svc.Activate(t.Context(), site, release, false, nil)
			require.ErrorIs(t, err, staticsite.ErrNodeUnavailable)
			_, err = f.svc.Releases(t.Context(), site)
			require.ErrorIs(t, err, staticsite.ErrNodeUnavailable, "the panel alone calls nothing live")
			f.node.set(func(n *deployNode) { n.listErr, n.onActivate = nil, nil })
			assert.Equal(t, served, f.listed(t, site, release).Live)
			if served {
				f.requireLive(t, site, release)
			}
		})
		t.Run(name+", another answer", func(t *testing.T) {
			f, site, release, unchanged := start(t)
			f.node.set(func(n *deployNode) { n.activateAs = uuid.NewString() })
			_, err := f.svc.Activate(t.Context(), site, release, false, nil)
			require.ErrorIs(t, err, staticsite.ErrNodeUnavailable)
			f.node.set(func(n *deployNode) { n.activateAs, n.activateIdle = "", true })
			_, err = f.svc.Activate(t.Context(), site, release, false, nil)
			require.ErrorIs(t, err, staticsite.ErrNodeUnavailable)
			unchanged()
		})
		t.Run(name+", the list after it", func(t *testing.T) {
			f, site, release, _ := start(t)
			f.node.set(func(n *deployNode) { n.listErr = down })
			got, err := f.svc.Activate(t.Context(), site, release, false, nil)
			require.NoError(t, err)
			assert.Equal(t, release.String(), got.ID)
			assert.True(t, got.Live, "the node said so when it switched")
			assert.Equal(t, uint32(3), got.Files)
			f.requireLive(t, site, release)
		})
	}
	t.Run("the confirmation", func(t *testing.T) {
		f := setupSites(t)
		site, release, _ := f.kept(t)
		f.svc.WithConfirmTime(5*time.Second, 10*time.Millisecond)
		f.node.set(func(n *deployNode) { n.siteErr = down })
		done := f.activateAsync(t, site, release)
		f.waitStatic(t, site)
		time.Sleep(50 * time.Millisecond)
		f.node.set(func(n *deployNode) { n.siteErr = nil })
		got := <-done
		require.NoError(t, got.err)
		f.requireLive(t, site, release)
	})
	t.Run("no such service", func(t *testing.T) {
		f := setupSites(t)
		site, release, _ := f.kept(t)
		old := status.Error(codes.Unimplemented, "unknown service")
		f.node.set(func(n *deployNode) {
			n.listErr = old
			n.onActivate = func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
				return nil, old
			}
		})
		_, err := f.svc.Activate(t.Context(), site, release, false, nil)
		require.ErrorIs(t, err, staticsite.ErrNodeUnsupported)
		_, err = f.svc.Releases(t.Context(), site)
		require.ErrorIs(t, err, staticsite.ErrNodeUnsupported)
	})
}

func TestActivateReleaseTwoAtOnce(t *testing.T) {
	for _, served := range []bool{true, false} {
		f := setupSites(t)
		site, first, second := f.kept(t)
		if served {
			site, first, second = f.served(t)
		}
		arrived, leave := f.holdActivate(t, false)
		done := f.activateAsync(t, site, first)
		<-arrived
		// Another panel process gets the same answer.
		for _, svc := range []*staticsite.Service{f.svc, f.newService(f.db)} {
			for _, release := range []uuid.UUID{first, second} {
				_, err := svc.Activate(t.Context(), site, release, false, nil)
				require.ErrorIs(t, err, staticsite.ErrActivationRunning)
			}
		}
		leave()
		got := <-done
		require.NoError(t, got.err)
		f.requireLive(t, site, first)
		_, err := f.svc.Activate(t.Context(), site, second, false, nil)
		require.NoError(t, err)
		f.requireLive(t, site, second)
	}
}

// Many at once: the panel and the node agree in the end, whoever won.
func TestActivateReleaseManyAtOnce(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.served(t)
	for range 10 {
		var wg sync.WaitGroup
		for _, release := range []uuid.UUID{first, second, first, second} {
			wg.Go(func() {
				_, err := f.svc.Activate(t.Context(), site, release, false, nil)
				if err != nil {
					assert.ErrorIs(t, err, staticsite.ErrActivationRunning)
				}
			})
		}
		wg.Wait()
		f.node.mu.Lock()
		live := f.node.live[site.Name]
		f.node.mu.Unlock()
		f.requireLive(t, site, uuid.MustParse(live))
		require.Nil(t, f.activation(t, site))
	}
}

func TestActivateReleaseBesideADeploy(t *testing.T) {
	t.Run("a deploy is applying", func(t *testing.T) {
		f := setupSites(t)
		site, first, second := f.served(t)
		f.finish(t, site)
		_, err := f.svc.Activate(t.Context(), site, first, false, nil)
		require.ErrorIs(t, err, staticsite.ErrDeployRunning)
		assert.Empty(t, f.node.takeCalls())
		f.requireLive(t, site, second)
		assert.Nil(t, f.activation(t, site))
	})
	for _, served := range []bool{true, false} {
		t.Run("a deploy starts meanwhile", func(t *testing.T) {
			f := setupSites(t)
			f.node.set(func(n *deployNode) { n.keep = 9 })
			site, first, _ := f.kept(t)
			if served {
				site, first, _ = f.served(t)
			}
			f.start(t)
			arrived, leave := f.holdActivate(t, true)
			done := f.activateAsync(t, site, first)
			<-arrived
			dep := f.finish(t, site)
			time.Sleep(200 * time.Millisecond)
			assert.Zero(t, f.node.deployCount(), "the deploy waits for the activation")
			leave()
			got := <-done
			require.NoError(t, got.err)
			f.waitState(t, dep.ID, models.StaticDeployActive)
			f.requireLive(t, site, dep.ID)
			assert.Equal(t, dep.ID.String(), f.node.live[site.Name])
		})
	}
}

func TestActivateReleaseWhileTheSiteIsTurnedOff(t *testing.T) {
	for _, served := range []bool{true, false} {
		for _, again := range []bool{false, true} {
			f := setupSites(t)
			site, first, _ := f.kept(t)
			if served {
				site, first, _ = f.served(t)
			}
			arrived, leave := f.holdActivate(t, true)
			done := f.activateAsync(t, site, first)
			<-arrived
			require.NoError(t, f.svc.Disable(t.Context(), f.domain(t, site.ID), false))
			if again {
				f.turnOn(t, site)
			}
			f.node.takeCalls()
			leave()
			got := <-done
			if again {
				require.ErrorIs(t, got.err, staticsite.ErrSuperseded, "the site is another one now")
				f.requireTakenBack(t, site)
				assert.Nil(t, f.activation(t, site))
			} else {
				require.ErrorIs(t, got.err, staticsite.ErrStaticSiteOff)
				assert.Nil(t, f.site(t, site.ID))
				assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot)
			}
			assert.Empty(t, f.node.takeCalls(), "nothing is pushed for a site that was turned off")
		}
	}
}

func TestActivateReleaseTurnedOffDuringTheConfirmation(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
	done := f.activateAsync(t, site, first)
	f.waitStatic(t, parked)
	require.NoError(t, f.svc.Disable(t.Context(), f.domain(t, site.ID), false))
	got := <-done
	require.ErrorIs(t, got.err, staticsite.ErrStaticSiteOff)
	assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot)
	assert.Equal(t, site.DocumentRoot, f.domain(t, parked.ID).DocumentRoot)
	assert.False(t, f.isStatic(site))
	assert.False(t, f.isStatic(parked))
}

func TestActivateReleaseOfARemovedDomain(t *testing.T) {
	for _, served := range []bool{true, false} {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		if served {
			site, first, _ = f.served(t)
		}
		arrived, leave := f.holdActivate(t, true)
		done := f.activateAsync(t, site, first)
		<-arrived
		require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), site.ID))
		f.node.takeCalls()
		leave()
		got := <-done
		require.ErrorIs(t, got.err, staticsite.ErrDomainGone)
		assert.Empty(t, f.node.takeCalls())
		_, err := f.svc.Activate(t.Context(), site, first, false, nil)
		require.ErrorIs(t, err, staticsite.ErrDomainGone)
		require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, first, nil), staticsite.ErrDomainGone)
		assert.Empty(t, f.node.takeCalls())
	}
}

func TestActivateReleaseOfASuspendedAccount(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	setStatus := func(to string) { f.exec(t, `UPDATE accounts SET status=$2 WHERE id=$1`, f.account.ID, to) }
	setStatus(models.StatusSuspended)
	_, err := f.svc.Activate(t.Context(), site, first, false, nil)
	require.ErrorIs(t, err, staticsite.ErrAccountSuspended)
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, first, nil), staticsite.ErrAccountSuspended)
	assert.Empty(t, f.node.takeCalls())
	setStatus(models.StatusActive)

	// The node heard of the suspension first.
	f.node.set(func(n *deployNode) {
		n.onActivate = func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
			_, err := f.db.ExecContext(context.Background(), `UPDATE accounts SET status='suspended' WHERE id=$1`, f.account.ID)
			return nil, errors.Join(err, status.Error(codes.FailedPrecondition, "the account is suspended"))
		}
	})
	_, err = f.svc.Activate(t.Context(), site, first, false, nil)
	require.ErrorIs(t, err, staticsite.ErrAccountSuspended)
	f.requireTakenBack(t, site)
	setStatus(models.StatusActive)

	// Suspended while the node is asked whether it serves the version.
	f.node.set(func(n *deployNode) { n.onActivate, n.neverLoads = nil, true })
	f.svc.WithConfirmTime(500*time.Millisecond, 10*time.Millisecond)
	done := f.activateAsync(t, site, first)
	f.waitStatic(t, site)
	setStatus(models.StatusSuspended)
	got := <-done
	require.ErrorIs(t, got.err, staticsite.ErrAccountSuspended)
	f.requireTakenBack(t, site)
	assert.Equal(t, "account_suspended", f.activation(t, site).ErrorCode)
}

// Somebody else published another version meanwhile: the answer is what is
// live now.
func TestActivateReleaseSuperseded(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.kept(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
	done := f.activateAsync(t, site, first)
	f.waitStatic(t, site)
	f.node.set(func(n *deployNode) { n.makeLive(site.Name, second.String()) })
	row := f.site(t, site.ID)
	row.ActiveRelease, row.Confirmed = &second, true
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), row))
	got := <-done
	require.NoError(t, got.err)
	assert.Equal(t, second.String(), got.out.ID)
	assert.True(t, got.out.Live)
	assert.False(t, got.out.Running)
	f.requireLive(t, site, second)
	assert.Nil(t, f.activation(t, site))
}

// die leaves an activation as a panel that died did.
func (f *siteFixture) die(t *testing.T, site *models.Domain, release uuid.UUID) {
	t.Helper()
	require.NoError(t, repo.NewStaticActivationRepo(f.db).Start(t.Context(), site.ID, release, uuid.New(), time.Minute))
	f.exec(t, `UPDATE static_activations SET running_until=NOW() - INTERVAL '1 second' WHERE domain_id=$1`, site.ID)
}

func TestActivateReleaseLeftByADeadPanel(t *testing.T) {
	t.Run("served, after the switch on the node", func(t *testing.T) {
		f := setupSites(t)
		site, first, _ := f.served(t)
		f.die(t, site, first)
		f.node.set(func(n *deployNode) { n.makeLive(site.Name, first.String()) })
		require.NoError(t, f.svc.FinishAbandoned(t.Context()))
		f.requireLive(t, site, first)
		assert.Nil(t, f.activation(t, site))
	})
	t.Run("served, before it", func(t *testing.T) {
		f := setupSites(t)
		site, first, second := f.served(t)
		f.die(t, site, first)
		require.NoError(t, f.svc.FinishAbandoned(t.Context()))
		f.requireLive(t, site, second)
		assert.Empty(t, f.node.takeCalls(), "an old wish is not carried out on a site that works")
		assert.Nil(t, f.activation(t, site))
	})
	t.Run("none live, at any point before the confirmation", func(t *testing.T) {
		for _, at := range []string{"claimed", "switched on the node", "roots switched"} {
			f := setupSites(t)
			site, first, _ := f.kept(t)
			f.die(t, site, first)
			switch at {
			case "switched on the node":
				f.node.set(func(n *deployNode) { n.makeLive(site.Name, first.String()) })
			case "roots switched":
				require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{
					DomainID: site.ID, SPAMode: models.StaticSPAModeAuto, PreviousDocumentRoot: &site.DocumentRoot, ActiveRelease: &first,
				}))
				f.exec(t, `UPDATE domains SET document_root=$2 WHERE id=$1`, site.ID, models.StaticDocumentRoot(site.Name))
				f.exec(t, `UPDATE static_sites SET updated_at=NOW() - INTERVAL '11 minutes' WHERE domain_id=$1`, site.ID)
			}
			require.NoError(t, f.svc.FinishAbandoned(t.Context()), at)
			f.requireLive(t, site, first)
			assert.Nil(t, f.activation(t, site))
			assert.Len(t, f.node.takeCalls(), 2, "one Activate and one push: %s", at)
		}
	})
	t.Run("none live, and the node does not answer", func(t *testing.T) {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		f.die(t, site, first)
		require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{
			DomainID: site.ID, SPAMode: models.StaticSPAModeAuto, PreviousDocumentRoot: &site.DocumentRoot, ActiveRelease: &first,
		}))
		f.exec(t, `UPDATE domains SET document_root=$2 WHERE id=$1`, site.ID, models.StaticDocumentRoot(site.Name))
		f.node.set(func(n *deployNode) {
			n.onActivate = func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
				return nil, status.Error(codes.Unavailable, "down")
			}
		})
		require.ErrorIs(t, f.svc.FinishAbandoned(t.Context()), staticsite.ErrNodeUnavailable)
		f.requireTakenBack(t, site)
		assert.Equal(t, "node_unavailable", f.activation(t, site).ErrorCode)
		require.NoError(t, f.svc.FinishAbandoned(t.Context()), "tried once")
	})
	t.Run("a deploy came after it", func(t *testing.T) {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		f.die(t, site, first)
		dep := f.finish(t, site)
		require.NoError(t, f.svc.FinishAbandoned(t.Context()))
		assert.Empty(t, f.node.takeCalls())
		assert.Nil(t, f.activation(t, site))
		f.start(t)
		f.waitState(t, dep.ID, models.StaticDeployActive)
		f.requireLive(t, site, dep.ID)
	})
	t.Run("the domain is gone", func(t *testing.T) {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		f.die(t, site, first)
		require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), site.ID))
		require.NoError(t, f.svc.FinishAbandoned(t.Context()))
		assert.Empty(t, f.node.takeCalls())
		assert.Nil(t, f.activation(t, site))
	})
	t.Run("the next panel stops as well", func(t *testing.T) {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		f.die(t, site, first)
		f.node.set(func(n *deployNode) { n.neverLoads = true })
		f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
		_, stop := f.start(t)
		f.waitStatic(t, site)
		stop()
		a := f.activation(t, site)
		require.NotNil(t, a)
		assert.True(t, a.Running)
		assert.Equal(t, models.StaticDocumentRoot(site.Name), f.domain(t, site.ID).DocumentRoot, "left to the next one")
		f.node.set(func(n *deployNode) { n.neverLoads = false })
		f.start(t) // at once, as the one that stopped gave it back
		require.Eventually(t, func() bool { return f.site(t, site.ID).Confirmed }, 5*time.Second, 5*time.Millisecond)
		f.requireLive(t, site, first)
	})
}

// A panel that was held up past its time writes nothing: another one, or a
// deploy, may be at work on the site by then.
func TestActivateReleaseHeldUpPastItsTime(t *testing.T) {
	for _, served := range []bool{true, false} {
		f := setupSites(t)
		site, first, second := f.kept(t)
		if served {
			site, first, second = f.served(t)
		}
		before := f.site(t, site.ID)
		arrived, leave := f.holdActivate(t, false)
		done := f.activateAsync(t, site, first)
		<-arrived
		f.exec(t, `UPDATE static_activations SET running_until=NOW() - INTERVAL '1 second' WHERE domain_id=$1`, site.ID)
		f.node.set(func(n *deployNode) { n.activateIdle = true }) // what came since stays
		f.node.set(func(n *deployNode) { n.makeLive(site.Name, second.String()) })
		leave()
		got := <-done
		require.Error(t, got.err)
		now := f.site(t, site.ID)
		assert.Equal(t, before.ActiveRelease, now.ActiveRelease)
		assert.Equal(t, before.Confirmed, now.Confirmed)
	}
}

// A panic is the failure of one activation, not of the panel.
func TestActivateReleaseSurvivesAPanic(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	f.svc.WithSiteDialer(func(staticsite.SiteDialer) staticsite.SiteDialer {
		return func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			panic("no such client")
		}
	})
	_, err := f.svc.Activate(t.Context(), site, first, false, nil)
	require.ErrorContains(t, err, "no such client")
	assert.Equal(t, "internal_error", f.activation(t, site).ErrorCode)
	assert.Empty(t, f.activation(t, site).ErrorMessage, "nothing internal reaches the customer")
}

func TestReleasesOfADomainThatHasNone(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.served(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	_, err := f.svc.Releases(t.Context(), parked)
	require.ErrorIs(t, err, staticsite.ErrNotEligible, "its versions are those of its site")
	_, err = f.svc.Activate(t.Context(), parked, first, false, nil)
	require.ErrorIs(t, err, staticsite.ErrNotEligible)
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), parked, first, nil), staticsite.ErrNotEligible)

	off := f.addDomain(t, models.DomainTypeAddon, "plain", nil)
	f.node.takeCalls()
	releases, err := f.svc.Releases(t.Context(), off)
	require.NoError(t, err)
	assert.Empty(t, releases)
	_, err = f.svc.Activate(t.Context(), off, first, false, nil)
	require.ErrorIs(t, err, staticsite.ErrStaticSiteOff)
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), off, first, nil), staticsite.ErrStaticSiteOff)
	assert.Empty(t, f.node.takeCalls())
}

func TestDeleteRelease(t *testing.T) {
	f := setupSites(t)
	f.node.set(func(n *deployNode) { n.keep = 9 })
	site := f.addSite(t)
	first := f.finish(t, site)
	_, stop := f.start(t)
	f.waitState(t, first.ID, models.StaticDeployActive)
	second := f.finish(t, site)
	f.waitState(t, second.ID, models.StaticDeployActive)
	stop()

	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, second.ID, nil), staticsite.ErrReleaseLive)
	assert.Equal(t, models.StaticDeployActive, f.stored(t, second.ID).State)

	// The answer is lost, and asking again is fine.
	f.node.set(func(n *deployNode) { n.refuseDeletes = 1 })
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, first.ID, nil), staticsite.ErrNodeUnavailable)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, first.ID).State)
	for range 2 {
		require.NoError(t, f.svc.DeleteRelease(t.Context(), site, first.ID, nil))
		assert.Equal(t, models.StaticDeployRemoved, f.stored(t, first.ID).State)
	}
	assert.Equal(t, []string{second.ID.String()}, f.node.releasesOf(site.Name))
	f.requireLive(t, site, second.ID)

	// The version of a deploy that is being applied is the deploy's.
	third := f.finish(t, site)
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, third.ID, nil), staticsite.ErrDeployRunning)
}

// While a version is made live none is deleted: that one, the live one, and
// the one the node goes back to when it fails are all needed.
func TestDeleteReleaseDuringAnActivation(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.served(t)
	third := uuid.New()
	f.node.set(func(n *deployNode) { n.releases[site.Name] = append(n.releases[site.Name], third.String()) })
	arrived, leave := f.holdActivate(t, false)
	done := f.activateAsync(t, site, first)
	<-arrived
	for _, release := range []uuid.UUID{first, second, third} {
		require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, release, nil), staticsite.ErrActivationRunning)
	}
	assert.Len(t, f.node.releasesOf(site.Name), 3)
	leave()
	require.NoError(t, (<-done).err)
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, first, nil), staticsite.ErrReleaseLive)
	require.NoError(t, f.svc.DeleteRelease(t.Context(), site, third, nil))

	// A switch that a dead panel left is published again: its version stays.
	other := f.addSite(t)
	left := f.abandon(t, other, "1 minute")
	f.node.set(func(n *deployNode) { n.live[other.Name] = "" })
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), other, left, nil), staticsite.ErrActivationRunning)
}

// Recovery of an earlier switch can take the version back while it is being
// activated. The list then says that it did not go live.
func TestActivateReleaseTakenBackMeanwhile(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
	done := f.activateAsync(t, site, first)
	f.waitStatic(t, site)
	row := f.site(t, site.ID)
	row.ActiveRelease = nil
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), row))
	got := <-done
	require.ErrorIs(t, got.err, staticsite.ErrSuperseded)
	now := f.listed(t, site, first)
	require.NotNil(t, now.Activation)
	assert.Equal(t, staticsite.ActivationFailed, now.Activation.State)
	assert.Equal(t, "vhost_not_confirmed", now.Activation.Error.Code)
}

// The database goes away before or after the node switched. An error of the
// panel is not called the node's, and whatever was recorded by then, the
// next reading or the next panel puts right.
func TestActivateReleaseWithoutTheDatabase(t *testing.T) {
	for _, served := range []bool{true, false} {
		for _, asked := range []bool{false, true} {
			t.Run(fmt.Sprintf("served %v, node asked %v", served, asked), func(t *testing.T) {
				f := setupSites(t)
				site, first, _ := f.kept(t)
				if served {
					site, first, _ = f.served(t)
				}
				connector, err := pq.NewConnector(os.Getenv("DATABASE_URL"))
				require.NoError(t, err)
				broken := &breakableDB{Connector: connector}
				db := sql.OpenDB(broken)
				db.SetMaxIdleConns(-1)
				t.Cleanup(func() { _ = db.Close() })
				svc := f.newService(db)
				if asked {
					f.node.set(func(n *deployNode) {
						n.onActivate = func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
							broken.down.Store(true)
							return nil, nil
						}
					})
				} else {
					svc.WithSiteDialer(func(next staticsite.SiteDialer) staticsite.SiteDialer {
						return func(ctx context.Context, node uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
							broken.down.Store(true)
							return next(ctx, node)
						}
					})
				}
				_, err = svc.Activate(t.Context(), site, first, false, nil)
				require.Error(t, err)
				require.NotErrorIs(t, err, staticsite.ErrNodeUnavailable)
				if !asked {
					assert.Empty(t, f.node.takeCalls())
				}
				f.node.set(func(n *deployNode) { n.onActivate = nil })
				require.NotNil(t, f.activation(t, site))
				f.exec(t, `UPDATE static_activations SET running_until=NOW() WHERE domain_id=$1`, site.ID)
				require.NoError(t, f.svc.FinishAbandoned(t.Context()))
				assert.Nil(t, f.activation(t, site))
				assert.Equal(t, asked || !served, f.listed(t, site, first).Live)
				f.requireLive(t, site, uuid.MustParse(f.node.live[site.Name]))
			})
		}
	}
}

// A panel that lost an activation to another one leaves the switch to it.
func TestActivateReleaseTakenOver(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
	done := f.activateAsync(t, site, first)
	f.waitStatic(t, site)
	f.exec(t, `UPDATE static_activations SET running_until=NOW() - INTERVAL '1 second' WHERE domain_id=$1`, site.ID)
	next := uuid.New()
	require.NoError(t, repo.NewStaticActivationRepo(f.db).TakeOver(t.Context(), site.ID, f.activation(t, site).Holder, next, time.Minute))
	f.node.set(func(n *deployNode) { n.neverLoads = false })
	got := <-done
	require.ErrorIs(t, got.err, staticsite.ErrSuperseded)
	row := f.site(t, site.ID)
	assert.Equal(t, first, *row.ActiveRelease)
	assert.False(t, row.Confirmed)
	assert.Equal(t, models.StaticDocumentRoot(site.Name), f.domain(t, site.ID).DocumentRoot)
	assert.Equal(t, next, f.activation(t, site).Holder)
	assert.True(t, f.activation(t, site).Running)
}
