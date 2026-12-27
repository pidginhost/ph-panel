package staticsite_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// isStatic reports whether the node serves the domain as a static site.
func (f *siteFixture) isStatic(d *models.Domain) bool {
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	return f.node.pushed[d.Name].GetStaticSite() != nil
}

func (f *siteFixture) waitStatic(t *testing.T, d *models.Domain) {
	t.Helper()
	require.Eventually(t, func() bool { return f.isStatic(d) }, 10*time.Second, 5*time.Millisecond)
}

// A domain removed while the node is asked about its first version ends
// the deploy for what it is, without waiting the time out.
func TestRunnerDomainDeletedDuringTheConfirmation(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(2*time.Second, 10*time.Millisecond)
	dep := f.finish(t, site)
	f.start(t)
	f.waitStatic(t, site)
	f.node.takeCalls()
	require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), site.ID))
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "site_removed", got.ErrorCode)
	assert.Empty(t, f.node.takeCalls(), "nothing is sent for a removed domain")
	assert.Equal(t, []string{"static_site.deploy_failed " + dep.ID.String()}, f.takeEvents())
}

// The push of a switch reaches the node after those of the turning off.
// The node ends with the restored roots, also when the site is on again.
func TestRunnerLateSwitchPushIsPutRight(t *testing.T) {
	for _, onAgain := range []bool{false, true} {
		name := "off"
		if onAgain {
			name = "off and on again"
		}
		t.Run(name, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
			var once sync.Once
			f.node.set(func(n *deployNode) {
				n.beforePush = func(d *agentv1.Domain) {
					if d.GetStaticSite() == nil {
						return
					}
					once.Do(func() {
						assert.NoError(t, f.svc.Disable(context.WithoutCancel(t.Context()), site, false))
						if onAgain {
							f.turnOn(t, site)
						}
					})
				}
			})
			dep := f.finish(t, site)
			// No refresh: it would give the late push up.
			f.start(t, func(c *staticsite.RunnerConfig) { c.LeaseRefresh = time.Hour })
			got := f.waitState(t, dep.ID, models.StaticDeployFailed)
			assert.Equal(t, "site_removed", got.ErrorCode)
			assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot)
			assert.False(t, f.isStatic(site), "the node is left with the stored state")
			assert.False(t, f.isStatic(parked))
		})
	}
}

// A node that answers a repeated Deploy but does not list its versions is
// asked to make this one live: nothing says that it is.
func TestRunnerActivatesWhatTheNodeDoesNotList(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	first := f.finish(t, site)
	runner, _ := f.start(t)
	f.waitState(t, first.ID, models.StaticDeployActive)

	f.node.set(func(n *deployNode) {
		n.listErr = status.Error(codes.Unavailable, "busy")
		n.activateAs = first.ID.String()
		n.onDeploy = func(_ context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			// Made before, and the first one was made live again since.
			n.mu.Lock()
			defer n.mu.Unlock()
			if !slices.Contains(n.releases[site.Name], req.GetReleaseId()) {
				n.releases[site.Name] = append(n.releases[site.Name], req.GetReleaseId())
			}
			return &agentv1.DeploySiteResponse{Release: &agentv1.SiteRelease{Id: req.GetReleaseId()}}, nil
		}
	})
	second := f.finish(t, site).ID
	runner.Wake()

	// An answer that names another version, or one that is not live, is no
	// answer.
	f.waitAttempts(t, second, 1)
	f.requireLive(t, site, first.ID)
	f.node.set(func(n *deployNode) { n.activateAs, n.activateIdle = "", true })
	f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, second)
	runner.Wake()
	f.waitAttempts(t, second, 2)
	f.requireLive(t, site, first.ID)
	f.node.set(func(n *deployNode) { n.activateIdle = false })
	f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, second)
	runner.Wake()
	f.waitState(t, second, models.StaticDeployActive)
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	assert.Equal(t, second.String(), f.node.live[site.Name])
}

// A switch nobody finishes, because the panel that made or undid it died
// and no deploy brings it back, is finished by the runner.
func TestRunnerFinishesAnAbandonedSwitch(t *testing.T) {
	type half struct {
		release bool   // the switch to a version, not its undoing
		age     string // since the last change
		dead    bool   // a deploy of the site is still to be applied
		gone    bool   // the domain was removed since
		loads   bool
	}
	for name, tc := range map[string]struct {
		half
		live, untouched bool
	}{
		"switched":                      {half{release: true, age: "11 minutes", loads: true}, true, false},
		"switched, not confirmed":       {half{release: true, age: "11 minutes"}, false, false},
		"taken back, not sent":          {half{age: "11 minutes", loads: true}, false, false},
		"still being worked on":         {half{release: true, age: "9 minutes", loads: true}, false, true},
		"its domain is gone":            {half{release: true, age: "11 minutes", loads: true, gone: true}, false, true},
		"a deploy of the site goes on":  {half{release: true, age: "11 minutes", loads: true, dead: true}, false, true},
		"taken back, next deploy waits": {half{age: "11 minutes", loads: true, dead: true}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
			release := f.onNode(site)
			static := models.StaticDocumentRoot(site.Name)
			f.node.set(func(n *deployNode) { n.neverLoads = !tc.loads })
			row := &models.StaticSite{DomainID: site.ID, SPAMode: models.StaticSPAModeAuto, PreviousDocumentRoot: &site.DocumentRoot}
			if tc.release {
				row.ActiveRelease = &release
				f.exec(t, `UPDATE domains SET document_root=$2 WHERE id IN ($1, $3)`, site.ID, static, parked.ID)
			}
			require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), row))
			f.exec(t, `UPDATE static_sites SET updated_at=NOW() - $2::interval WHERE domain_id=$1`, site.ID, tc.age)
			if tc.gone {
				require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), site.ID))
			}
			if tc.dead {
				dep := f.finish(t, site)
				f.exec(t, `UPDATE static_deploys SET claimed_by='dead', claimed_at=NOW() WHERE id=$1`, dep.ID)
			}
			f.start(t)
			if tc.untouched {
				time.Sleep(300 * time.Millisecond)
				assert.Empty(t, f.node.takeCalls())
				assert.NotNil(t, f.site(t, site.ID).PreviousDocumentRoot)
				assert.False(t, f.site(t, site.ID).Confirmed)
				return
			}
			require.Eventually(t, func() bool {
				s := f.site(t, site.ID)
				return s.Confirmed || s.PreviousDocumentRoot == nil
			}, 10*time.Second, 5*time.Millisecond)
			if tc.live {
				f.requireLive(t, site, release)
				assert.True(t, f.isStatic(parked))
				return
			}
			f.requireTakenBack(t, site, parked)
			calls := f.node.takeCalls()
			assert.Contains(t, calls, pushCall(site, site.DocumentRoot, ""), "the node is told")
			assert.False(t, f.isStatic(site))
			assert.False(t, f.isStatic(parked))
		})
	}
}

// Until the node was sent the restored roots, the site's row says that
// they are still to be sent, so a panel killed in between loses nothing.
func TestRunnerRemembersAnUndoingUntilItIsSent(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	var marked atomic.Bool
	f.node.set(func(n *deployNode) {
		n.neverLoads = true
		n.onPush = func(d *agentv1.Domain) {
			if d.GetStaticSite() == nil {
				row, err := repo.NewStaticSiteRepo(f.db).Find(context.WithoutCancel(t.Context()), site.ID)
				marked.Store(err == nil && row != nil && row.PreviousDocumentRoot != nil && row.ActiveRelease == nil)
			}
		}
	})
	dep := f.finish(t, site)
	f.start(t)
	f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.True(t, marked.Load())
	f.requireTakenBack(t, site)
}

// A version the customer makes live while a first version waits for its
// confirmation takes its place; the deploy is not over, and is applied
// after it.
func TestRunnerGoesOnAfterAnotherVersionWasPublished(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(5*time.Second, 10*time.Millisecond)
	dep := f.finish(t, site)
	runner, _ := f.start(t)
	f.waitStatic(t, site)
	other := f.onNode(site)
	f.node.set(func(n *deployNode) { n.neverLoads = false })
	require.NoError(t, f.svc.Publish(t.Context(), site, other))
	f.waitAttempts(t, dep.ID, 1)
	f.requireLive(t, site, other)
	assert.Empty(t, f.takeEvents())

	f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, dep.ID)
	runner.Wake()
	f.waitState(t, dep.ID, models.StaticDeployActive)
	f.requireLive(t, site, dep.ID)
}

// A first version that fails after a newer deploy was finished leaves the
// newer one to be the first.
func TestRunnerFirstVersionFailsBeforeANewerOne(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	first, second := f.finish(t, site), f.finish(t, site)
	f.node.set(func(n *deployNode) {
		n.neverLoads = true
		n.onDeploy = func(_ context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			if req.GetReleaseId() == second.ID.String() {
				f.node.set(func(n *deployNode) { n.neverLoads = false })
			}
			return nil, nil
		}
	})
	f.start(t)
	assert.Equal(t, "vhost_not_confirmed", f.waitState(t, first.ID, models.StaticDeployFailed).ErrorCode)
	f.waitState(t, second.ID, models.StaticDeployActive)
	f.requireLive(t, site, second.ID)
	assert.True(t, f.isStatic(parked))
	assert.Equal(t, []string{
		"static_site.deploy_failed " + first.ID.String(), "static_site.deployed " + second.ID.String(),
	}, f.takeEvents())
}

// An account suspended while the node is asked keeps its switch and waits;
// active again, the same deploy goes live.
func TestRunnerAccountSuspendedDuringTheConfirmation(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	dep := f.finish(t, site)
	runner, _ := f.start(t)
	f.waitStatic(t, site)
	f.exec(t, `UPDATE accounts SET status='suspended' WHERE id=$1`, f.account.ID)
	got := f.waitAttempts(t, dep.ID, 1)
	assert.Equal(t, models.StaticDeployApplying, got.State)

	f.node.set(func(n *deployNode) { n.neverLoads = false })
	f.exec(t, `UPDATE accounts SET status='active' WHERE id=$1`, f.account.ID)
	f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, dep.ID)
	runner.Wake()
	f.waitState(t, dep.ID, models.StaticDeployActive)
	f.requireLive(t, site, dep.ID)
}

// Two panels at once, the first with a lease that passed while its node
// call was still running: the second applies the deploy, the first changes
// nothing, and the customer is told once.
func TestRunnerTwoPanelsAfterALeasePassed(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	entered, leave := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			if calls.Add(1) == 1 {
				close(entered)
				<-leave
			}
			return nil, nil
		}
	})
	dep := f.finish(t, site)
	_, stopSlow := f.start(t, func(c *staticsite.RunnerConfig) { c.LeaseRefresh = time.Hour })
	<-entered
	f.exec(t, `UPDATE static_deploys SET claimed_at=NOW() - INTERVAL '6 minutes' WHERE id=$1`, dep.ID)
	f.start(t)
	f.waitState(t, dep.ID, models.StaticDeployActive)
	close(leave)
	stopSlow()
	f.requireLive(t, site, dep.ID)
	got := f.stored(t, dep.ID)
	assert.Equal(t, models.StaticDeployActive, got.State)
	assert.Empty(t, got.ClaimedBy)
	assert.Equal(t, []string{"static_site.deployed " + dep.ID.String()}, f.takeEvents())
}

// breakableDB connects only while it is up, and keeps no connection, so
// every use after a break sees it.
type breakableDB struct {
	driver.Connector
	down atomic.Bool
}

func (b *breakableDB) Connect(ctx context.Context) (driver.Conn, error) {
	if b.down.Load() {
		return nil, errors.New("connection refused")
	}
	return b.Connector.Connect(ctx)
}

// The database goes away while the node works and comes back later: what
// the node did is not lost, and the deploy goes live with its next holder.
func TestRunnerDatabaseAwayForAWhile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		waits bool // the runner is still at work when the database is back
	}{{"and back in time", true}, {"for longer than the runner waits", false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupSites(t)
			connector, err := pq.NewConnector(os.Getenv("DATABASE_URL"))
			require.NoError(t, err)
			broken := &breakableDB{Connector: connector}
			db := sql.OpenDB(broken)
			db.SetMaxIdleConns(-1)
			t.Cleanup(func() { _ = db.Close() })
			f.svc = f.newService(db)
			if !tc.waits {
				f.svc.WithClearTime(50 * time.Millisecond)
			}

			site := f.addSite(t)
			var once sync.Once
			f.node.set(func(n *deployNode) {
				n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
					once.Do(func() { broken.down.Store(true) })
					return nil, nil
				}
			})
			dep := f.finish(t, site)
			f.start(t)
			require.Eventually(t, broken.down.Load, 10*time.Second, 5*time.Millisecond)
			time.Sleep(300 * time.Millisecond)
			got := f.stored(t, dep.ID)
			assert.Equal(t, models.StaticDeployApplying, got.State)
			assert.NotEmpty(t, got.ClaimedBy, "nobody could give it back")
			assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot)

			broken.down.Store(false)
			if tc.waits {
				f.waitAttempts(t, dep.ID, 1)
				f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, dep.ID)
			} else {
				time.Sleep(100 * time.Millisecond)
				assert.Equal(t, 1, f.node.deployCount(), "the lease still holds the site")
				f.exec(t, `UPDATE static_deploys SET claimed_at=NOW() - INTERVAL '6 minutes' WHERE id=$1`, dep.ID)
			}
			f.waitState(t, dep.ID, models.StaticDeployActive)
			f.requireLive(t, site, dep.ID)
			assert.Equal(t, []string{"static_site.deployed " + dep.ID.String()}, f.takeEvents())
		})
	}
}

// Turning on and off, finishing, making a version live, deleting one,
// changing a parked domain's target and removing domains while two panels apply deploys: no transaction is the
// victim of a deadlock, and every site ends whole.
func TestRunnerDoesNotDeadlockWithTheHandlers(t *testing.T) {
	f := setupSites(t)
	f.svc.WithConfirmTime(200*time.Millisecond, 5*time.Millisecond)
	ctx := t.Context()
	var sites, parked []*models.Domain
	for range 3 {
		site := f.addSite(t)
		sites = append(sites, site)
		parked = append(parked, f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID))
	}
	var failures []error
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(_ context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			if req.GetReleaseId()[0] < '4' { // some first versions are not confirmed
				f.node.set(func(n *deployNode) { n.neverLoads = !n.neverLoads })
			}
			return nil, nil
		}
	})
	f.start(t)
	f.start(t)
	deadlocked := func(err error) {
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
			f.mu.Lock()
			defer f.mu.Unlock()
			failures = append(failures, err)
		}
	}
	limits, domains := service.NewLimitChecker(f.db), repo.NewDomainRepo(f.db)
	finisher := staticsite.NewDeploys(f.db, nil, time.Minute)
	var work sync.WaitGroup
	for i, site := range sites {
		work.Go(func() {
			for range 12 {
				dep, sum := f.uploaded(t, site)
				// Turning the site off may end it first.
				_, err := finisher.Finish(ctx, dep.ID, sum)
				deadlocked(err)
				time.Sleep(15 * time.Millisecond)
			}
		})
		work.Go(func() {
			for range 8 {
				time.Sleep(20 * time.Millisecond)
				deadlocked(f.svc.Disable(ctx, site, false))
				deadlocked(repo.NewStaticSiteRepo(f.db).Upsert(ctx, &models.StaticSite{DomainID: site.ID, SPAMode: models.StaticSPAModeAuto}))
			}
		})
		work.Go(func() {
			for range 20 {
				deadlocked(limits.WithAccountLock(ctx, f.account.ID, func(tx *sql.Tx, _ *models.Account) error {
					current, err := repo.NewDomainRepo(tx).FindByIDForUpdate(ctx, site.ID)
					if err != nil {
						return err
					}
					return repo.NewDomainRepo(tx).SetAliasTarget(ctx, parked[i].ID, &site.ID, current.DocumentRoot)
				}))
				deadlocked(domains.SetSSLEnabled(ctx, site.ID, false))
				follower := &models.Domain{
					AccountID: f.account.ID, Name: "gone-" + uuid.NewString()[:8] + ".static.test", Type: models.DomainTypeParked,
					DocumentRoot: site.DocumentRoot, Status: models.DomainStatusActive, AliasTargetDomainID: &site.ID,
				}
				if err := domains.Create(ctx, follower); err != nil {
					deadlocked(err)
				} else {
					deadlocked(domains.Delete(ctx, follower.ID))
				}
				_, err := f.svc.Sync(ctx, site)
				deadlocked(err)
			}
		})
		work.Go(func() {
			for range 20 {
				time.Sleep(10 * time.Millisecond)
				for i, id := range f.node.releasesOf(site.Name) {
					release := uuid.MustParse(id)
					if i == 0 {
						_, err := f.svc.Activate(ctx, site, release, false, nil)
						deadlocked(err)
						continue
					}
					deadlocked(f.svc.DeleteRelease(ctx, site, release, nil))
				}
			}
		})
	}
	work.Wait()
	for _, site := range sites {
		require.Eventually(t, func() bool {
			running, err := repo.NewStaticDeployRepo(f.db).ListRunning(ctx, site.ID)
			return err == nil && len(running) == 0
		}, 20*time.Second, 20*time.Millisecond)
	}
	assert.Empty(t, failures)
	for _, site := range sites {
		row, stored := f.site(t, site.ID), f.domain(t, site.ID)
		require.NotNil(t, row)
		if row.Confirmed {
			assert.Equal(t, models.StaticDocumentRoot(site.Name), stored.DocumentRoot)
		} else {
			assert.Nil(t, row.ActiveRelease)
			assert.Equal(t, site.DocumentRoot, stored.DocumentRoot)
		}
	}
}

// Nothing is sent for a site turned off while the runner was connecting to
// the node: the node cannot tell that the panel no longer wants it.
func TestRunnerSendsNothingForASiteTurnedOffMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		call string
		dial int32 // the connection of the runner that call is sent on
	}{{"Deploy", 1}, {"Activate", 3}} {
		t.Run(tc.call, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			f.node.set(func(n *deployNode) { n.listErr = status.Error(codes.Unavailable, "no list") })
			dep := f.finish(t, site)
			var dials atomic.Int32
			dial := f.dial
			f.dial = func() (*grpc.ClientConn, error) {
				if dials.Add(1) == tc.dial {
					assert.NoError(t, f.svc.Disable(context.WithoutCancel(t.Context()), site, false))
					f.node.set(func(n *deployNode) { n.listErr = nil })
				}
				return dial()
			}
			_, stop := f.start(t, func(c *staticsite.RunnerConfig) { c.LeaseRefresh = time.Hour })
			got := f.waitState(t, dep.ID, models.StaticDeployFailed)
			assert.Equal(t, "site_removed", got.ErrorCode)
			stop()
			assert.NotContains(t, f.node.takeCalls(), tc.call+" "+site.Name)
		})
	}
}

// A Deploy that reached the node after its site was turned off leaves a
// version nobody serves. The runner removes it, and nothing the customer
// kept.
func TestRunnerClearsAVersionThatCrossedTheTurningOff(t *testing.T) {
	for _, tc := range []struct {
		name      string
		older     bool // the site has a version from before
		deleteAll bool
		extracts  bool // the node is at work on it, not about to start
		onAgain   bool
		busy      int // calls the node refuses before it clears the version
		keeps     func(older, crossed string) []string
	}{
		{name: "behind the removal", older: true, deleteAll: true},
		{name: "before the removal", deleteAll: true, extracts: true},
		{name: "the first version"},
		{name: "on a busy node", busy: 2},
		{name: "older versions are kept", older: true, keeps: func(older, crossed string) []string { return []string{older, crossed} }},
		{name: "on again", onAgain: true, keeps: func(_, crossed string) []string { return []string{crossed} }},
	} {
		for _, refresh := range []time.Duration{20 * time.Millisecond, time.Hour} {
			t.Run(fmt.Sprintf("%s, refresh %s", tc.name, refresh), func(t *testing.T) {
				f := setupSites(t)
				site := f.addSite(t)
				_, stop := f.start(t, func(c *staticsite.RunnerConfig) { c.LeaseRefresh = refresh })
				older := ""
				if tc.older {
					dep := f.finish(t, site)
					f.waitState(t, dep.ID, models.StaticDeployActive)
					older = dep.ID.String()
				}
				entered, leave := make(chan struct{}), make(chan struct{})
				var call context.Context // of the Deploy, set before entered
				wait := func() {
					close(entered)
					<-leave
				}
				f.node.set(func(n *deployNode) {
					n.refuseDeletes = tc.busy
					if tc.extracts {
						n.onExtract = wait
					}
					n.onDeploy = func(ctx context.Context, _ *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
						call = ctx
						if !tc.extracts {
							wait()
						}
						return nil, nil
					}
				})
				crossed := f.finish(t, site)
				<-entered
				err := f.svc.Disable(t.Context(), site, tc.deleteAll)
				if tc.extracts {
					require.ErrorIs(t, err, staticsite.ErrReleasesKept)
				} else {
					require.NoError(t, err)
				}
				if tc.onAgain {
					f.turnOn(t, site)
				}
				givenUp := true
				if refresh < time.Second {
					select {
					case <-call.Done():
					case <-time.After(10 * time.Second):
						givenUp = false
					}
				}
				close(leave)
				require.True(t, givenUp, "a refresh gives the call up")
				assert.Equal(t, "site_removed", f.waitState(t, crossed.ID, models.StaticDeployFailed).ErrorCode)

				var want []string
				if tc.keeps != nil {
					want = tc.keeps(older, crossed.ID.String())
				}
				if refresh < time.Second && !tc.extracts {
					// The call was given up before the node began.
					want = slices.DeleteFunc(want, func(id string) bool { return id == crossed.ID.String() })
				}
				require.Eventually(t, func() bool { return slices.Equal(want, f.node.releasesOf(site.Name)) },
					5*time.Second, 10*time.Millisecond)
				stop()
				assert.ElementsMatch(t, want, f.node.releasesOf(site.Name))
				// With a short refresh the runner can clear the version in the
				// moment before the site is on again.
				if tc.onAgain && refresh > time.Second {
					calls := f.node.takeCalls()
					assert.NotContains(t, calls, "DeleteRelease "+site.Name)
					assert.NotContains(t, calls, "RemoveSite "+site.Name)
				}
			})
		}
	}
}

// A domain parked on another site since has no versions of its own, and
// that answer does not change: the node is asked once.
func TestRunnerDoesNotRepeatAClearingTheNodeRefuses(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) {
		n.follows = true
		n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			return nil, f.svc.Disable(context.WithoutCancel(t.Context()), site, false)
		}
	})
	dep := f.finish(t, site)
	_, stop := f.start(t, func(c *staticsite.RunnerConfig) { c.LeaseRefresh = time.Hour })
	f.waitState(t, dep.ID, models.StaticDeployFailed)
	stop()
	assert.Equal(t, []string{"Deploy " + site.Name, "DeleteRelease " + site.Name}, f.node.takeCalls())
}

// The node gives a removal two minutes and says then that it was cut off;
// the panel waits for that answer.
func TestDisableOutlastsTheRemovalOfTheNode(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	require.NoError(t, f.svc.Disable(t.Context(), site, true))
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	assert.Greater(t, f.node.removeTime, 2*time.Minute)
}

func TestStaticNodeFirstPublishRestoresPlaceholder(t *testing.T) {
	f := setupSitesForKind(t, models.KindStatic)
	ctx := t.Context()
	domains, err := repo.NewDomainRepo(f.db).ListByAccount(ctx, f.account.ID)
	require.NoError(t, err)
	require.Len(t, domains, 1)
	d := &domains[0]
	f.svc.WithConfirmTime(300*time.Millisecond, 10*time.Millisecond)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.start(t)
	first := f.finish(t, d)
	f.waitState(t, first.ID, models.StaticDeployFailed)
	require.Nil(t, f.site(t, d.ID).ActiveRelease)
	require.Equal(t, models.StaticDocumentRoot(d.Name), f.domain(t, d.ID).DocumentRoot)
	require.Eventually(t, func() bool {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		pushed := f.node.pushed[d.Name]
		state := pushed.GetStaticSite()
		return state.GetPlaceholder() && state.GetReleaseId() == "" && pushed.GetCanonicalName() == d.Name
	}, 5*time.Second, 10*time.Millisecond)
	f.node.set(func(n *deployNode) { n.neverLoads = false })
	retry := f.finish(t, d)
	f.waitState(t, retry.ID, models.StaticDeployActive)
	f.requireLive(t, d, retry.ID)
}
