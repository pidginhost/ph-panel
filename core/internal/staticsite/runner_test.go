package staticsite_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// requireTakenBack checks that the site is as before its first deploy.
func (f *siteFixture) requireTakenBack(t *testing.T, site *models.Domain, parked ...*models.Domain) {
	t.Helper()
	assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot, "the root comes back byte for byte")
	row := f.site(t, site.ID)
	require.NotNil(t, row)
	assert.Nil(t, row.ActiveRelease)
	assert.Nil(t, row.PreviousDocumentRoot)
	assert.False(t, row.Confirmed)
	for _, p := range parked {
		got := f.domain(t, p.ID)
		assert.Equal(t, site.DocumentRoot, got.DocumentRoot)
		require.NotNil(t, got.AliasTargetDomainID)
		assert.Equal(t, site.ID, *got.AliasTargetDomainID)
	}
}

func (f *siteFixture) requireLive(t *testing.T, site *models.Domain, release uuid.UUID) {
	t.Helper()
	assert.Equal(t, models.StaticDocumentRoot(site.Name), f.domain(t, site.ID).DocumentRoot)
	row := f.site(t, site.ID)
	require.NotNil(t, row)
	require.NotNil(t, row.ActiveRelease)
	assert.Equal(t, release, *row.ActiveRelease)
	assert.True(t, row.Confirmed)
	require.NotNil(t, row.PreviousDocumentRoot)
	assert.Equal(t, site.DocumentRoot, *row.PreviousDocumentRoot)
}

func TestRunnerFirstDeploySwitchesTheRoots(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	elsewhere := f.addDomain(t, models.DomainTypeParked, "other", nil)
	// An unrelated stage of the push fails: only what the node serves
	// decides.
	f.node.set(func(n *deployNode) { n.refusePush = true })
	dep := f.finish(t, site)
	f.start(t)

	got := f.waitState(t, dep.ID, models.StaticDeployActive)
	f.requireLive(t, site, dep.ID)
	static := models.StaticDocumentRoot(site.Name)
	assert.Equal(t, static, f.domain(t, parked.ID).DocumentRoot)
	assert.Equal(t, site.ID, *f.domain(t, parked.ID).AliasTargetDomainID)
	assert.Equal(t, "other", f.domain(t, elsewhere.ID).DocumentRoot)
	assert.Equal(t, []string{
		"Deploy " + site.Name, pushCall(site, static, site.Name), pushCall(parked, static, site.Name),
	}, f.node.takeCalls())
	assert.Equal(t, 3, got.Files)
	assert.Equal(t, int64(4096), got.Bytes)
	assert.Equal(t, 2, got.Skipped)
	assert.Equal(t, []string{"_headers: 1 line skipped"}, got.Notices)
	assert.Equal(t, []string{"static_site.deployed " + dep.ID.String()}, f.takeEvents())

	req := f.node.requests[0]
	assert.Equal(t, f.account.ID.String(), req.GetTenantId())
	assert.Equal(t, dep.ID.String(), req.GetReleaseId())
	assert.Equal(t, "slot-"+dep.ID.String(), req.GetStagingId())
	assert.Equal(t, got.ArchiveSHA256, req.GetSha256())
	assert.Equal(t, uint64(staticsite.MaxExtractedBytes), req.GetMaxExtractedBytes())
	assert.Equal(t, uint32(staticsite.MaxEntries), req.GetMaxEntries())
}

func TestRunnerOrdinaryDeployPushesNothing(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	first := f.finish(t, site)
	f.start(t)
	f.waitState(t, first.ID, models.StaticDeployActive)
	f.node.takeCalls()

	second := f.finish(t, site)
	f.waitState(t, second.ID, models.StaticDeployActive)
	assert.Equal(t, []string{"Deploy " + site.Name}, f.node.takeCalls())
	f.requireLive(t, site, second.ID)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, first.ID).State)

	// The node keeps two versions: the first is gone with the third.
	third := f.finish(t, site)
	f.waitState(t, third.ID, models.StaticDeployActive)
	assert.Equal(t, models.StaticDeployRemoved, f.stored(t, first.ID).State)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, second.ID).State)

	// A node that does not list its versions does not fail the deploy.
	f.node.set(func(n *deployNode) { n.listErr = status.Error(codes.Unavailable, "busy") })
	fourth := f.finish(t, site)
	f.waitState(t, fourth.ID, models.StaticDeployActive)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, third.ID).State)
}

// The node answers a repeated Deploy without making the version live
// again; the runner then asks for that.
func TestRunnerMakesARepeatedDeployLive(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	first := f.finish(t, site)
	_, stop := f.start(t)
	f.waitState(t, first.ID, models.StaticDeployActive)
	stop()
	f.node.takeCalls()

	second := f.finish(t, site)
	f.node.set(func(n *deployNode) {
		n.releases[site.Name] = append(n.releases[site.Name], second.ID.String())
	})
	f.start(t)
	f.waitState(t, second.ID, models.StaticDeployActive)
	assert.Equal(t, []string{"Deploy " + site.Name, "Activate " + site.Name}, f.node.takeCalls())
	assert.Equal(t, second.ID.String(), f.node.live[site.Name])
}

func TestRunnerTakesBackAnUnconfirmedSwitch(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	dep := f.finish(t, site)
	f.start(t)

	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "vhost_not_confirmed", got.ErrorCode)
	assert.NotEmpty(t, got.ErrorMessage)
	f.requireTakenBack(t, site, parked)
	static := models.StaticDocumentRoot(site.Name)
	assert.Equal(t, []string{
		"Deploy " + site.Name, pushCall(site, static, site.Name), pushCall(parked, static, site.Name),
		// A parked domain may name the site only while the site is static.
		pushCall(parked, site.DocumentRoot, ""), pushCall(site, site.DocumentRoot, ""),
	}, f.node.takeCalls())
	assert.Equal(t, []string{"static_site.deploy_failed " + dep.ID.String()}, f.takeEvents())

	// The next version is again a first one.
	f.node.set(func(n *deployNode) { n.neverLoads = false })
	next := f.finish(t, site)
	f.waitState(t, next.ID, models.StaticDeployActive)
	f.requireLive(t, site, next.ID)
}

func TestRunnerSiteErrorEndsTheDeploy(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	long := make([]byte, 5000)
	for i := range long {
		long[i] = 'x'
	}
	answers := []*agentv1.SiteError{
		{Code: "config_invalid", Message: "Unknown key \x00spa_mode.", Line: 7},
		{Code: "", Message: string(long)},
	}
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			return &agentv1.DeploySiteResponse{Error: answers[len(n.requests)-1]}, nil
		}
	})
	dep := f.finish(t, site)
	f.start(t)
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "config_invalid", got.ErrorCode)
	assert.Equal(t, "Unknown key ?spa_mode.", got.ErrorMessage, "PostgreSQL text cannot hold NUL")
	assert.Equal(t, 7, got.ErrorLine)
	assert.Zero(t, got.Attempts)
	f.requireTakenBack(t, site)

	nameless := f.finish(t, site)
	got = f.waitState(t, nameless.ID, models.StaticDeployFailed)
	assert.Equal(t, "deploy_refused", got.ErrorCode, "a refusal always has a code")
	assert.LessOrEqual(t, len(got.ErrorMessage), 1000)
	assert.Equal(t, []string{"Deploy " + site.Name, "Deploy " + site.Name}, f.node.takeCalls(), "no retry and no push")
	assert.Equal(t, []string{
		"static_site.deploy_failed " + dep.ID.String(), "static_site.deploy_failed " + nameless.ID.String(),
	}, f.takeEvents())
}

// waitAttempts waits until the deploy waits for its next attempt.
func (f *siteFixture) waitAttempts(t *testing.T, id uuid.UUID, n int) *models.StaticDeploy {
	t.Helper()
	require.Eventually(t, func() bool { return f.stored(t, id).Attempts == n }, 10*time.Second, 5*time.Millisecond)
	return f.stored(t, id)
}

func TestRunnerRetriesWhatTheNodeDidNotAnswer(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	type answer struct {
		resp *agentv1.DeploySiteResponse
		err  error
	}
	// A full node and an activation that another one overtook are no
	// mistake of the version either.
	answers := []answer{
		{err: status.Error(codes.Unavailable, "node down")},
		{err: status.Error(codes.ResourceExhausted, "no place on the node")},
		{err: status.Error(codes.Aborted, "superseded")},
		{resp: &agentv1.DeploySiteResponse{}},
		{resp: &agentv1.DeploySiteResponse{Release: &agentv1.SiteRelease{Id: uuid.NewString(), Live: true}}},
	}
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			// An answer that names neither an error nor this version says
			// nothing, so it is asked again like no answer.
			n.mu.Lock()
			defer n.mu.Unlock()
			a := answers[(len(n.requests)-1)%len(answers)]
			return a.resp, a.err
		}
	})
	dep := f.finish(t, site)
	runner, stop := f.start(t)
	for i, want := range []int{15, 30, 60, 120, 300, 300} {
		got := f.waitAttempts(t, dep.ID, i+1)
		assert.Equal(t, models.StaticDeployApplying, got.State)
		assert.Empty(t, got.ClaimedBy)
		require.NotNil(t, got.NextAttemptAt)
		assert.Equal(t, time.Duration(want)*time.Second, got.NextAttemptAt.Sub(got.UpdatedAt))
		assert.Equal(t, i+1, f.node.deployCount(), "nothing is sent before the wait is over")
		f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, dep.ID)
		runner.Wake()
	}
	f.waitAttempts(t, dep.ID, 7)
	assert.Empty(t, f.takeEvents())

	// Move the timestamp between claim transactions. A concurrent ClaimNext
	// can start before this UPDATE and see the new row with an earlier NOW(),
	// treating it as still inside the retry window.
	stop()
	f.exec(t, `UPDATE static_deploys SET finished_at=NOW() - INTERVAL '1 hour', next_attempt_at=NULL WHERE id=$1`, dep.ID)
	f.start(t)
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "node_unreachable", got.ErrorCode)
	assert.Equal(t, 7, f.node.deployCount(), "the hour ends it without another attempt")
	f.requireTakenBack(t, site)
	assert.Equal(t, []string{"static_site.deploy_failed " + dep.ID.String()}, f.takeEvents())
}

// A deploy that waits for its next attempt holds back the later ones of its
// site: the last finished is the one that stays live.
func TestRunnerKeepsTheOrderAcrossRetries(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	first, second := f.finish(t, site), f.finish(t, site)
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			return nil, status.Error(codes.Unavailable, "node down")
		}
	})
	runner, _ := f.start(t)
	f.waitAttempts(t, first.ID, 1)
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, 1, f.node.deployCount(), "the later one waits")
	f.node.set(func(n *deployNode) { n.onDeploy = nil })
	f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, first.ID)
	runner.Wake()
	f.waitState(t, second.ID, models.StaticDeployActive)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, first.ID).State)
	f.requireLive(t, site, second.ID)
}

func TestRunnerNodeWithoutStaticSites(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			return nil, status.Error(codes.Unimplemented, "unknown service")
		}
	})
	dep := f.finish(t, site)
	f.start(t)
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "node_unsupported", got.ErrorCode)
	assert.Equal(t, 1, f.node.deployCount())
}

// The limits are those in force when the deploy is applied.
func TestRunnerAppliesTheCurrentLimits(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	settings := repo.NewSystemSettingsRepo(f.db)
	t.Cleanup(func() {
		_, _ = f.db.ExecContext(context.WithoutCancel(t.Context()), `DELETE FROM system_settings WHERE key LIKE 'static_sites.%'`)
	})
	require.NoError(t, settings.SetMany(t.Context(), map[string]string{
		staticsite.SettingMaxArchiveBytes: "3", staticsite.SettingMaxEntries: "10", staticsite.SettingMaxExtractedBytes: "1000",
	}))
	dep := f.finish(t, site)
	f.start(t)
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "limit_exceeded", got.ErrorCode)
	assert.Zero(t, f.node.deployCount())

	require.NoError(t, settings.SetMany(t.Context(), map[string]string{staticsite.SettingMaxArchiveBytes: "4"}))
	dep = f.finish(t, site)
	f.waitState(t, dep.ID, models.StaticDeployActive)
	assert.Equal(t, uint32(10), f.node.requests[0].GetMaxEntries())
	assert.Equal(t, uint64(1000), f.node.requests[0].GetMaxExtractedBytes())
}

// Deploys of one site run one after another in the order of finish; of
// several sites at the same time, at most four. Two panels share the work
// and no deploy is applied twice.
func TestRunnerOrderAndParallelism(t *testing.T) {
	for _, panels := range []int{1, 2} {
		t.Run(fmt.Sprintf("panels %d", panels), func(t *testing.T) {
			f := setupSites(t)
			var (
				mu      sync.Mutex
				running = map[string]bool{}
				most    int
				order   = map[string][]string{}
			)
			f.node.set(func(n *deployNode) {
				n.keep = 100
				n.onDeploy = func(_ context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
					mu.Lock()
					overlap := running[req.GetDomain()]
					running[req.GetDomain()] = true
					most = max(most, len(running))
					order[req.GetDomain()] = append(order[req.GetDomain()], req.GetReleaseId())
					mu.Unlock()
					time.Sleep(100 * time.Millisecond)
					mu.Lock()
					defer mu.Unlock()
					delete(running, req.GetDomain())
					if overlap {
						return nil, errors.New("two deploys of one site at once")
					}
					return nil, nil
				}
			})
			want := map[string][]string{}
			var deploys []uuid.UUID
			var sites []*models.Domain
			for range 6 {
				sites = append(sites, f.addSite(t))
			}
			for range 3 {
				for _, site := range sites {
					dep := f.finish(t, site)
					want[site.Name] = append(want[site.Name], dep.ID.String())
					deploys = append(deploys, dep.ID)
				}
			}
			for range panels {
				f.start(t)
			}
			for i, id := range deploys {
				state := models.StaticDeployKept
				if i >= len(deploys)-len(sites) {
					state = models.StaticDeployActive
				}
				f.waitState(t, id, state)
			}
			assert.Equal(t, want, order, "in order of finish, each once")
			assert.Greater(t, most, 1, "sites run at the same time")
			if panels == 1 {
				assert.LessOrEqual(t, most, 4)
			}
		})
	}
}

// A panel stopped at any point leaves a deploy that the next one finishes.
// killed adds what a panel that dies leaves behind: a lease nobody gives
// back, which passes.
func TestRunnerResumesAfterAStop(t *testing.T) {
	for _, point := range []string{"after Deploy", "after the switch", "before the confirmation"} {
		for _, killed := range []bool{false, true} {
			name := point + ", stopped"
			if killed {
				name = point + ", killed"
			}
			t.Run(name, func(t *testing.T) {
				f := setupSites(t)
				site := f.addSite(t)
				parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
				reached := make(chan struct{})
				var once sync.Once
				hold := func(ctx context.Context) {
					once.Do(func() { close(reached) })
					if ctx != nil {
						<-ctx.Done()
					}
				}
				f.node.set(func(n *deployNode) {
					n.neverLoads = true
					switch point {
					case "after Deploy":
						n.onDeploy = func(ctx context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
							// The version is made, and the answer is lost.
							n.mu.Lock()
							n.releases[site.Name] = []string{req.GetReleaseId()}
							n.live[site.Name] = req.GetReleaseId()
							n.mu.Unlock()
							hold(ctx)
							return nil, ctx.Err()
						}
					case "after the switch":
						n.onPush = func(*agentv1.Domain) { hold(nil); time.Sleep(50 * time.Millisecond) }
					case "before the confirmation":
						n.onPush = func(d *agentv1.Domain) {
							if d.GetName() == parked.Name {
								hold(nil)
							}
						}
					}
				})
				f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
				dep := f.finish(t, site)
				_, stop := f.start(t)
				<-reached
				stop()
				got := f.stored(t, dep.ID)
				require.Equal(t, models.StaticDeployApplying, got.State)
				require.Empty(t, got.ClaimedBy, "a panel that stops gives the site back")
				require.Zero(t, got.Attempts, "stopping is not a failed attempt")
				if point != "after Deploy" {
					require.Equal(t, models.StaticDocumentRoot(site.Name), f.domain(t, site.ID).DocumentRoot)
					require.False(t, f.site(t, site.ID).Confirmed)
				}
				if killed {
					f.exec(t, `UPDATE static_deploys SET claimed_by='dead', claimed_at=NOW() - INTERVAL '4 minutes' WHERE id=$1`, dep.ID)
				}
				f.node.set(func(n *deployNode) { n.neverLoads, n.onDeploy, n.onPush = false, nil, nil })
				f.start(t)
				if killed {
					time.Sleep(200 * time.Millisecond)
					require.Equal(t, "dead", f.stored(t, dep.ID).ClaimedBy, "a lease that lives is respected")
					f.exec(t, `UPDATE static_deploys SET claimed_at=NOW() - INTERVAL '6 minutes' WHERE id=$1`, dep.ID)
				}
				f.waitState(t, dep.ID, models.StaticDeployActive)
				f.requireLive(t, site, dep.ID)
				assert.Equal(t, models.StaticDocumentRoot(site.Name), f.domain(t, parked.ID).DocumentRoot)
				assert.Equal(t, []string{"static_site.deployed " + dep.ID.String()}, f.takeEvents())
			})
		}
	}
}

// A half-made switch whose hour passed while no panel ran is taken back.
func TestRunnerTakesBackAnOverdueSwitch(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
	dep := f.finish(t, site)
	_, stop := f.start(t)
	require.Eventually(t, func() bool {
		return f.domain(t, site.ID).DocumentRoot == models.StaticDocumentRoot(site.Name)
	}, 10*time.Second, 5*time.Millisecond)
	stop()
	f.node.takeCalls()
	f.exec(t, `UPDATE static_deploys SET finished_at=NOW() - INTERVAL '2 hours' WHERE id=$1`, dep.ID)
	f.start(t)
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "node_unreachable", got.ErrorCode)
	f.requireTakenBack(t, site)
	assert.Equal(t, []string{pushCall(site, site.DocumentRoot, "")}, f.node.takeCalls())
}

// A site turned off or a domain removed while its first version is being
// applied is not switched, and nothing is written to the deploy again.
func TestRunnerSiteRemovedMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(t *testing.T, f *siteFixture, site *models.Domain)
	}{
		{"turned off", func(t *testing.T, f *siteFixture, site *models.Domain) {
			require.NoError(t, f.svc.Disable(t.Context(), site, false))
		}},
		{"domain deleted", func(t *testing.T, f *siteFixture, site *models.Domain) {
			require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), site.ID))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupSites(t)
			site := f.addSite(t)
			entered, leave := make(chan struct{}), make(chan struct{})
			f.node.set(func(n *deployNode) {
				n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
					close(entered)
					<-leave
					return nil, nil
				}
			})
			dep := f.finish(t, site)
			// No refresh, so the runner learns it only from its next step.
			f.start(t, func(c *staticsite.RunnerConfig) { c.LeaseRefresh = time.Hour })
			<-entered
			tc.remove(t, f, site)
			close(leave)
			got := f.waitState(t, dep.ID, models.StaticDeployFailed)
			assert.Equal(t, "site_removed", got.ErrorCode)
			assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot, "no switch")
			assert.NotContains(t, f.node.takeCalls(), pushCall(site, models.StaticDocumentRoot(site.Name), site.Name))
			assert.Equal(t, []string{"static_site.deploy_failed " + dep.ID.String()}, f.takeEvents(), "told once")
		})
	}
}

// A Deploy of a site turned off is given up at the next refresh of the
// lease, so the site is free for its next deploy.
func TestRunnerStopsWhenItsLeaseIsGone(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	entered := make(chan struct{})
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(ctx context.Context, _ *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}
	})
	dep := f.finish(t, site)
	f.start(t)
	<-entered
	require.NoError(t, f.svc.Disable(t.Context(), site, false))
	f.waitState(t, dep.ID, models.StaticDeployFailed)
	f.node.set(func(n *deployNode) { n.onDeploy = nil })
	f.turnOn(t, site)
	next := f.finish(t, site)
	f.waitState(t, next.ID, models.StaticDeployActive)
	f.requireLive(t, site, next.ID)
}

// Turned off while the runner waits for the confirmation: the roots the
// turning off restored stay, and the node ends with them whatever order
// the pushes took.
func TestRunnerSiteTurnedOffDuringTheConfirmation(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(30*time.Second, 10*time.Millisecond)
	dep := f.finish(t, site)
	f.start(t, func(c *staticsite.RunnerConfig) { c.LeaseRefresh = time.Hour })
	require.Eventually(t, func() bool {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		return f.node.pushed[parked.Name].GetStaticSite() != nil
	}, 10*time.Second, 5*time.Millisecond)
	require.NoError(t, f.svc.Disable(t.Context(), f.domain(t, site.ID), false))
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "site_removed", got.ErrorCode)
	assert.Nil(t, f.site(t, site.ID))
	assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot)
	assert.Equal(t, site.DocumentRoot, f.domain(t, parked.ID).DocumentRoot)
	// The turning off and the runner send the same state side by side.
	calls := f.node.takeCalls()
	parkedAt := slices.Index(calls, pushCall(parked, site.DocumentRoot, ""))
	siteAt := slices.Index(calls, pushCall(site, site.DocumentRoot, ""))
	assert.GreaterOrEqual(t, parkedAt, 0)
	assert.Greater(t, siteAt, parkedAt, "the parked domain stops naming the site first")
	assert.False(t, f.isStatic(site))
	assert.False(t, f.isStatic(parked))
	assert.Equal(t, []string{"static_site.deploy_failed " + dep.ID.String()}, f.takeEvents())
}

// A runner whose lease passed while it worked changes nothing once another
// one holds the deploy.
func TestRunnerThatLostItsLeaseWritesNothing(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	entered, leave := make(chan struct{}), make(chan struct{})
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(context.Context, *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			close(entered)
			<-leave
			return nil, nil
		}
	})
	dep := f.finish(t, site)
	_, stop := f.start(t, func(c *staticsite.RunnerConfig) { c.LeaseRefresh = time.Hour })
	<-entered
	f.exec(t, `UPDATE static_deploys SET claimed_by='other', claimed_at=NOW() WHERE id=$1`, dep.ID)
	close(leave)
	time.Sleep(300 * time.Millisecond)
	stop()
	got := f.stored(t, dep.ID)
	assert.Equal(t, models.StaticDeployApplying, got.State)
	assert.Equal(t, "other", got.ClaimedBy)
	assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot, "no switch")
	assert.Equal(t, []string{"Deploy " + site.Name}, f.node.takeCalls())
	assert.Empty(t, f.takeEvents())
}

// A suspended account's deploy waits for the account, without a switch,
// and ends at its hour.
func TestRunnerSuspendedAccount(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(ctx context.Context, _ *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			_, err := f.db.ExecContext(context.WithoutCancel(ctx), `UPDATE accounts SET status='suspended' WHERE id=$1`, f.account.ID)
			return nil, err
		}
	})
	dep := f.finish(t, site)
	f.start(t)
	f.waitAttempts(t, dep.ID, 1)
	assert.Equal(t, site.DocumentRoot, f.domain(t, site.ID).DocumentRoot, "no switch")

	f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, dep.ID)
	time.Sleep(200 * time.Millisecond)
	assert.Equal(t, 1, f.node.deployCount(), "nothing is sent for a suspended account")
	f.exec(t, `UPDATE static_deploys SET finished_at=NOW() - INTERVAL '1 hour', next_attempt_at=NULL WHERE id=$1`, dep.ID)
	got := f.waitState(t, dep.ID, models.StaticDeployFailed)
	assert.Equal(t, "account_suspended", got.ErrorCode)
	f.requireTakenBack(t, site)
}

func TestRunnerEndsTheDeploysOfADeletedAccount(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	dep := f.finish(t, site)
	f.exec(t, `UPDATE accounts SET status='deleted' WHERE id=$1`, f.account.ID)
	f.exec(t, `UPDATE static_deploys SET finished_at=NOW() - INTERVAL '1 hour', next_attempt_at=NULL WHERE id=$1`, dep.ID)
	f.start(t)
	assert.Equal(t, "site_removed", f.waitState(t, dep.ID, models.StaticDeployFailed).ErrorCode)
	assert.Zero(t, f.node.deployCount())
}

func TestRunnerExpiresUnfinishedDeploys(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	open := func(state string) uuid.UUID {
		id := f.finish(t, site).ID
		f.exec(t, `UPDATE static_deploys SET state=$2, finish_seq=NULL, finished_at=NULL WHERE id=$1`, id, state)
		return id
	}
	pending, uploading, inTime := open("pending"), open("uploading"), open("uploading")
	f.exec(t, `UPDATE static_deploys SET ticket_expires_at=NOW() - INTERVAL '1 second' WHERE id IN ($1, $2)`, pending, uploading)
	f.start(t)
	f.waitState(t, pending, models.StaticDeployExpired)
	f.waitState(t, uploading, models.StaticDeployExpired)
	assert.Equal(t, models.StaticDeployUploading, f.stored(t, inTime).State)
	assert.Zero(t, f.node.deployCount())
	assert.Empty(t, f.takeEvents())
}

// finish wakes the runner, so a deploy does not wait for the next tick.
func TestRunnerWake(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	runner, _ := f.start(t, func(c *staticsite.RunnerConfig) { c.Tick = time.Hour })
	time.Sleep(100 * time.Millisecond)
	first := f.finish(t, site)
	second, sum := f.uploaded(t, site)
	started, err := staticsite.NewDeploys(f.db, nil, time.Minute).WithWake(runner.Wake).Finish(t.Context(), second.ID, sum)
	require.NoError(t, err)
	require.True(t, started)
	f.waitState(t, second.ID, models.StaticDeployActive)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, first.ID).State, "the end of one starts the next")
}

// A step that panics is one failed attempt, not the end of the runner.
func TestRunnerSurvivesAPanic(t *testing.T) {
	f := setupSites(t)
	bad, good := f.addSite(t), f.addSite(t)
	f.svc.WithSiteDialer(func(next staticsite.SiteDialer) staticsite.SiteDialer {
		var once sync.Once
		return func(ctx context.Context, node uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			once.Do(func() { panic("broken dialer") })
			return next(ctx, node)
		}
	})
	first := f.finish(t, bad)
	_, stop := f.start(t)
	f.waitAttempts(t, first.ID, 1)
	second := f.finish(t, good)
	f.waitState(t, second.ID, models.StaticDeployActive)
	stop()
	assert.Empty(t, f.stored(t, first.ID).ClaimedBy)
	assert.False(t, slices.Contains(f.node.takeCalls(), "Deploy "+bad.Name))
}
