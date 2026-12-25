package staticsite_test

import (
	"context"
	"database/sql"
	"slices"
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
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

// removeDomain removes d as the panel does and has the node apply it.
func (f *siteFixture) removeDomain(t *testing.T, d *models.Domain, keepFiles bool) *staticsite.RemovedDomain {
	t.Helper()
	removed := f.removeRow(t, d, keepFiles)
	ctx, run := service.OrderedAgentPushes(t.Context())
	f.svc.DomainRemoved(ctx, removed)
	run()
	f.node.set(func(n *deployNode) {
		delete(n.pushed, d.Name)
		n.gone[d.Name] = true
	})
	return removed
}

func (f *siteFixture) removeRow(t *testing.T, d *models.Domain, keepFiles bool) *staticsite.RemovedDomain {
	t.Helper()
	ctx := t.Context()
	tx, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	require.NoError(t, repo.LockDNSFleetActivation(ctx, tx))
	require.NoError(t, staticsite.LockSite(ctx, tx, d.ID))
	domains := repo.NewDomainRepo(tx)
	current, err := domains.FindByIDForUpdate(ctx, d.ID)
	require.NoError(t, err)
	removed, err := f.svc.RemoveDomain(ctx, tx, current, keepFiles)
	require.NoError(t, err)
	require.NoError(t, domains.Delete(ctx, d.ID))
	require.NoError(t, tx.Commit())
	return removed
}

// queued returns the folder's place in the queue, or nil.
func (f *siteFixture) queued(t *testing.T, d *models.Domain) *queuedRemoval {
	t.Helper()
	var q queuedRemoval
	err := f.db.QueryRowContext(t.Context(), `SELECT attempts, EXTRACT(EPOCH FROM next_attempt_at - NOW()), last_error
		FROM static_site_removals WHERE domain_id=$1`, d.ID).Scan(&q.attempts, &q.seconds, &q.lastError)
	if err == sql.ErrNoRows {
		return nil
	}
	require.NoError(t, err)
	return &q
}

type queuedRemoval struct {
	attempts  int
	seconds   float64
	lastError string
}

// removeFolders runs the queue with every folder of the account due.
func (f *siteFixture) removeFolders(t *testing.T, svc *staticsite.Service) error {
	t.Helper()
	f.exec(t, `UPDATE static_site_removals r SET next_attempt_at=NOW() - INTERVAL '1 hour'
		FROM domains d WHERE d.id=r.domain_id AND d.account_id=$1`, f.account.ID)
	return svc.RemoveFolders(t.Context())
}

func TestRemovedDomainLosesItsFolder(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	parked := f.addDomain(t, models.DomainTypeParked, "elsewhere", &site.ID)
	old := f.finish(t, site)
	require.NoError(t, repo.NewStaticDeployRepo(f.db).SyncReleases(t.Context(), site.ID, nil, nil))
	f.exec(t, `UPDATE static_deploys SET state='kept' WHERE id=$1`, old.ID)
	running := f.finish(t, site)
	opened, _ := f.uploaded(t, site)

	removed := f.removeDomain(t, site, false)
	assert.True(t, removed.Switched)
	assert.Equal(t, staticsite.SiteFolderScheduled, removed.Folder)
	assert.Nil(t, f.site(t, site.ID))
	for _, dep := range []*models.StaticDeploy{running, opened} {
		ended := f.stored(t, dep.ID)
		assert.Equal(t, models.StaticDeployFailed, ended.State)
		assert.Equal(t, staticsite.SiteRemovedCode, ended.ErrorCode)
	}
	assert.Equal(t, []string{"static_site.deploy_failed " + running.ID.String()}, f.takeEvents(), "one never finished is not reported")
	assert.Eventually(t, func() bool {
		return slices.Equal([]string{pushCall(parked, "elsewhere", "")}, f.node.seenCalls())
	}, 5*time.Second, 10*time.Millisecond, "the parked domain goes without the site")
	f.node.takeCalls()

	q := f.queued(t, site)
	require.NotNil(t, q)
	assert.InDelta(t, 15, q.seconds, 5, "the node gets time to apply the removal")
	require.NoError(t, f.svc.RemoveFolders(t.Context()))
	assert.Empty(t, f.node.takeCalls(), "not due yet")

	require.NoError(t, f.removeFolders(t, f.svc))
	assert.Equal(t, []string{"RemoveSite " + site.Name, "Delete sites/" + site.Name}, f.node.takeCalls())
	assert.Empty(t, f.node.releasesOf(site.Name))
	assert.Nil(t, f.queued(t, site))
	assert.Equal(t, models.StaticDeployRemoved, f.stored(t, old.ID).State)
	assert.Equal(t, models.StaticDeployFailed, f.stored(t, running.ID).State)
	require.NoError(t, f.svc.RemoveFolders(t.Context()))
	assert.Empty(t, f.node.takeCalls(), "once is enough")
}

func TestRemovedDomainWhoseFolderStays(t *testing.T) {
	f := setupSites(t)
	for _, tc := range []struct {
		name   string
		site   func(t *testing.T) *models.Domain
		keep   bool
		folder staticsite.SiteFolderFate
	}{
		{"never deployed", func(t *testing.T) *models.Domain { return f.addSite(t) }, false, staticsite.SiteFolderNone},
		{"an ordinary domain", func(t *testing.T) *models.Domain {
			return f.addDomain(t, models.DomainTypeAddon, "public_html/plain", nil)
		}, false, staticsite.SiteFolderNone},
		{"an upload that never finished", func(t *testing.T) *models.Domain {
			site := f.addSite(t)
			f.uploaded(t, site)
			return site
		}, false, staticsite.SiteFolderNone},
		{"asked to keep", func(t *testing.T) *models.Domain { site, _, _ := f.served(t); return site }, true, staticsite.SiteFolderKept},
		{"a parked domain serves it", func(t *testing.T) *models.Domain {
			site, _, _ := f.served(t)
			f.addDomain(t, models.DomainTypeParked, models.StaticDocumentRoot(site.Name), &site.ID)
			return site
		}, false, staticsite.SiteFolderShared},
		{"another site serves a folder in it", func(t *testing.T) *models.Domain {
			site, _, _ := f.served(t)
			f.addDomain(t, models.DomainTypeAddon, f.account.HomeDir+"/sites/"+site.Name+"//releases/x", nil)
			return site
		}, false, staticsite.SiteFolderShared},
		{"another site came from it", func(t *testing.T) *models.Domain {
			site, _, _ := f.served(t)
			other, _, _ := f.served(t)
			f.exec(t, `UPDATE static_sites SET previous_document_root=$2 WHERE domain_id=$1`, other.ID, "sites/"+site.Name+"/old")
			return site
		}, false, staticsite.SiteFolderShared},
		{"it holds the folder from before", func(t *testing.T) *models.Domain {
			site, _, _ := f.served(t)
			f.exec(t, `UPDATE static_sites SET previous_document_root=$2 WHERE domain_id=$1`, site.ID, "sites/"+site.Name)
			return site
		}, false, staticsite.SiteFolderKept},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site := tc.site(t)
			f.node.takeCalls()
			removed := f.removeDomain(t, site, tc.keep)
			assert.Equal(t, tc.folder, removed.Folder)
			assert.Nil(t, f.queued(t, site))
			require.NoError(t, f.removeFolders(t, f.svc))
			assert.NotContains(t, f.node.takeCalls(), "Delete sites/"+site.Name)
		})
	}
}

// Versions are kept when a site is turned off, and go with the domain.
func TestRemovedDomainTurnedOffWithVersionsKept(t *testing.T) {
	f := setupSites(t)
	site := f.addSite(t)
	dep := f.finish(t, site)
	_, stop := f.start(t)
	f.waitState(t, dep.ID, models.StaticDeployActive)
	stop()
	require.NoError(t, f.svc.Disable(t.Context(), f.domain(t, site.ID), false))
	f.node.takeCalls()
	removed := f.removeDomain(t, site, false)
	assert.False(t, removed.Switched, "the domain serves its own folder again")
	assert.Equal(t, staticsite.SiteFolderScheduled, removed.Folder)
	require.NoError(t, f.removeFolders(t, f.svc))
	assert.Contains(t, f.node.takeCalls(), "Delete sites/"+site.Name)
	assert.Equal(t, models.StaticDeployRemoved, f.stored(t, dep.ID).State)
}

// Nothing but the folder's deletion takes it off the queue, whichever panel
// works on it.
func TestFolderRemovalIsRepeatedUntilDone(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	f.removeDomain(t, site, false)
	f.node.takeCalls()
	folder := "Delete sites/" + site.Name

	// As the node answers after a start of its agent, many times over.
	f.node.set(func(n *deployNode) { n.removeErr = status.Error(codes.Unavailable, "nginx was not reloaded yet") })
	for i, seconds := range []float64{15, 60, 300, 900, 3600, 3600} {
		require.ErrorContains(t, f.removeFolders(t, f.svc), "nginx was not reloaded yet")
		q := f.queued(t, site)
		require.NotNil(t, q)
		assert.Equal(t, i+1, q.attempts)
		assert.InDelta(t, seconds, q.seconds, 5)
		assert.Contains(t, q.lastError, "nginx was not reloaded yet")
	}
	assert.NotContains(t, f.node.takeCalls(), folder)

	// An old agent does not say that the domain is gone.
	f.node.set(func(n *deployNode) { n.removeErr = status.Error(codes.Unimplemented, "unknown service") })
	require.Error(t, f.removeFolders(t, f.svc))
	assert.NotContains(t, f.node.takeCalls(), folder)

	f.node.set(func(n *deployNode) {
		n.removeErr = nil
		n.onDeleteFolder = func(context.Context, *agentv1.DeleteRequest) (*agentv1.DeleteResponse, error) {
			return nil, status.Error(codes.Unknown, "file worker delete failed")
		}
	})
	require.ErrorContains(t, f.removeFolders(t, f.svc), "file worker delete failed")
	f.node.set(func(n *deployNode) {
		n.onDeleteFolder = func(context.Context, *agentv1.DeleteRequest) (*agentv1.DeleteResponse, error) {
			return &agentv1.DeleteResponse{}, nil
		}
	})
	require.ErrorContains(t, f.removeFolders(t, f.svc), "did not confirm")
	require.NotNil(t, f.queued(t, site))
	require.NotEmpty(t, f.node.releasesOf(site.Name))

	// Another panel process finishes it.
	f.node.set(func(n *deployNode) { n.onDeleteFolder = nil })
	f.node.takeCalls()
	require.NoError(t, f.removeFolders(t, f.newService(f.db)))
	assert.Contains(t, f.node.takeCalls(), folder)
	assert.Nil(t, f.queued(t, site))
}

// The node still has the domain: nothing is deleted under its feet, and the
// account is sent again.
func TestFolderRemovalWaitsForTheDomainToGo(t *testing.T) {
	f := setupSites(t)
	for _, served := range []bool{true, false} {
		site, _, _ := f.served(t)
		f.removeRow(t, site, false)
		if !served {
			f.node.set(func(n *deployNode) { delete(n.pushed, site.Name) })
		}
		f.node.takeCalls()
		var repaired []uuid.UUID
		svc := f.newService(f.db).WithRepair(func(id uuid.UUID) { repaired = append(repaired, id) })
		require.ErrorContains(t, f.removeFolders(t, svc), "still has the domain")
		assert.Equal(t, []uuid.UUID{f.account.ID}, repaired)
		assert.Equal(t, []string{"RemoveSite " + site.Name}, f.node.takeCalls())
		require.NotNil(t, f.queued(t, site))

		f.node.set(func(n *deployNode) {
			delete(n.pushed, site.Name)
			n.gone[site.Name] = true
		})
		require.NoError(t, f.removeFolders(t, svc))
		assert.Len(t, repaired, 1)
	}
}

// sameName adds a domain with the name of the removed one.
func (f *siteFixture) sameName(t *testing.T, gone *models.Domain) *models.Domain {
	t.Helper()
	d := &models.Domain{AccountID: f.account.ID, Name: gone.Name, Type: models.DomainTypeAddon,
		Status: models.DomainStatusActive, DocumentRoot: "public_html/again"}
	require.NoError(t, repo.NewDomainRepo(f.db).Create(t.Context(), d))
	return d
}

func TestFolderRemovalSparesWhatCameAfterIt(t *testing.T) {
	f := setupSites(t)
	for _, tc := range []struct {
		name string
		then func(t *testing.T, gone *models.Domain)
	}{
		{"the domain was added again", func(t *testing.T, gone *models.Domain) { f.sameName(t, gone) }},
		{"added again and removed with its files kept", func(t *testing.T, gone *models.Domain) {
			again := f.sameName(t, gone)
			f.turnOn(t, again)
			require.NoError(t, f.svc.Publish(t.Context(), again, f.onNode(again)))
			f.removeDomain(t, again, true)
		}},
		{"another domain serves the folder", func(t *testing.T, gone *models.Domain) {
			f.addDomain(t, models.DomainTypeAddon, models.StaticDocumentRoot(gone.Name), nil)
		}},
		{"a subdomain serves a folder in it", func(t *testing.T, gone *models.Domain) {
			parent := f.addDomain(t, models.DomainTypeAddon, "public_html/parent", nil)
			require.NoError(t, repo.NewSubdomainRepo(f.db).Create(t.Context(), &models.Subdomain{
				AccountID: f.account.ID, DomainID: parent.ID, Prefix: "blog",
				Status: models.DomainStatusActive, DocumentRoot: "sites/" + gone.Name + "/blog",
			}))
		}},
		{"a domain serves the folder around it", func(t *testing.T, _ *models.Domain) {
			all := f.addDomain(t, models.DomainTypeAddon, "sites", nil)
			t.Cleanup(func() {
				_, _ = f.db.ExecContext(context.WithoutCancel(t.Context()), `DELETE FROM domains WHERE id=$1`, all.ID)
			})
		}},
		{"sites became a link", func(t *testing.T, _ *models.Domain) {
			f.node.set(func(n *deployNode) { n.sitesIsLink = true })
			t.Cleanup(func() { f.node.set(func(n *deployNode) { n.sitesIsLink = false }) })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site, _, _ := f.served(t)
			f.removeDomain(t, site, false)
			require.NotNil(t, f.queued(t, site))
			tc.then(t, site)
			f.node.takeCalls()
			require.NoError(t, f.removeFolders(t, f.svc))
			assert.NotContains(t, f.node.takeCalls(), "Delete sites/"+site.Name)
			assert.NotEmpty(t, f.node.releasesOf(site.Name))
			assert.Nil(t, f.queued(t, site), "the folder has a new owner for good")
		})
	}
}

// The account is in a restore or on its way to another node.
func TestFolderRemovalLeavesASuspendedAccountAlone(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	f.removeDomain(t, site, false)
	f.node.takeCalls()
	f.suspend(t)
	require.NoError(t, f.removeFolders(t, f.svc))
	assert.Empty(t, f.node.takeCalls())
	require.NotNil(t, f.queued(t, site))
	assert.Zero(t, f.queued(t, site).attempts)

	// The home of a removed account is the node's to delete.
	f.exec(t, `UPDATE accounts SET status='deleted' WHERE id=$1`, f.account.ID)
	require.NoError(t, f.removeFolders(t, f.svc))
	assert.Empty(t, f.node.takeCalls())
	assert.Nil(t, f.queued(t, site))
}

// A billing hold pauses the removal like a suspension, without counting
// failed attempts, and a deleted account's hold keeps nothing queued.
func TestFolderRemovalWaitsForABillingHold(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	f.removeDomain(t, site, false)
	f.node.takeCalls()
	f.exec(t, `UPDATE accounts SET billing_hold=true WHERE id=$1`, f.account.ID)
	require.NoError(t, f.removeFolders(t, f.svc))
	assert.Empty(t, f.node.takeCalls())
	require.NotNil(t, f.queued(t, site))
	assert.Zero(t, f.queued(t, site).attempts)

	f.exec(t, `UPDATE accounts SET status='deleted' WHERE id=$1`, f.account.ID)
	require.NoError(t, f.removeFolders(t, f.svc))
	assert.Nil(t, f.queued(t, site))
}

// A deploy at work may still put a version there.
func TestFolderRemovalWaitsForARunner(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	dep := f.finish(t, site)
	f.exec(t, `UPDATE static_deploys SET claimed_by='another panel', claimed_at=NOW() WHERE id=$1`, dep.ID)
	f.removeDomain(t, site, false)
	f.node.takeCalls()
	require.ErrorContains(t, f.removeFolders(t, f.svc), "still at work")
	assert.Empty(t, f.node.takeCalls())
	require.NoError(t, repo.NewStaticDeployRepo(f.db).ReleaseLease(t.Context(), dep.ID, "another panel"))
	require.NoError(t, f.removeFolders(t, f.svc))
	assert.Nil(t, f.queued(t, site))
}

// While the node may be deleting, the domain cannot be added again, also
// when the node's answer is lost.
func TestFolderRemovalKeepsTheAccountLockedUntilTheNodeIsDone(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	f.removeDomain(t, site, false)
	const limit, margin = 600 * time.Millisecond, 300 * time.Millisecond
	f.svc.WithFolderTime(limit, margin)
	for _, lost := range []string{"deadline", "connection", "shutdown"} {
		t.Run(lost, func(t *testing.T) {
			started := make(chan time.Time, 1)
			f.node.set(func(n *deployNode) {
				n.onDeleteFolder = func(ctx context.Context, _ *agentv1.DeleteRequest) (*agentv1.DeleteResponse, error) {
					started <- time.Now()
					if lost == "connection" {
						return nil, status.Error(codes.Unavailable, "connection reset")
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}
			})
			f.exec(t, `UPDATE static_site_removals SET next_attempt_at=NOW() - INTERVAL '1 hour' WHERE domain_id=$1`, site.ID)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- f.svc.RemoveFolders(ctx) }()
			began := <-started
			wait := limit + margin
			if lost == "shutdown" {
				cancel()
				wait = margin
			}
			// Adding a domain takes this lock first.
			tx, err := f.db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer tx.Rollback() //nolint:errcheck
			_, err = repo.NewAccountRepo(tx).FindByIDForUpdate(t.Context(), f.account.ID)
			require.NoError(t, err)
			assert.GreaterOrEqual(t, time.Since(began), wait-50*time.Millisecond)
			require.NoError(t, tx.Rollback())
			require.Error(t, <-done)
			require.NotNil(t, f.queued(t, site), "it is asked again")
		})
	}
}

// Two panels never work on one folder.
func TestFolderRemovalOnTwoPanels(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	f.removeDomain(t, site, false)
	f.node.takeCalls()
	other := f.newService(f.db)
	f.node.set(func(n *deployNode) {
		n.onDeleteFolder = func(context.Context, *agentv1.DeleteRequest) (*agentv1.DeleteResponse, error) {
			assert.NoError(t, other.RemoveFolders(t.Context()))
			return nil, nil
		}
	})
	require.NoError(t, f.removeFolders(t, f.svc))
	calls := f.node.takeCalls()
	assert.Len(t, slices.DeleteFunc(calls, func(c string) bool { return c != "Delete sites/"+site.Name }), 1)
}

func TestRunnerRemovesFolders(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	f.removeDomain(t, site, false)
	f.exec(t, `UPDATE static_site_removals SET next_attempt_at=NOW() WHERE domain_id=$1`, site.ID)
	f.start(t)
	require.Eventually(t, func() bool { return f.queued(t, site) == nil }, 10*time.Second, 20*time.Millisecond)
	assert.Empty(t, f.node.releasesOf(site.Name))
}

func TestCancelFolderRemovals(t *testing.T) {
	f, other := setupSites(t), setupSites(t)
	site, _, _ := f.served(t)
	f.removeDomain(t, site, false)
	theirs, _, _ := other.served(t)
	other.removeDomain(t, theirs, false)
	n, err := repo.NewStaticSiteRemovalRepo(f.db).CancelForAccount(t.Context(), f.account.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Nil(t, f.queued(t, site))
	assert.NotNil(t, other.queued(t, theirs))
}

func TestFolderRemovalSkipsALockedAccount(t *testing.T) {
	f := setupSites(t)
	site, _, _ := f.served(t)
	f.removeDomain(t, site, false)
	f.node.takeCalls()
	f.exec(t, "UPDATE static_site_removals SET next_attempt_at=NOW() WHERE domain_id=$1", site.ID)

	// Account termination holds this row and will cascade into the queue.
	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = repo.NewAccountRepo(tx).FindByIDForUpdate(t.Context(), f.account.ID)
	require.NoError(t, err)
	worker, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer worker.Rollback() //nolint:errcheck
	item, err := repo.NewStaticSiteRemovalRepo(worker).LockDue(t.Context())
	require.NoError(t, err)
	assert.Nil(t, item, "the worker must not claim a folder and then wait for the account")
	require.NoError(t, worker.Rollback())
	require.NoError(t, tx.Rollback())
	require.NoError(t, f.svc.RemoveFolders(t.Context()))
	assert.Nil(t, f.queued(t, site))
}
