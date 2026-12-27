package staticsite_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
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

const revisionsWait = 10 * time.Second

// setupRevisions is a static account whose node keeps earlier versions, with
// short waits between attempts. No other account has a choice or gets one, as
// the fake node has one setting for all.
func setupRevisions(t *testing.T, kind string) *siteFixture {
	t.Helper()
	f := setupSitesForKind(t, kind)
	f.exec(t, `DELETE FROM static_revisions`)
	f.exec(t, `UPDATE node_health SET capabilities='{}' WHERE node_id<>$1`, *f.account.NodeID)
	f.beat(t, time.Now(), models.StaticSitesCapability, models.StaticRevisionsCapability)
	f.svc.WithRevisionsTimes(200*time.Millisecond, 10*time.Millisecond)
	return f
}

func (f *siteFixture) beat(t *testing.T, at time.Time, caps ...string) {
	t.Helper()
	require.NoError(t, repo.NewNodeHealthRepo(f.db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: *f.account.NodeID, ReceivedAt: at.UTC(), Capabilities: caps,
	}))
}

func (f *siteFixture) choice(t *testing.T) *models.StaticRevisions {
	t.Helper()
	c, err := repo.NewStaticRevisionsRepo(f.db).Find(t.Context(), f.account.ID)
	require.NoError(t, err)
	return c
}

func (f *siteFixture) choose(t *testing.T, enabled bool) *staticsite.RevisionsView {
	t.Helper()
	v, err := f.svc.SetRevisions(t.Context(), f.account, enabled, true)
	require.NoError(t, err)
	return v
}

func (f *siteFixture) waitConfirmed(t *testing.T) *models.StaticRevisions {
	t.Helper()
	require.Eventually(t, func() bool {
		c := f.choice(t)
		return c != nil && !c.Pending()
	}, revisionsWait, 5*time.Millisecond)
	return f.choice(t)
}

// seen returns the number of tenant pushes and of ApplyRevisions calls.
func (n *deployNode) seen() (pushes, applies int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.tenants), n.applies
}

func (n *deployNode) keepSetting() *uint32 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.keeps
}

func TestApplyUntilSettled(t *testing.T) {
	for _, kind := range []string{models.KindStatic, models.KindHosting} { // the hosting one has no plan
		t.Run(kind, func(t *testing.T) {
			f := setupRevisions(t, kind)
			var calls atomic.Int32
			f.node.set(func(n *deployNode) {
				n.onApply = func(ctx context.Context) (*agentv1.RevisionsState, error) {
					if calls.Add(1) <= 2 {
						return &agentv1.RevisionsState{Set: true, Keep: models.StaticRevisionsKeep}, nil
					}
					return nil, nil
				}
			})
			f.choose(t, true)
			f.start(t)
			f.waitConfirmed(t)
			time.Sleep(60 * time.Millisecond) // three looks of the runner
			pushes, applies := f.node.seen()
			assert.Equal(t, 3, applies)
			assert.Equal(t, 1, pushes, "the node had the setting after the first")
			assert.EqualValues(t, 5, *f.node.keepSetting())
			assert.Empty(t, f.takeNotices(), "nothing of the account changed for its webhooks")
		})
	}
}

// Only an answer about the stored setting counts, and the account is sent
// again after any other.
func TestApplyOldKeep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		keep    *uint32
	}{
		{"another keep", true, new(uint32(0))},
		{"not set", true, nil},
		{"not set reads as the keep of off", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupRevisions(t, models.KindStatic)
			var calls atomic.Int32
			f.node.set(func(n *deployNode) {
				n.onApply = func(context.Context) (*agentv1.RevisionsState, error) {
					if calls.Add(1) > 2 {
						return nil, nil
					}
					// As a node restored to an older state.
					n.mu.Lock()
					defer n.mu.Unlock()
					n.keeps = tc.keep
					state := n.state()
					state.Settled = true
					return state, nil
				}
			})
			_, err := repo.NewStaticRevisionsRepo(f.db).Set(t.Context(), f.account.ID, tc.enabled)
			require.NoError(t, err)
			f.start(t)
			f.waitConfirmed(t)
			pushes, applies := f.node.seen()
			assert.Equal(t, 3, applies)
			assert.Equal(t, 3, pushes)
		})
	}
}

// The last choice wins, one call at a time, and the answer to the earlier one
// confirms nothing. The call outlives neither its lease nor holds the account.
func TestSetDuringApply(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	entered, leave := make(chan context.Context, 1), make(chan struct{})
	var calls, running, most atomic.Int32
	f.node.set(func(n *deployNode) {
		n.onApply = func(ctx context.Context) (*agentv1.RevisionsState, error) {
			most.Store(max(most.Load(), running.Add(1)))
			defer running.Add(-1)
			if calls.Add(1) == 1 {
				entered <- ctx
				<-leave
				return &agentv1.RevisionsState{Set: true, Keep: 5, Settled: true}, nil
			}
			return nil, nil
		}
	})
	f.choose(t, true)
	f.start(t)
	ctx := <-entered
	deadline, ok := ctx.Deadline()
	require.True(t, ok)
	assert.Greater(t, time.Until(deadline), 14*time.Minute)
	assert.LessOrEqual(t, time.Until(deadline), 15*time.Minute)
	var until time.Time
	require.NoError(t, f.db.QueryRow(`SELECT claimed_until FROM static_revisions WHERE account_id=$1`, f.account.ID).Scan(&until))
	assert.Greater(t, until.Sub(deadline), time.Minute, "the lease ends after the call")
	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	_, err = tx.Exec(`SELECT id FROM accounts WHERE id=$1 FOR UPDATE NOWAIT`, f.account.ID)
	require.NoError(t, err, "the account is not locked during the call")
	require.NoError(t, tx.Rollback())

	f.choose(t, false)
	time.Sleep(60 * time.Millisecond) // three looks of the runner
	assert.EqualValues(t, 1, calls.Load(), "one call per account at a time")
	close(leave)
	got := f.waitConfirmed(t)
	assert.False(t, got.Enabled)
	assert.EqualValues(t, 2, calls.Load())
	assert.EqualValues(t, 1, most.Load())
	assert.Zero(t, *f.node.keepSetting())
}

func TestNodeDownThenBack(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	down := status.Error(codes.Unavailable, "down")
	f.node.set(func(n *deployNode) {
		n.dropTenant = down
		n.onRevisions = func(context.Context) error { return down }
	})
	view := f.choose(t, true)
	assert.True(t, view.Pending)
	assert.Nil(t, view.Versions)
	f.start(t)
	require.Eventually(t, func() bool { c := f.choice(t); return c.Attempts >= 1 }, revisionsWait, 5*time.Millisecond)
	assert.True(t, f.choice(t).Pending())
	_, applies := f.node.seen()
	assert.Zero(t, applies, "nothing to confirm before the node has the setting")

	// Heartbeats stopped: the choice is still taken, and nothing is sent.
	f.beat(t, time.Now().Add(-time.Hour), models.StaticSitesCapability, models.StaticRevisionsCapability)
	require.Eventually(t, func() bool {
		before, _ := f.node.seen()
		time.Sleep(60 * time.Millisecond)
		after, _ := f.node.seen()
		return before == after
	}, revisionsWait, time.Millisecond)
	view = f.choose(t, false)
	assert.True(t, view.Available)
	assert.False(t, view.Enabled)
	assert.True(t, view.Pending)

	f.node.set(func(n *deployNode) { n.dropTenant, n.onRevisions = nil, nil })
	f.beat(t, time.Now(), models.StaticSitesCapability, models.StaticRevisionsCapability)
	assert.False(t, f.waitConfirmed(t).Enabled)
	assert.Zero(t, *f.node.keepSetting())
}

func TestNodeWithoutCapability(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	f.beat(t, time.Now(), models.StaticSitesCapability)
	f.start(t)
	for _, enabled := range []bool{true, false} {
		_, err := f.svc.SetRevisions(t.Context(), f.account, enabled, true)
		require.ErrorIs(t, err, staticsite.ErrNodeUnsupported)
	}
	view, err := f.svc.Revisions(t.Context(), f.account)
	require.NoError(t, err)
	raw, err := json.Marshal(view)
	require.NoError(t, err)
	assert.JSONEq(t, `{"available":false,"enabled":false,"keep":0,"pending":false,"versions":null,"bytes":null}`, string(raw))
	domains, err := repo.NewDomainRepo(f.db).ListByAccount(t.Context(), f.account.ID)
	require.NoError(t, err)
	f.waitState(t, f.finish(t, &domains[0]).ID, models.StaticDeployActive)
	assert.Nil(t, f.choice(t))
	pushes, applies := f.node.seen()
	assert.Zero(t, pushes)
	assert.Zero(t, applies)

	// An account that came here with a choice keeps it and waits.
	_, err = repo.NewStaticRevisionsRepo(f.db).Set(t.Context(), f.account.ID, true)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return f.choice(t).Attempts > 1 }, revisionsWait, 5*time.Millisecond)
	assert.True(t, f.choice(t).Pending())
	pushes, applies = f.node.seen()
	assert.Zero(t, pushes)
	assert.Zero(t, applies)
}

func TestTurnOffNeedsConfirmation(t *testing.T) {
	for _, versions := range []uint32{0, 3} {
		f := setupRevisions(t, models.KindStatic)
		f.node.set(func(n *deployNode) { n.revisions = versions })
		woken := 0
		f.svc.WithWake(func() { woken++ })
		view := f.choose(t, true)
		assert.True(t, view.Changed)
		assert.Equal(t, 1, woken)
		_, err := f.svc.SetRevisions(t.Context(), f.account, false, false)
		require.ErrorIs(t, err, staticsite.ErrConfirmationRequired)
		assert.True(t, f.choice(t).Enabled)
		assert.EqualValues(t, 2, f.choice(t).Version, "off by default, then on")

		assert.True(t, f.choose(t, false).Changed)
		assert.Equal(t, 2, woken)
		view, err = f.svc.SetRevisions(t.Context(), f.account, false, false)
		require.NoError(t, err, "off already")
		assert.False(t, view.Changed)
		assert.False(t, view.Enabled)
		assert.EqualValues(t, 3, f.choice(t).Version)
	}
}

func TestSetRevisionsOfASuspendedAccount(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	f.account.Status = models.StatusSuspended
	_, err := f.svc.SetRevisions(t.Context(), f.account, true, false)
	require.ErrorIs(t, err, staticsite.ErrAccountSuspended)
	assert.Nil(t, f.choice(t))
	view, err := f.svc.Revisions(t.Context(), f.account)
	require.NoError(t, err)
	assert.True(t, view.Available)
}

func TestRevisionsView(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	f.choose(t, true)
	f.node.set(func(n *deployNode) { n.keeps, n.revisions, n.revisionBytes = new(uint32(5)), 12, 1<<20 })
	show := func() string {
		view, err := f.svc.Revisions(t.Context(), f.account)
		require.NoError(t, err)
		raw, err := json.Marshal(view)
		require.NoError(t, err)
		return string(raw)
	}
	assert.JSONEq(t, `{"available":true,"enabled":true,"keep":5,"pending":true,"versions":12,"bytes":1048576}`, show())
	f.start(t)
	f.waitConfirmed(t)
	assert.JSONEq(t, `{"available":true,"enabled":true,"keep":5,"pending":false,"versions":12,"bytes":1048576}`, show())

	// One that does not have the choice has counted nothing.
	f.node.set(func(n *deployNode) { n.keeps = nil })
	assert.JSONEq(t, `{"available":true,"enabled":true,"keep":5,"pending":false,"versions":null,"bytes":null}`, show())

	// A node that does not answer in time leaves the numbers out.
	f.node.set(func(n *deployNode) {
		n.onRevisions = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	})
	begun := time.Now()
	assert.JSONEq(t, `{"available":true,"enabled":true,"keep":5,"pending":false,"versions":null,"bytes":null}`, show())
	assert.Less(t, time.Since(begun), 2*time.Second)
}

// A deploy decides before the node has the version, so the first one of a new
// account does not count as a site it had.
func TestFirstDeployDecidesOff(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site := f.addSite(t)
	f.beat(t, time.Now(), models.StaticSitesCapability)
	// Holds up the pass at its next step, as it would decide too.
	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('static-revisions-due', 0))`)
	require.NoError(t, err)
	var before *models.StaticRevisions
	f.node.set(func(n *deployNode) {
		n.onDeploy = func(ctx context.Context, _ *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
			before, _ = repo.NewStaticRevisionsRepo(f.db).Find(ctx, f.account.ID)
			return nil, nil
		}
	})
	f.start(t)
	require.Eventually(t, func() bool {
		var waiting bool
		err := f.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted)`).Scan(&waiting)
		return err == nil && waiting
	}, revisionsWait, 5*time.Millisecond)
	f.beat(t, time.Now(), models.StaticSitesCapability, models.StaticRevisionsCapability)
	f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
	require.NotNil(t, before)
	assert.False(t, before.Enabled)
	require.NoError(t, tx.Rollback())
	assert.False(t, f.waitConfirmed(t).Enabled)
}

func TestExistingSiteStartsOn(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	f.beat(t, time.Now(), models.StaticSitesCapability)
	site := f.addSite(t)
	f.start(t)
	f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
	require.Nil(t, f.choice(t))
	f.beat(t, time.Now(), models.StaticSitesCapability, models.StaticRevisionsCapability)
	assert.True(t, f.waitConfirmed(t).Enabled)
	assert.EqualValues(t, 5, *f.node.keepSetting())
}

// No more accounts than the limit are worked on at once by all panels.
func TestRevisionsAtOnce(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	f.choose(t, true)
	// As claimed by other panels.
	for range 4 {
		other := setupSitesForKind(t, models.KindStatic)
		other.exec(t, `INSERT INTO static_revisions (account_id, enabled, claimed_by, claimed_until) VALUES ($1, true, $2, NOW() + interval '1 hour')`,
			other.account.ID, uuid.New())
	}
	f.start(t)
	time.Sleep(100 * time.Millisecond)
	_, applies := f.node.seen()
	assert.Zero(t, applies)
	f.exec(t, `UPDATE static_revisions SET claimed_until = NOW() WHERE account_id = (SELECT account_id FROM static_revisions WHERE claimed_by IS NOT NULL AND account_id <> $1 LIMIT 1)`, f.account.ID)
	require.Eventually(t, func() bool { return !f.choice(t).Pending() }, revisionsWait, 5*time.Millisecond)
}

// A panel that stops during the call gives the choice back at once.
func TestStopDuringApply(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	f.svc.WithRevisionsTimes(200*time.Millisecond, time.Hour)
	entered := make(chan struct{}, 1)
	f.node.set(func(n *deployNode) {
		n.onApply = func(ctx context.Context) (*agentv1.RevisionsState, error) {
			entered <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}
	})
	f.choose(t, true)
	_, stop := f.start(t)
	<-entered
	stop()
	f.node.set(func(n *deployNode) { n.onApply = nil })
	f.start(t)
	f.waitConfirmed(t)
}

func TestActivateIncomplete(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	site := f.addSite(t)
	_, stop := f.start(t)
	first, second := f.finish(t, site), (*models.StaticDeploy)(nil)
	f.waitState(t, first.ID, models.StaticDeployActive)
	second = f.finish(t, site)
	f.waitState(t, second.ID, models.StaticDeployActive)
	stop()
	long := strings.Repeat("a", 5000)
	paths := []string{"<b>a.html</b>", "x\x1b[31m", long}
	for len(paths) < 25 {
		paths = append(paths, "more")
	}
	var asked []bool
	f.node.set(func(n *deployNode) {
		n.onActivate = func(_ context.Context, req *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
			asked = append(asked, req.GetAcceptIncomplete())
			if req.GetAcceptIncomplete() {
				return nil, nil
			}
			return &agentv1.ActivateSiteResponse{Error: &agentv1.SiteError{
				Code: "revision_incomplete", Message: "The version lacks files.", Paths: paths, Count: 23,
			}}, nil
		}
	})
	_, err := f.svc.Activate(t.Context(), site, first.ID, false, nil)
	var refused *staticsite.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "revision_incomplete", refused.Why.Code)
	assert.Equal(t, "The version lacks files.", refused.Why.Message)
	assert.Equal(t, 23, refused.Why.Count)
	require.Len(t, refused.Why.Paths, 20)
	assert.Equal(t, []string{"<b>a.html</b>", "x\x1b[31m", long[:4096]}, refused.Why.Paths[:3])
	f.requireLive(t, site, second.ID)
	assert.Equal(t, second.ID, *f.site(t, site.ID).ActiveRelease)

	out, err := f.svc.Activate(t.Context(), site, first.ID, true, nil)
	require.NoError(t, err)
	assert.Equal(t, first.ID.String(), out.ID)
	assert.Equal(t, []bool{false, true}, asked)
}

// Turning a site off keeps its versions on the node, so an account without a
// site at that moment does not lose them to its first choice.
func TestTurnedOffSiteStartsOn(t *testing.T) {
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprintf("on again %t", again), func(t *testing.T) {
			f := setupRevisions(t, models.KindHosting)
			f.beat(t, time.Now(), models.StaticSitesCapability)
			site := f.addSite(t)
			f.start(t)
			for range 2 {
				f.waitState(t, f.finish(t, site).ID, models.StaticDeployActive)
			}
			require.NoError(t, f.svc.Disable(t.Context(), site, false))
			if again {
				f.turnOn(t, site)
			}
			f.beat(t, time.Now(), models.StaticSitesCapability, models.StaticRevisionsCapability)
			assert.True(t, f.waitConfirmed(t).Enabled)
			assert.EqualValues(t, 5, *f.node.keepSetting())
		})
	}
}

// The version of a first deploy whose answer was lost, or whose panel
// stopped, is no site the account had, even when the node began to keep
// earlier versions in between.
func TestRepeatedFirstDeployDecidesOff(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped %t", stopped), func(t *testing.T) {
			f := setupRevisions(t, models.KindHosting)
			f.beat(t, time.Now(), models.StaticSitesCapability)
			site := f.addSite(t)
			entered, leave := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			f.node.set(func(n *deployNode) {
				n.onDeploy = func(ctx context.Context, req *agentv1.DeploySiteRequest) (*agentv1.DeploySiteResponse, error) {
					if calls.Add(1) > 1 {
						return nil, nil
					}
					n.mu.Lock()
					n.releases[site.Name], n.live[site.Name] = []string{req.GetReleaseId()}, req.GetReleaseId()
					n.mu.Unlock()
					close(entered)
					select {
					case <-leave:
					case <-ctx.Done():
					}
					return nil, status.Error(codes.Unavailable, "answer lost")
				}
			})
			dep := f.finish(t, site)
			_, stop := f.start(t)
			<-entered
			if stopped {
				stop()
			}
			f.beat(t, time.Now(), models.StaticSitesCapability, models.StaticRevisionsCapability)
			close(leave)
			if stopped {
				f.start(t)
			} else {
				require.Eventually(t, func() bool { return f.stored(t, dep.ID).Attempts == 1 }, revisionsWait, 5*time.Millisecond)
				f.exec(t, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, dep.ID)
			}
			f.waitState(t, dep.ID, models.StaticDeployActive)
			assert.EqualValues(t, 2, calls.Load())
			got := f.waitConfirmed(t)
			assert.False(t, got.Enabled)
			assert.EqualValues(t, 1, got.Version)
		})
	}
}

// The node may still have the earlier setting when the choice changes, and
// would delete versions for it: it is not told to settle then.
func TestSetBeforeApply(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	f.choose(t, false)
	var once sync.Once
	var settled []uint32
	f.node.set(func(n *deployNode) {
		n.keeps = new(uint32(0))
		n.onRevisions = func(ctx context.Context) error {
			var err error
			once.Do(func() { _, err = repo.NewStaticRevisionsRepo(f.db).Set(ctx, f.account.ID, true) })
			return err
		}
		n.onApply = func(context.Context) (*agentv1.RevisionsState, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			settled = append(settled, *n.keeps)
			return nil, nil
		}
	})
	_, stop := f.start(t)
	assert.True(t, f.waitConfirmed(t).Enabled)
	stop()
	assert.Equal(t, []uint32{5}, settled)
}

// A panic is one failed attempt: the claim is given back long before its
// lease ends, and the runner goes on.
func TestPanicDuringApply(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	f.choose(t, true)
	var panics atomic.Int32
	dial := f.dial
	f.dial = func() (*grpc.ClientConn, error) {
		if panics.Add(1) == 1 {
			panic("while the node is called")
		}
		return dial()
	}
	f.svc.WithRevisionsTimes(200*time.Millisecond, 300*time.Millisecond)
	f.start(t)
	require.Eventually(t, func() bool { return f.choice(t).Attempts == 1 }, revisionsWait, 5*time.Millisecond)
	assert.True(t, f.choice(t).Pending())
	f.waitConfirmed(t)
}

// Deploys have places of their own, also when every confirmation waits for
// its node.
func TestDeploysBesideBusyConfirmations(t *testing.T) {
	f := setupRevisions(t, models.KindHosting)
	for range 4 {
		other := setupSitesForKind(t, models.KindStatic)
		other.beat(t, time.Now(), models.StaticSitesCapability, models.StaticRevisionsCapability)
		_, err := repo.NewStaticRevisionsRepo(f.db).Set(t.Context(), other.account.ID, true)
		require.NoError(t, err)
	}
	leave := make(chan struct{})
	defer close(leave)
	f.node.set(func(n *deployNode) {
		n.onApply = func(ctx context.Context) (*agentv1.RevisionsState, error) {
			select {
			case <-leave:
			case <-ctx.Done():
			}
			return nil, ctx.Err()
		}
	})
	f.start(t)
	busy := func() bool { _, applies := f.node.seen(); return applies == 4 }
	require.Eventually(t, busy, revisionsWait, 5*time.Millisecond)
	f.waitState(t, f.finish(t, f.addSite(t)).ID, models.StaticDeployActive)
	assert.True(t, busy())
	assert.True(t, f.choice(t).Pending(), "no place for it")
}

// A choice can wait for the capability for ever, which is no news.
func TestWaitingForTheCapabilityIsQuiet(t *testing.T) {
	f := setupRevisions(t, models.KindStatic)
	f.choose(t, true)
	f.beat(t, time.Now(), models.StaticSitesCapability)
	var out bytes.Buffer
	_, stop := f.start(t, func(c *staticsite.RunnerConfig) { c.Logger = slog.New(slog.NewTextHandler(&out, nil)) })
	require.Eventually(t, func() bool { return f.choice(t).Attempts > 1 }, revisionsWait, 5*time.Millisecond)
	stop()
	assert.NotContains(t, out.String(), "earlier versions")
}
