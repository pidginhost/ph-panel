package staticsite_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// abandon leaves site as a panel that died did: switched to a version the
// node made live and not confirmed, for age.
func (f *siteFixture) abandon(t *testing.T, site *models.Domain, age string) uuid.UUID {
	t.Helper()
	release := f.onNode(site)
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{
		DomainID: site.ID, SPAMode: models.StaticSPAModeAuto, PreviousDocumentRoot: &site.DocumentRoot, ActiveRelease: &release,
	}))
	f.exec(t, `UPDATE domains SET document_root=$2 WHERE id=$1`, site.ID, models.StaticDocumentRoot(site.Name))
	f.exec(t, `UPDATE static_sites SET updated_at=NOW() - $2::interval WHERE domain_id=$1`, site.ID, age)
	return release
}

// holdPush keeps the first push of d waiting until the returned function
// is called, and reports on the channel that it arrived.
func (f *siteFixture) holdPush(t *testing.T, d *models.Domain) (<-chan struct{}, func()) {
	arrived, leave := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	var left sync.Once
	f.node.set(func(n *deployNode) {
		n.beforePush = func(pushed *agentv1.Domain) {
			if pushed.GetName() == d.Name && held.CompareAndSwap(false, true) {
				close(arrived)
				<-leave
			}
		}
	})
	release := func() { left.Do(func() { close(leave) }) }
	t.Cleanup(release)
	return arrived, release
}

// While a runner is held by one abandoned site, another panel finishes the
// next one and the customer changes it. The runner must not put back what
// it saw before.
func TestRunnerLeavesASiteThatIsNoLongerAbandoned(t *testing.T) {
	for _, again := range []bool{false, true} {
		name := "another version since"
		if again {
			name = "off and on again since"
		}
		t.Run(name, func(t *testing.T) {
			f := setupSites(t)
			held, site := f.addSite(t), f.addSite(t)
			f.abandon(t, held, "12 minutes")
			old := f.abandon(t, site, "11 minutes")
			arrived, leave := f.holdPush(t, held)
			_, stop := f.start(t)
			<-arrived

			other := f.newService(f.db)
			require.NoError(t, other.Publish(t.Context(), site, old))
			next := old
			if again {
				require.NoError(t, other.Disable(t.Context(), f.domain(t, site.ID), false))
				f.turnOn(t, site)
			} else {
				next = f.onNode(site)
				require.NoError(t, other.Publish(t.Context(), site, next))
			}
			leave()
			require.Eventually(t, func() bool { return f.site(t, held.ID).Confirmed }, 10*time.Second, 5*time.Millisecond)
			time.Sleep(200 * time.Millisecond)
			stop()
			if again {
				f.requireTakenBack(t, site)
				assert.False(t, f.isStatic(site))
				return
			}
			f.requireLive(t, site, next)
		})
	}
}

// Two panels do not finish the same site.
func TestRunnerTwoPanelsShareTheAbandonedSites(t *testing.T) {
	for _, undoing := range []bool{false, true} {
		name := "a switch"
		if undoing {
			name = "an undoing"
		}
		t.Run(name, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			release := f.abandon(t, site, "11 minutes")
			want := pushCall(site, models.StaticDocumentRoot(site.Name), site.Name)
			if undoing {
				f.exec(t, `UPDATE domains SET document_root=$2 WHERE id=$1`, site.ID, site.DocumentRoot)
				f.exec(t, `UPDATE static_sites SET active_release=NULL WHERE domain_id=$1`, site.ID)
				want = pushCall(site, site.DocumentRoot, "")
			}
			arrived, leave := f.holdPush(t, site)

			// The second panel has its list before the first one starts, and
			// goes on when the first is at work on the site.
			listed, goOn := make(chan struct{}), make(chan struct{})
			connections := 0
			db := f.hooked(t, func() error {
				if connections++; connections == 2 {
					close(listed)
					<-goOn
				}
				return nil
			})
			second := make(chan error, 1)
			go func() { second <- f.newService(db).FinishAbandoned(context.WithoutCancel(t.Context())) }()
			<-listed
			first := make(chan error, 1)
			go func() { first <- f.svc.FinishAbandoned(context.WithoutCancel(t.Context())) }()
			<-arrived
			close(goOn)
			require.NoError(t, <-second)
			leave()
			require.NoError(t, <-first)
			assert.Equal(t, []string{want}, f.node.takeCalls())
			if undoing {
				f.requireTakenBack(t, site)
			} else {
				f.requireLive(t, site, release)
			}
		})
	}
}

// A node that does not answer holds its own sites, not those of others,
// and only a few sites are worked on at once.
func TestRunnerFinishesAbandonedSitesSideBySide(t *testing.T) {
	f := setupSites(t)
	var hanging []*models.Domain
	for range 5 {
		d := f.addSite(t)
		f.abandon(t, d, "12 minutes")
		hanging = append(hanging, d)
	}
	var atWork, most atomic.Int32
	leave := make(chan struct{})
	var left sync.Once
	release := func() { left.Do(func() { close(leave) }) }
	t.Cleanup(release)
	f.node.set(func(n *deployNode) {
		n.beforePush = func(d *agentv1.Domain) {
			now := atWork.Add(1)
			defer atWork.Add(-1)
			for m := most.Load(); now > m && !most.CompareAndSwap(m, now); m = most.Load() {
			}
			<-leave
		}
	})
	f.start(t)
	require.Eventually(t, func() bool { return atWork.Load() == 4 }, 5*time.Second, 5*time.Millisecond)
	time.Sleep(200 * time.Millisecond)
	release()
	for _, d := range hanging {
		require.Eventually(t, func() bool { return f.site(t, d.ID).Confirmed }, 10*time.Second, 5*time.Millisecond)
	}
	assert.Equal(t, int32(4), most.Load())
}

// A panel that stops while it finishes an abandoned switch leaves it to
// the next panel.
func TestRunnerStopLeavesAnAbandonedSwitch(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	release := f.abandon(t, site, "11 minutes")
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	_, stop := f.start(t)
	f.waitStatic(t, site)
	stop()
	row := f.site(t, site.ID)
	require.NotNil(t, row.ActiveRelease)
	assert.Equal(t, release, *row.ActiveRelease)
	assert.Equal(t, models.StaticDocumentRoot(site.Name), f.domain(t, site.ID).DocumentRoot)

	f.node.set(func(n *deployNode) { n.neverLoads = false })
	f.exec(t, `UPDATE static_sites SET updated_at=NOW() - INTERVAL '11 minutes' WHERE domain_id=$1`, site.ID)
	f.start(t)
	require.Eventually(t, func() bool { return f.site(t, site.ID).Confirmed }, 10*time.Second, 5*time.Millisecond)
	f.requireLive(t, site, release)
}

// An undoing that did not reach the node is not forgotten: the node may
// load the new site later. A panel started after it sends it again.
func TestRunnerSendsAnUndoingUntilTheNodeFollows(t *testing.T) {
	restores := func(d *agentv1.Domain) bool { return d.GetStaticSite() == nil }
	for name, fail := range map[string]func(n *deployNode, site, parked string){
		"rejected": func(n *deployNode, _, _ string) {
			n.dropPush = func(d *agentv1.Domain) (*agentv1.ChangeResult, error) {
				if restores(d) {
					return &agentv1.ChangeResult{Message: "not now"}, nil
				}
				return nil, nil
			}
		},
		"not delivered": func(n *deployNode, _, _ string) {
			n.dropPush = func(d *agentv1.Domain) (*agentv1.ChangeResult, error) {
				if restores(d) {
					return nil, status.Error(codes.Unavailable, "node down")
				}
				return nil, nil
			}
		},
		"accepted, and still served": func(n *deployNode, site, _ string) {
			n.onPush = func(d *agentv1.Domain) {
				if restores(d) {
					n.set(func(n *deployNode) { n.staysLoaded = site })
				}
			}
		},
		"accepted, and the parked domain still served": func(n *deployNode, _, parked string) {
			n.staysLoaded = parked
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
			f.node.set(func(n *deployNode) {
				n.neverLoads = true
				fail(n, site.Name, parked.Name)
			})
			dep := f.finish(t, site)
			_, stop := f.start(t)
			assert.Equal(t, "vhost_not_confirmed", f.waitState(t, dep.ID, models.StaticDeployFailed).ErrorCode)
			stop()
			row := f.site(t, site.ID)
			assert.Nil(t, row.ActiveRelease)
			require.NotNil(t, row.PreviousDocumentRoot, "still to be sent")

			// The next panel; its first try fails as well and gives the
			// site ten more minutes.
			aged := func() {
				f.exec(t, `UPDATE static_sites SET updated_at=NOW() - INTERVAL '11 minutes' WHERE domain_id=$1`, site.ID)
			}
			aged()
			f.node.takeCalls()
			f.start(t)
			require.Eventually(t, func() bool {
				return time.Since(f.site(t, site.ID).UpdatedAt) < time.Minute
			}, 10*time.Second, 5*time.Millisecond)
			require.Eventually(t, func() bool { return len(f.node.takeCalls()) > 0 }, 10*time.Second, 5*time.Millisecond)
			// The tries of one push are at most half a second apart.
			last := time.Now()
			require.Eventually(t, func() bool {
				if len(f.node.takeCalls()) > 0 {
					last = time.Now()
				}
				return time.Since(last) > time.Second
			}, 15*time.Second, 5*time.Millisecond, "it is sent in every round")
			assert.NotNil(t, f.site(t, site.ID).PreviousDocumentRoot)

			f.node.set(func(n *deployNode) { n.neverLoads, n.dropPush, n.onPush, n.staysLoaded = false, nil, nil, "" })
			aged()
			require.Eventually(t, func() bool { return f.site(t, site.ID).PreviousDocumentRoot == nil },
				10*time.Second, 5*time.Millisecond)
			assert.False(t, f.isStatic(site))
			assert.False(t, f.isStatic(parked))
			f.requireTakenBack(t, site, parked)
		})
	}
}

// While the node is sent the restored roots, the site changes. That push may
// be the last to arrive: the node must still end with what is stored, and
// the undoing does not touch the new state.
func TestPublishDuringAnUndoing(t *testing.T) {
	for _, claimed := range []bool{false, true} {
		for _, change := range []string{"another version live", "turned off, then another folder", "off and on again with another folder"} {
			name := "the first undoing, "
			if claimed {
				name = "a claimed undoing, "
			}
			t.Run(name+change, func(t *testing.T) {
				f := setupSites(t)
				site := f.addSite(t)
				parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
				ctx := context.WithoutCancel(t.Context())
				f.node.set(func(n *deployNode) { n.neverLoads = true })
				undo := func() error {
					if err := f.svc.Publish(ctx, site, uuid.New()); !errors.Is(err, staticsite.ErrVhostNotConfirmed) {
						return fmt.Errorf("published: %w", err)
					}
					return nil
				}
				if claimed {
					f.node.set(func(n *deployNode) {
						n.dropPush = func(d *agentv1.Domain) (*agentv1.ChangeResult, error) {
							if d.GetStaticSite() == nil {
								return &agentv1.ChangeResult{Message: "not now"}, nil
							}
							return nil, nil
						}
					})
					require.NoError(t, undo())
					f.node.set(func(n *deployNode) { n.dropPush = nil })
					f.exec(t, `UPDATE static_sites SET updated_at=NOW() - INTERVAL '11 minutes' WHERE domain_id=$1`, site.ID)
					undo = func() error { return f.svc.FinishAbandoned(ctx) }
				}

				arrived, leave := make(chan struct{}), make(chan struct{})
				var held atomic.Bool
				f.node.set(func(n *deployNode) {
					n.beforePush = func(d *agentv1.Domain) {
						if d.GetName() == site.Name && d.GetStaticSite() == nil && held.CompareAndSwap(false, true) {
							close(arrived)
							<-leave
						}
					}
				})
				done := make(chan error, 1)
				go func() { done <- undo() }()
				<-arrived

				root := "elsewhere"
				other := f.newService(f.db)
				next := f.onNode(site)
				if change == "another version live" {
					f.node.set(func(n *deployNode) { n.neverLoads = false })
					require.NoError(t, other.Publish(t.Context(), site, next))
					root = models.StaticDocumentRoot(site.Name)
				} else {
					require.NoError(t, other.Disable(t.Context(), f.domain(t, site.ID), false))
					require.NoError(t, repo.NewDomainRepo(f.db).SetDocumentRoot(t.Context(), site.ID, root))
					if change != "turned off, then another folder" {
						f.turnOn(t, site)
					}
				}
				f.takeNotices()
				close(leave)
				require.NoError(t, <-done)

				require.Eventually(t, func() bool { return f.pushedRoot(site) == root }, 5*time.Second, 5*time.Millisecond,
					"the node ends with the root that is stored")
				var undone []string
				if !claimed {
					undone = []string{site.Name}
				}
				assert.Equal(t, undone, f.takeNotices(), "sending the stored state again is no change")
				if change != "another version live" {
					assert.False(t, f.isStatic(site))
					calls := f.node.takeCalls()
					assert.Equal(t, []string{pushCall(parked, site.DocumentRoot, ""), pushCall(site, root, "")},
						calls[len(calls)-2:], "the order for a site that is not static")
					if row := f.site(t, site.ID); row != nil {
						assert.Nil(t, row.PreviousDocumentRoot)
					}
					return
				}
				require.Eventually(t, func() bool { return f.isStatic(site) && f.isStatic(parked) }, 5*time.Second, 5*time.Millisecond)
				f.requireLive(t, site, next)
				assert.NotNil(t, f.site(t, site.ID).PreviousDocumentRoot)
			})
		}
	}
}

func (f *siteFixture) pushedRoot(d *models.Domain) string {
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	return f.node.pushed[d.Name].GetDocumentRoot()
}

// The same for a switch that is taken up again: turned off while the node
// is sent the site, and perhaps on again, the domain ends as it is stored.
func TestFinishAbandonedWhileTheSiteIsTurnedOff(t *testing.T) {
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprintf("on again %t", again), func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			f.abandon(t, site, "11 minutes")
			arrived, leave := f.holdPush(t, site)
			done := make(chan error, 1)
			go func() { done <- f.svc.FinishAbandoned(context.WithoutCancel(t.Context())) }()
			<-arrived
			require.NoError(t, f.newService(f.db).Disable(t.Context(), f.domain(t, site.ID), false))
			want := staticsite.ErrStaticSiteOff
			if again {
				f.turnOn(t, site)
				want = staticsite.ErrSuperseded
			}
			f.takeNotices()
			// The node never serves the version, so only the change ends the wait.
			f.node.set(func(n *deployNode) { n.neverLoads = true })
			leave()
			require.ErrorIs(t, <-done, want)
			assert.Equal(t, site.DocumentRoot, f.pushedRoot(site))
			assert.False(t, f.isStatic(site))
			assert.Equal(t, []string{site.Name}, f.takeNotices(), "the switch taken up, not what corrected it")
		})
	}
}

// The same for turning off: while the node is sent the restored roots, the
// site is turned on again and gets a version, or a folder changes.
func TestDisableWhileTheSiteChanges(t *testing.T) {
	for _, change := range []string{
		"on again and live", "another folder", "another folder of the parked domain",
		"another folder of the parked domain, and on again and live",
	} {
		t.Run(change, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
			require.NoError(t, f.svc.Publish(t.Context(), site, f.onNode(site)))
			live := strings.HasSuffix(change, "live")
			held := site
			if strings.Contains(change, "parked") {
				held = parked
			}
			f.takeNotices()
			arrived, leave := f.holdPush(t, held)
			done := make(chan error, 1)
			go func() {
				done <- f.svc.Disable(context.WithoutCancel(t.Context()), f.domain(t, site.ID), false)
			}()
			<-arrived

			roots := map[*models.Domain]string{site: site.DocumentRoot, parked: site.DocumentRoot}
			if change == "another folder" {
				roots[site] = "elsewhere"
				require.NoError(t, repo.NewDomainRepo(f.db).SetDocumentRoot(t.Context(), site.ID, "elsewhere"))
			}
			if held == parked {
				roots[parked] = "elsewhere"
				require.NoError(t, repo.NewDomainRepo(f.db).SetAliasTarget(t.Context(), parked.ID, nil, "elsewhere"))
			}
			next := f.onNode(site)
			if live {
				f.turnOn(t, site)
				require.NoError(t, f.newService(f.db).Publish(t.Context(), site, next))
				roots[site] = models.StaticDocumentRoot(site.Name)
				if held == site {
					roots[parked] = roots[site]
				}
			}
			f.takeNotices()
			leave()
			require.NoError(t, <-done)

			for d, root := range roots {
				assert.Equal(t, root, f.pushedRoot(d), d.Type)
				assert.Equal(t, root == models.StaticDocumentRoot(site.Name), f.isStatic(d), d.Type)
			}
			own := []string{site.Name}
			if held == parked {
				own = []string{parked.Name, site.Name}
			}
			assert.Equal(t, own, f.takeNotices(), "sending the stored state again is no change")
			if live {
				calls := f.node.takeCalls()
				name := ""
				if held == site {
					name = site.Name
				}
				assert.Equal(t, []string{pushCall(site, roots[site], site.Name), pushCall(parked, roots[parked], name)},
					calls[len(calls)-2:], "the order for a static site")
				f.requireLive(t, site, next)
			}
		})
	}
}

// The push that corrects the node can itself be the last to arrive behind
// another change.
func TestDisableWhileItsCorrectionIsSent(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	require.NoError(t, f.svc.Publish(t.Context(), site, f.onNode(site)))
	arrived, leave := f.holdPush(t, site)
	done := make(chan error, 1)
	go func() {
		done <- f.svc.Disable(context.WithoutCancel(t.Context()), f.domain(t, site.ID), false)
	}()
	<-arrived
	other := f.newService(f.db)
	f.turnOn(t, site)
	require.NoError(t, other.Publish(t.Context(), site, f.onNode(site)))

	corrected, leaveCorrection := f.holdPush(t, site)
	leave()
	requireArrived(t, corrected)
	require.NoError(t, other.Disable(t.Context(), f.domain(t, site.ID), false))
	leaveCorrection()
	require.NoError(t, <-done)
	assert.False(t, f.isStatic(site))
	assert.False(t, f.isStatic(parked))
	assert.Equal(t, site.DocumentRoot, f.pushedRoot(site))
	assert.Equal(t, site.DocumentRoot, f.pushedRoot(parked))
}

// A late undoing finds the switch of another panel and sends it once more,
// while that panel takes its switch back.
func TestUndoingWhileItsCorrectionIsSent(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	ctx := context.WithoutCancel(t.Context())
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	undoing, leaveUndoing := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	f.node.set(func(n *deployNode) {
		n.beforePush = func(d *agentv1.Domain) {
			if d.GetName() == site.Name && d.GetStaticSite() == nil && held.CompareAndSwap(false, true) {
				close(undoing)
				<-leaveUndoing
			}
		}
	})
	first := make(chan error, 1)
	go func() { first <- f.svc.Publish(ctx, site, f.onNode(site)) }()
	requireArrived(t, undoing)

	other := f.newService(f.db).WithConfirmTime(2*time.Second, 10*time.Millisecond)
	second := make(chan error, 1)
	f.node.takeCalls()
	go func() { second <- other.Publish(ctx, site, f.onNode(site)) }()
	sent := pushCall(parked, models.StaticDocumentRoot(site.Name), site.Name)
	require.Eventually(t, func() bool { return slices.Contains(f.node.takeCalls(), sent) }, 5*time.Second, 5*time.Millisecond)
	corrected, leaveCorrection := f.holdPush(t, site)
	close(leaveUndoing)
	requireArrived(t, corrected)
	require.ErrorIs(t, <-second, staticsite.ErrVhostNotConfirmed)
	require.Nil(t, f.site(t, site.ID).PreviousDocumentRoot, "the node followed")
	f.node.takeCalls()
	leaveCorrection()
	require.ErrorIs(t, <-first, staticsite.ErrVhostNotConfirmed)
	sent = pushCall(site, models.StaticDocumentRoot(site.Name), site.Name)
	require.Eventually(t, func() bool { return slices.Contains(f.node.takeCalls(), sent) }, 5*time.Second, time.Millisecond)
	assert.False(t, f.isStatic(site))
	assert.False(t, f.isStatic(parked))
	f.requireTakenBack(t, site, parked)
}

func requireArrived(t *testing.T, arrived <-chan struct{}) {
	t.Helper()
	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the push did not come")
	}
}

// A new mode is sent in the background, where a later change can overtake it.
func TestNewModeWhileTheSiteChanges(t *testing.T) {
	for _, off := range []bool{false, true} {
		t.Run(fmt.Sprintf("turned off %t", off), func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
			require.NoError(t, f.svc.Publish(t.Context(), site, f.onNode(site)))
			arrived, leave := f.holdPush(t, site)
			_, err := f.svc.Enable(t.Context(), f.domain(t, site.ID), models.StaticSPAModeOn)
			require.NoError(t, err)
			<-arrived

			other := f.newService(f.db)
			want := models.StaticSPAModeOff
			if off {
				want = ""
				require.NoError(t, other.Disable(t.Context(), f.domain(t, site.ID), false))
			} else {
				_, err = other.Enable(t.Context(), f.domain(t, site.ID), want)
				require.NoError(t, err)
				require.Eventually(t, func() bool { return f.pushedMode(site) == want && f.pushedMode(parked) == want },
					5*time.Second, 5*time.Millisecond)
			}
			f.takeNotices()
			f.node.takeCalls()
			leave()
			// The late push of the site and then that of its parked domain.
			require.Eventually(t, func() bool { return len(f.node.takeCalls()) > 0 }, 5*time.Second, time.Millisecond)
			require.Eventually(t, func() bool { return f.pushedMode(site) == want && f.pushedMode(parked) == want },
				5*time.Second, 5*time.Millisecond)
			assert.Equal(t, off, !f.isStatic(site))
			assert.Empty(t, f.takeNotices(), "sending the stored state again is no change")
		})
	}
}

// The same for the push that corrects the mode.
func TestNewModeWhileItsCorrectionIsSent(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	require.NoError(t, f.svc.Publish(t.Context(), site, f.onNode(site)))
	other := f.newService(f.db)
	setMode := func(s *staticsite.Service, mode string) {
		_, err := s.Enable(t.Context(), f.domain(t, site.ID), mode)
		require.NoError(t, err)
	}
	arrived, leave := f.holdPush(t, site)
	setMode(f.svc, models.StaticSPAModeOn)
	requireArrived(t, arrived)
	setMode(other, models.StaticSPAModeOff)
	require.Eventually(t, func() bool { return f.pushedMode(site) == models.StaticSPAModeOff }, 5*time.Second, time.Millisecond)

	corrected, leaveCorrection := f.holdPush(t, site)
	leave()
	requireArrived(t, corrected)
	setMode(other, models.StaticSPAModeAuto)
	require.Eventually(t, func() bool { return f.pushedMode(site) == models.StaticSPAModeAuto }, 5*time.Second, time.Millisecond)
	f.node.takeCalls()
	leaveCorrection()
	require.Eventually(t, func() bool { return len(f.node.takeCalls()) > 0 }, 5*time.Second, time.Millisecond)
	require.Eventually(t, func() bool { return f.pushedMode(site) == models.StaticSPAModeAuto }, 5*time.Second, time.Millisecond)
}

// A new mode set while the first version is pushed outlasts that push.
func TestNewModeWhileTheFirstVersionIsSent(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	release := f.onNode(site)
	arrived, leave := f.holdPush(t, site)
	done := make(chan error, 1)
	go func() { done <- f.svc.Publish(context.WithoutCancel(t.Context()), site, release) }()
	<-arrived
	_, err := f.newService(f.db).Enable(t.Context(), f.domain(t, site.ID), models.StaticSPAModeOn)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return f.pushedMode(parked) == models.StaticSPAModeOn }, 5*time.Second, 5*time.Millisecond)
	leave()
	require.NoError(t, <-done)
	assert.Equal(t, models.StaticSPAModeOn, f.pushedMode(site))
	assert.Equal(t, models.StaticSPAModeOn, f.pushedMode(parked))
	f.requireLive(t, site, release)
}

// pushedMode is the client-side routing the node was last sent for d, empty
// when d is not static there.
func (f *siteFixture) pushedMode(d *models.Domain) string {
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	return f.node.pushed[d.Name].GetStaticSite().GetSpaMode()
}

// The customer's webhooks are told of a domain when its root changes, not
// in every round of an undoing that the node does not follow.
func TestRepeatedPushesNotifyNobody(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	f.node.set(func(n *deployNode) {
		n.neverLoads = true
		n.dropPush = func(d *agentv1.Domain) (*agentv1.ChangeResult, error) {
			if d.GetStaticSite() == nil {
				return &agentv1.ChangeResult{Message: "not now"}, nil
			}
			return nil, nil
		}
	})
	age := func() {
		f.exec(t, `UPDATE static_sites SET updated_at=NOW() - INTERVAL '11 minutes' WHERE domain_id=$1`, site.ID)
	}
	require.ErrorIs(t, f.svc.Publish(t.Context(), site, f.onNode(site)), staticsite.ErrVhostNotConfirmed)
	assert.Equal(t, []string{site.Name, parked.Name, parked.Name, site.Name}, f.takeNotices(), "switched and taken back")

	age()
	f.node.takeCalls()
	require.NoError(t, f.svc.FinishAbandoned(t.Context()))
	assert.Equal(t, []string{pushCall(parked, site.DocumentRoot, ""), pushCall(site, site.DocumentRoot, "")}, f.node.takeCalls())
	assert.Empty(t, f.takeNotices(), "the undoing again")

	// A switch taken up again ends live or undone. Its panel died, perhaps
	// before it told of all domains, so they are named.
	f.exec(t, `UPDATE domains SET document_root=$2 WHERE id IN ($1, $3)`, site.ID, models.StaticDocumentRoot(site.Name), parked.ID)
	f.exec(t, `UPDATE static_sites SET active_release=$2 WHERE domain_id=$1`, site.ID, f.onNode(site))
	age()
	require.ErrorIs(t, f.svc.FinishAbandoned(t.Context()), staticsite.ErrVhostNotConfirmed)
	assert.Len(t, f.node.takeCalls(), 4)
	assert.Equal(t, []string{site.Name, parked.Name, parked.Name, site.Name}, f.takeNotices())
}

// A panel that stops during the push of a first version has not told of
// every domain, and no attempt is counted: the next panel names them. A
// failed attempt did tell, and the one after it stays silent.
func TestFirstVersionIsToldOfAfterARestart(t *testing.T) {
	for _, counted := range []bool{false, true} {
		t.Run(fmt.Sprintf("attempt counted %t", counted), func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
			arrived, leave := f.holdPush(t, site)
			dep := f.finish(t, site)
			_, stop := f.start(t)
			requireArrived(t, arrived)
			stopped := make(chan struct{})
			go func() { stop(); close(stopped) }()
			time.Sleep(50 * time.Millisecond)
			leave()
			<-stopped
			require.Equal(t, models.StaticDocumentRoot(site.Name), f.domain(t, site.ID).DocumentRoot)
			assert.NotContains(t, f.takeNotices(), parked.Name)
			want := []string{site.Name, parked.Name}
			if counted {
				f.exec(t, `UPDATE static_deploys SET attempts=1 WHERE id=$1`, dep.ID)
				want = nil
			}
			f.start(t)
			f.waitState(t, dep.ID, models.StaticDeployActive)
			assert.Equal(t, want, f.takeNotices())
		})
	}
}

// An attempt that failed before the switch told nobody of it.
func TestFirstVersionIsToldOfAfterAFailedAttempt(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	dep := f.finish(t, site)
	f.exec(t, `UPDATE static_deploys SET attempts=1 WHERE id=$1`, dep.ID)
	f.start(t)
	f.waitState(t, dep.ID, models.StaticDeployActive)
	assert.Equal(t, []string{site.Name}, f.takeNotices())
}

// Another version than the one switched before is a switch of its own.
func TestPublishTakesBackAnotherVersion(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.abandon(t, site, "1 minute")
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	require.ErrorIs(t, f.svc.Publish(t.Context(), site, f.onNode(site)), staticsite.ErrVhostNotConfirmed)
	assert.False(t, f.isStatic(site))
	f.requireTakenBack(t, site)
}

// Publish takes back only what it switched itself: another panel may be
// publishing the same version.
func TestPublishLeavesTheSwitchOfAnotherPanel(t *testing.T) {
	for _, failed := range []string{"the database", "the confirmation"} {
		t.Run(failed, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			release := f.onNode(site)
			ctx := context.WithoutCancel(t.Context())
			f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
			arrived, leave := f.holdPush(t, site)
			first := make(chan error, 1)
			go func() { first <- f.svc.Publish(ctx, site, release) }()
			requireArrived(t, arrived)

			if failed == "the database" {
				connections := 0
				second := f.newService(f.hooked(t, func() error {
					if connections++; connections == 1 {
						return errors.New("connection refused")
					}
					return nil
				}))
				require.ErrorContains(t, second.Publish(ctx, site, release), "connection refused")
			} else {
				f.node.set(func(n *deployNode) { n.neverLoads = true })
				require.ErrorIs(t, f.newService(f.db).Publish(ctx, site, release), staticsite.ErrVhostNotConfirmed)
				f.node.set(func(n *deployNode) { n.neverLoads = false })
			}
			row := f.site(t, site.ID)
			if assert.NotNil(t, row.ActiveRelease, "the switch of the other panel") {
				assert.Equal(t, release, *row.ActiveRelease)
			}
			leave()
			require.NoError(t, <-first)
			f.requireLive(t, site, release)
		})
	}
}

// A panel whose database fails before it took a switch up has nothing to
// take back: another panel may be at work on it.
func TestFinishAbandonedUndoesOnlyWhatItClaimed(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	release := f.abandon(t, site, "11 minutes")
	arrived, leave := f.holdPush(t, site)
	ctx := context.WithoutCancel(t.Context())
	first := make(chan error, 1)
	connections := 0
	second := f.newService(f.hooked(t, func() error {
		if connections++; connections != 2 {
			return nil
		}
		go func() { first <- f.svc.FinishAbandoned(ctx) }()
		<-arrived
		return errors.New("connection refused")
	}))
	require.ErrorContains(t, second.FinishAbandoned(ctx), "connection refused")
	row := f.site(t, site.ID)
	if assert.NotNil(t, row.ActiveRelease, "the switch of the other panel") {
		assert.Equal(t, release, *row.ActiveRelease)
	}
	leave()
	require.NoError(t, <-first)
	f.requireLive(t, site, release)
}

// A panic over one abandoned site is that site's error.
func TestFinishAbandonedSurvivesAPanic(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.abandon(t, site, "11 minutes")
	f.svc.WithSiteDialer(func(staticsite.SiteDialer) staticsite.SiteDialer {
		return func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			panic("no such client")
		}
	})
	require.ErrorContains(t, f.svc.FinishAbandoned(t.Context()), "no such client")
}

// hookedDB runs before with every new connection; with no idle ones kept,
// that is before every statement outside a transaction. An error of it is
// the statement's.
type hookedDB struct {
	driver.Connector
	before func() error
}

func (h *hookedDB) Connect(ctx context.Context) (driver.Conn, error) {
	if err := h.before(); err != nil {
		return nil, err
	}
	return h.Connector.Connect(ctx)
}

func (f *siteFixture) hooked(t *testing.T, before func() error) *sql.DB {
	t.Helper()
	connector, err := pq.NewConnector(os.Getenv("DATABASE_URL"))
	require.NoError(t, err)
	db := sql.OpenDB(&hookedDB{Connector: connector, before: before})
	db.SetMaxIdleConns(-1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// An undoing whose domain could not be read was not sent.
func TestPublishUndoingNotReadIsNotSent(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	ctx := context.WithoutCancel(t.Context())
	var refused atomic.Bool
	svc := f.newService(f.hooked(t, func() error {
		row, err := repo.NewStaticSiteRepo(f.db).Find(ctx, site.ID)
		if err == nil && row.PreviousDocumentRoot != nil && row.ActiveRelease == nil && refused.CompareAndSwap(false, true) {
			return errors.New("connection refused")
		}
		return nil
	}))
	require.ErrorIs(t, svc.Publish(t.Context(), site, f.onNode(site)), staticsite.ErrVhostNotConfirmed)
	require.True(t, refused.Load())
	assert.True(t, f.isStatic(site), "nothing was sent")
	assert.NotNil(t, f.site(t, site.ID).PreviousDocumentRoot)
}

// The customer turns the site off right after its deploy went live: the
// webhook still says that it was deployed.
func TestRunnerReportsTheOutcomeItStored(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	dep := f.finish(t, site)
	plain := f.newService(f.db)
	var once sync.Once
	ctx := context.WithoutCancel(t.Context())
	f.svc = f.newService(f.hooked(t, func() error {
		if d, err := repo.NewStaticDeployRepo(f.db).FindByID(ctx, dep.ID); err == nil && d.State == models.StaticDeployActive {
			once.Do(func() { assert.NoError(t, plain.Disable(ctx, f.domain(t, site.ID), false)) })
		}
		return nil
	}))
	_, stop := f.start(t)
	require.Eventually(t, func() bool { return f.site(t, site.ID) == nil }, 10*time.Second, 5*time.Millisecond)
	stop()
	assert.Equal(t, []string{"static_site.deployed " + dep.ID.String()}, f.takeEvents())
}

// makeUnanswered makes the node carry out Deploy and lose the answer once.
func (f *siteFixture) makeUnanswered(site *models.Domain) {
	var once sync.Once
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(_ context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			lost := false
			once.Do(func() {
				lost = true
				n.mu.Lock()
				defer n.mu.Unlock()
				n.releases[site.Name] = append(n.releases[site.Name], req.GetReleaseId())
				n.live[site.Name] = req.GetReleaseId()
			})
			if lost {
				return nil, status.Error(codes.Unavailable, "connection lost")
			}
			return nil, nil
		}
	})
}

// A version the node may already have made live is not refused for a limit
// that was lowered since the first call.
func TestRunnerChecksTheLimitBeforeTheFirstCallOnly(t *testing.T) {
	for _, name := range []string{"answer lost", "still unpacking", "panel stopped"} {
		t.Run(name, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			t.Cleanup(func() {
				_, _ = f.db.ExecContext(context.WithoutCancel(t.Context()), `DELETE FROM system_settings WHERE key LIKE 'static_sites.%'`)
			})
			entered := make(chan struct{})
			f.makeUnanswered(site)
			f.node.set(func(n *deployNode) {
				switch name {
				case "still unpacking":
					n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
						return nil, status.Error(codes.Unavailable, "connection lost")
					}
				case "panel stopped":
					n.onDeploy = func(ctx context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
						f.node.set(func(n *deployNode) {
							n.releases[site.Name] = []string{req.GetReleaseId()}
							n.live[site.Name] = req.GetReleaseId()
						})
						close(entered)
						<-ctx.Done()
						return nil, ctx.Err()
					}
				}
			})
			dep := f.finish(t, site)
			_, stop := f.start(t)
			if name == "panel stopped" {
				<-entered
			} else {
				f.waitAttempts(t, dep.ID, 1)
			}
			stop()
			f.node.set(func(n *deployNode) { n.onDeploy = nil })
			require.NoError(t, repo.NewSystemSettingsRepo(f.db).SetMany(t.Context(),
				map[string]string{staticsite.SettingMaxArchiveBytes: "3"}))
			f.exec(t, `UPDATE static_deploys SET next_attempt_at=LEAST(next_attempt_at, NOW()) WHERE id=$1`, dep.ID)
			f.start(t)
			f.waitState(t, dep.ID, models.StaticDeployActive)
			f.requireLive(t, site, dep.ID)
		})
	}
}

// A deploy whose answers were all lost is live on the node when its hour
// is over: the panel asks once more before it reports how it ended.
func TestRunnerAsksTheNodeAfterTheHour(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	first := f.finish(t, site)
	runner, _ := f.start(t)
	f.waitState(t, first.ID, models.StaticDeployActive)
	f.takeEvents()
	f.makeUnanswered(site)
	second := f.finish(t, site)
	runner.Wake()
	f.waitAttempts(t, second.ID, 1)
	// The answer comes after the runner noticed that its lease, of a deploy
	// that ended, cannot be renewed.
	f.node.set(func(n *deployNode) { n.listTime = 200 * time.Millisecond })
	f.exec(t, `UPDATE static_deploys SET finished_at=NOW() - INTERVAL '1 hour', next_attempt_at=NULL WHERE id=$1`, second.ID)
	got := f.waitState(t, second.ID, models.StaticDeployActive)
	assert.Empty(t, got.ErrorCode)
	assert.Equal(t, 3, got.Files, "as the node lists them")
	assert.Equal(t, int64(4096), got.Bytes)
	f.requireLive(t, site, second.ID)
	var events []string
	require.Eventually(t, func() bool {
		events = append(events, f.takeEvents()...)
		return len(events) > 0
	}, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, []string{"static_site.deployed " + second.ID.String()}, events)
}

// The version is recorded as live, and then the rest of the question fails
// or the customer turns the site off: the webhook says that it went live.
func TestRunnerReportsWhatTheLateQuestionStored(t *testing.T) {
	for _, off := range []bool{false, true} {
		t.Run(fmt.Sprintf("turned off %t", off), func(t *testing.T) { reportsWhatTheLateQuestionStored(t, off) })
	}
}

func reportsWhatTheLateQuestionStored(t *testing.T, off bool) {
	f := setupSites(t)
	site := f.addSite(t)
	require.NoError(t, f.svc.Publish(t.Context(), site, f.onNode(site)))
	dep := f.finish(t, site)
	f.node.set(func(n *deployNode) {
		n.releases[site.Name] = append(n.releases[site.Name], dep.ID.String())
		n.live[site.Name] = dep.ID.String()
		n.listTime = 200 * time.Millisecond // the runner's other work is done by then
	})
	f.exec(t, `UPDATE static_deploys SET finished_at=NOW() - INTERVAL '1 hour' WHERE id=$1`, dep.ID)
	ctx := context.WithoutCancel(t.Context())
	plain, state := f.newService(f.db), models.StaticDeployActive
	if off {
		state = models.StaticDeployKept
	}
	var failed atomic.Bool
	f.svc = f.newService(f.hooked(t, func() error {
		d, err := repo.NewStaticDeployRepo(f.db).FindByID(ctx, dep.ID)
		if err == nil && d.State == models.StaticDeployActive && failed.CompareAndSwap(false, true) {
			if off {
				return plain.Disable(ctx, f.domain(t, site.ID), false)
			}
			return errors.New("connection refused")
		}
		return nil
	}))
	_, stop := f.start(t, func(c *staticsite.RunnerConfig) { c.Tick, c.LeaseRefresh = time.Hour, time.Hour })
	f.waitState(t, dep.ID, state)
	stop()
	require.True(t, failed.Load())
	assert.Equal(t, []string{"static_site.deployed " + dep.ID.String()}, f.takeEvents())
}

// The hour can end for any reason, so the customer's text names none, and
// the operator finds the last one in the log.
func TestRunnerLogsWhyTheHourEnded(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			return nil, status.Error(codes.ResourceExhausted, "no place on the node")
		}
	})
	dep := f.finish(t, site)
	f.exec(t, `UPDATE static_deploys SET finished_at=NOW() - INTERVAL '59 minutes 58 seconds' WHERE id=$1`, dep.ID)
	var mu sync.Mutex
	var log bytes.Buffer
	_, stop := f.start(t, func(c *staticsite.RunnerConfig) {
		c.Logger = slog.New(slog.NewTextHandler(&lockedWriter{mu: &mu, w: &log}, &slog.HandlerOptions{Level: slog.LevelError}))
	})
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	stop()
	assert.Equal(t, "node_unreachable", got.ErrorCode)
	assert.Equal(t, "The version could not be made live within an hour. Deploy again.", got.ErrorMessage)
	assert.Contains(t, log.String(), "no place on the node")
	assert.Contains(t, log.String(), dep.ID.String())
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
