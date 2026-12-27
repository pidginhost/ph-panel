package staticsite_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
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

// logBuffer collects log lines of several goroutines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLogs(t *testing.T) *logBuffer {
	t.Helper()
	logs, previous := &logBuffer{}, slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs
}

// offAndOn turns a served site off and on again: the versions stay, none is
// live, and the node's link still names the last live one.
func (f *siteFixture) offAndOn(t *testing.T, site *models.Domain) {
	t.Helper()
	require.NoError(t, f.svc.Disable(t.Context(), f.domain(t, site.ID), false))
	f.turnOn(t, site)
	f.node.takeCalls()
}

// linkedOnly returns a site without a live version, whose only version is
// the one the node's link names, with its deploy.
func (f *siteFixture) linkedOnly(t *testing.T) (*models.Domain, uuid.UUID) {
	t.Helper()
	site := f.addSite(t)
	dep := f.finish(t, site)
	_, stop := f.start(t)
	f.waitState(t, dep.ID, models.StaticDeployActive)
	stop()
	f.offAndOn(t, site)
	require.Equal(t, models.StaticDeployKept, f.stored(t, dep.ID).State)
	return site, dep.ID
}

func TestDeleteReleaseTheLinkNames(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.served(t)
	f.offAndOn(t, site)
	require.False(t, f.listed(t, site, second).Live)
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, second, nil), staticsite.ErrReleaseLinked)
	assert.Len(t, f.node.releasesOf(site.Name), 2)
	assert.Nil(t, f.activation(t, site), "nothing is left reserved")

	// The only one goes with the site on the node; the site stays on.
	require.NoError(t, f.svc.DeleteRelease(t.Context(), site, first, nil))
	require.NoError(t, f.svc.DeleteRelease(t.Context(), site, second, nil))
	assert.Empty(t, f.node.releasesOf(site.Name))
	require.NotNil(t, f.site(t, site.ID))
	assert.Nil(t, f.activation(t, site))
	releases, err := f.svc.Releases(t.Context(), site)
	require.NoError(t, err)
	assert.Empty(t, releases)

	// With a deploy, which the customer sees as removed, and after a failure
	// whose reason goes with the version.
	other, only := f.linkedOnly(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(50*time.Millisecond, 10*time.Millisecond)
	_, err = f.svc.Activate(t.Context(), other, only, false, nil)
	require.ErrorIs(t, err, staticsite.ErrVhostNotConfirmed)
	require.NoError(t, f.svc.DeleteRelease(t.Context(), other, only, nil))
	assert.Equal(t, models.StaticDeployRemoved, f.stored(t, only).State)
	assert.Nil(t, f.activation(t, other))
}

// The reason of a failed activation stays while its version does.
func TestDeleteReleaseTheLinkNamesKeepsTheReason(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(50*time.Millisecond, 10*time.Millisecond)
	_, err := f.svc.Activate(t.Context(), site, first, false, nil)
	require.ErrorIs(t, err, staticsite.ErrVhostNotConfirmed)
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, first, nil), staticsite.ErrReleaseLinked)
	require.NotNil(t, f.listed(t, site, first).Activation)
}

// Removing the site on the node must not meet a version that arrives.
func TestDeleteReleaseTheLinkNamesBesideOthers(t *testing.T) {
	t.Run("a deploy and an activation start meanwhile", func(t *testing.T) {
		f := setupSites(t)
		site, only := f.linkedOnly(t)
		arrived, leave := make(chan struct{}), make(chan struct{})
		f.node.set(func(n *deployNode) {
			n.onRemove = func(context.Context) error {
				close(arrived)
				<-leave
				return nil
			}
		})
		before := f.node.deployCount()
		done := make(chan error, 1)
		ctx := context.WithoutCancel(t.Context())
		go func() { done <- f.svc.DeleteRelease(ctx, site, only, nil) }()
		select {
		case <-arrived:
		case err := <-done:
			require.FailNow(t, "the site was not removed", "%v", err)
		}
		assert.Nil(t, f.listed(t, site, only).Activation, "it is not being made live")
		dep := f.finish(t, site)
		f.start(t)
		_, err := f.newService(f.db).Activate(t.Context(), site, only, false, nil)
		assert.Error(t, err)
		time.Sleep(200 * time.Millisecond)
		assert.Equal(t, before, f.node.deployCount(), "the deploy waits for the removal")
		close(leave)
		require.NoError(t, <-done)
		f.waitState(t, dep.ID, models.StaticDeployActive)
		f.requireLive(t, site, dep.ID)
		assert.Equal(t, []string{dep.ID.String()}, f.node.releasesOf(site.Name))
	})
	t.Run("a deploy is applying", func(t *testing.T) {
		f := setupSites(t)
		site, only := f.linkedOnly(t)
		f.finish(t, site)
		require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, only, nil), staticsite.ErrDeployRunning)
		assert.NotContains(t, f.node.takeCalls(), "RemoveSite "+site.Name)
		assert.Len(t, f.node.releasesOf(site.Name), 1)
	})
	t.Run("another version came since", func(t *testing.T) {
		f := setupSites(t)
		site, only := f.linkedOnly(t)
		f.whenReserved(site, func() { f.onNode(site) })
		require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, only, nil), staticsite.ErrReleaseLinked)
		assert.Len(t, f.node.releasesOf(site.Name), 2)
		assert.Nil(t, f.activation(t, site))
	})
	t.Run("the site is turned off", func(t *testing.T) {
		f := setupSites(t)
		site, only := f.linkedOnly(t)
		f.whenReserved(site, func() { assert.NoError(t, f.svc.Disable(t.Context(), f.domain(t, site.ID), false)) })
		require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, only, nil), staticsite.ErrStaticSiteOff)
		assert.NotContains(t, f.node.takeCalls(), "RemoveSite "+site.Name)
		assert.Len(t, f.node.releasesOf(site.Name), 1)
	})
}

// whenReserved runs fn once, at the first connection to the node after the
// site was reserved.
func (f *siteFixture) whenReserved(site *models.Domain, fn func()) {
	var once sync.Once
	f.svc.WithSiteDialer(func(next staticsite.SiteDialer) staticsite.SiteDialer {
		return func(ctx context.Context, node uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			if a, err := repo.NewStaticActivationRepo(f.db).Find(ctx, site.ID); err == nil && a != nil {
				once.Do(fn)
			}
			return next(ctx, node)
		}
	})
}

// A removal without an answer may still be at work on the node: the site
// stays reserved for a while, and nobody makes the version live afterwards.
func TestDeleteReleaseTheLinkNamesFails(t *testing.T) {
	for _, tc := range []struct {
		code     codes.Code
		reserved bool
	}{{codes.Unavailable, true}, {codes.FailedPrecondition, false}} {
		f := setupSites(t)
		site, only := f.linkedOnly(t)
		f.node.set(func(n *deployNode) {
			n.onRemove = func(context.Context) error { return status.Error(tc.code, "no") }
		})
		require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, only, nil), staticsite.ErrNodeUnavailable)
		assert.Equal(t, models.StaticDeployKept, f.stored(t, only).State)
		if assert.Equal(t, tc.reserved, f.activation(t, site) != nil); tc.reserved {
			f.exec(t, `UPDATE static_activations SET running_until=NOW() WHERE domain_id=$1`, site.ID)
		}
		f.node.takeCalls()
		require.NoError(t, f.svc.FinishAbandoned(t.Context()))
		assert.Empty(t, f.node.takeCalls())
		assert.Nil(t, f.activation(t, site))
		f.node.set(func(n *deployNode) { n.onRemove = nil })
		require.NoError(t, f.svc.DeleteRelease(t.Context(), site, only, nil))
	}
}

// breakable opens the test database through a connector that can refuse.
func breakable(t *testing.T) (*sql.DB, *breakableDB) {
	t.Helper()
	connector, err := pq.NewConnector(os.Getenv("DATABASE_URL"))
	require.NoError(t, err)
	broken := &breakableDB{Connector: connector}
	db := sql.OpenDB(broken)
	db.SetMaxIdleConns(-1)
	t.Cleanup(func() { _ = db.Close() })
	return db, broken
}

// After the answer only the log tells the operator how it ended.
func TestActivateReleaseLogsWhatNobodyReads(t *testing.T) {
	t.Run("a known end", func(t *testing.T) {
		f, logs := setupSites(t), captureLogs(t)
		site, first, _ := f.kept(t)
		arrived, leave := f.holdActivate(t, false)
		f.svc.WithAnswerTime(50*time.Millisecond, 5*time.Second)
		done := f.activateAsync(t, site, first)
		<-arrived
		got := <-done
		require.NoError(t, got.err)
		require.True(t, got.out.Running)
		f.node.set(func(n *deployNode) {
			n.onActivate = func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
				return nil, nil
			}
			n.releases[site.Name] = nil
		})
		leave()
		require.Eventually(t, func() bool { a := f.activation(t, site); return a != nil && !a.Running }, 5*time.Second, 5*time.Millisecond)
		require.Eventually(t, func() bool { return bytes.Contains([]byte(logs.String()), []byte("release_missing")) }, time.Second, 5*time.Millisecond)
		assert.Contains(t, logs.String(), site.Name)
		assert.Contains(t, logs.String(), first.String())
	})
	t.Run("the customer's text stays out", func(t *testing.T) {
		f, logs := setupSites(t), captureLogs(t)
		site, first, _ := f.kept(t)
		f.svc.WithAnswerTime(50*time.Millisecond, 5*time.Second)
		f.node.set(func(n *deployNode) {
			n.onActivate = func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
				time.Sleep(200 * time.Millisecond)
				return &agentv1.ActivateSiteResponse{Error: &agentv1.SiteError{Code: "config_invalid", Message: "my-secret-option", Line: 3}}, nil
			}
		})
		got, err := f.svc.Activate(t.Context(), site, first, false, nil)
		require.NoError(t, err)
		require.True(t, got.Running)
		require.Eventually(t, func() bool { return bytes.Contains([]byte(logs.String()), []byte("config_invalid")) }, 5*time.Second, 5*time.Millisecond)
		assert.NotContains(t, logs.String(), "my-secret-option")
	})
	t.Run("an error of the panel, also before the answer", func(t *testing.T) {
		f, logs := setupSites(t), captureLogs(t)
		site, first, _ := f.served(t)
		db, broken := breakable(t)
		f.node.set(func(n *deployNode) {
			n.onActivate = func(context.Context, *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
				broken.down.Store(true)
				return nil, nil
			}
		})
		_, err := f.newService(db).Activate(t.Context(), site, first, false, nil)
		require.Error(t, err)
		require.Eventually(t, func() bool {
			return strings.Contains(logs.String(), `"static site: activation failed" domain=`+site.Name)
		}, 5*time.Second, 5*time.Millisecond)
	})
	t.Run("a panic, with its stack", func(t *testing.T) {
		f, logs := setupSites(t), captureLogs(t)
		site, first, _ := f.kept(t)
		f.svc.WithSiteDialer(func(staticsite.SiteDialer) staticsite.SiteDialer {
			return func(context.Context, uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
				panic("no such client")
			}
		})
		_, err := f.svc.Activate(t.Context(), site, first, false, nil)
		require.Error(t, err)
		assert.Contains(t, logs.String(), "no such client")
		assert.Contains(t, logs.String(), "releases_ends_test.go", "the stack names where")
	})
}

// A panic after the version went live ends the request, not the panel.
func TestActivateReleaseSurvivesALatePanic(t *testing.T) {
	f, logs := setupSites(t), captureLogs(t)
	site, first, _ := f.served(t)
	dials := 0
	f.svc.WithSiteDialer(func(next staticsite.SiteDialer) staticsite.SiteDialer {
		return func(ctx context.Context, node uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			if dials++; dials > 1 {
				panic("no second client")
			}
			return next(ctx, node)
		}
	})
	_, err := f.svc.Activate(t.Context(), site, first, false, nil)
	require.ErrorContains(t, err, "no second client")
	assert.Contains(t, logs.String(), "releases_ends_test.go")
	f.requireLive(t, site, first)
	assert.Nil(t, f.activation(t, site))
}

// Who asked is known when the panel takes the work on, whatever becomes of
// it and of the answer.
func TestReleaseChangesAreAcceptedOnce(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.served(t)
	calls := -1
	accepted := func() { calls = len(f.node.takeCalls()) }
	_, err := f.svc.Activate(t.Context(), site, first, false, accepted)
	require.NoError(t, err)
	assert.Equal(t, 0, calls, "before the node is asked")
	calls = -1
	f.node.takeCalls()
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, first, accepted), staticsite.ErrReleaseLive)
	assert.Equal(t, 0, calls)
	calls = -1
	f.finish(t, site)
	_, err = f.svc.Activate(t.Context(), site, first, false, accepted)
	require.ErrorIs(t, err, staticsite.ErrDeployRunning)
	f.exec(t, `UPDATE accounts SET status='suspended' WHERE id=$1`, f.account.ID)
	require.ErrorIs(t, f.svc.DeleteRelease(t.Context(), site, first, accepted), staticsite.ErrAccountSuspended)
	assert.Equal(t, -1, calls)
}

// A panel that stops gives its activations back, so the next one goes on
// without waiting for their time.
func TestStopGivesActivationsBack(t *testing.T) {
	t.Run("waiting for the first version", func(t *testing.T) {
		f := setupSites(t)
		site, first, second := f.kept(t)
		f.node.set(func(n *deployNode) { n.neverLoads = true })
		f.svc.WithConfirmTime(3*time.Second, 10*time.Millisecond).WithAnswerTime(50*time.Millisecond, 5*time.Second)
		got, err := f.svc.Activate(t.Context(), site, first, false, nil)
		require.NoError(t, err)
		require.True(t, got.Running)
		f.waitStatic(t, site)
		start := time.Now()
		require.NoError(t, f.svc.Stop(t.Context()))
		assert.Less(t, time.Since(start), 2*time.Second)
		require.True(t, f.activation(t, site).Running, "not a failure")
		_, err = f.svc.Activate(t.Context(), site, second, false, nil)
		require.Error(t, err, "a stopped panel starts nothing")

		f.node.set(func(n *deployNode) { n.neverLoads = false })
		require.NoError(t, f.newService(f.db).FinishAbandoned(t.Context()))
		f.requireLive(t, site, first)
		assert.Nil(t, f.activation(t, site))
	})
	t.Run("in the call to the node", func(t *testing.T) {
		f := setupSites(t)
		site, first, second := f.served(t)
		arrived := make(chan struct{})
		f.node.set(func(n *deployNode) {
			n.onActivate = func(ctx context.Context, _ *agentv1.ActivateSiteRequest) (*agentv1.ActivateSiteResponse, error) {
				close(arrived)
				select {
				case <-ctx.Done():
				case <-time.After(3 * time.Second):
				}
				return nil, status.Error(codes.Canceled, "the links are as before")
			}
		})
		done := f.activateAsync(t, site, first)
		<-arrived
		require.NoError(t, f.svc.Stop(t.Context()))
		require.Error(t, (<-done).err)
		dep := f.finish(t, site)
		next := f.newService(f.db)
		require.NoError(t, next.FinishAbandoned(t.Context()))
		assert.Nil(t, f.activation(t, site))
		assert.Equal(t, second, *f.site(t, site.ID).ActiveRelease)
		f.svc = next
		f.start(t)
		f.waitState(t, dep.ID, models.StaticDeployActive)
	})
	t.Run("no longer than asked", func(t *testing.T) {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		arrived, leave := f.holdActivate(t, false)
		f.svc.WithSiteDialer(func(next staticsite.SiteDialer) staticsite.SiteDialer {
			return func(_ context.Context, node uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
				client, closeClient, err := next(context.Background(), node)
				return deaf{client}, closeClient, err
			}
		})
		done := f.activateAsync(t, site, first)
		<-arrived
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		require.ErrorIs(t, f.svc.Stop(ctx), context.DeadlineExceeded)
		leave()
		<-done
	})
}

// deaf is a client that does not hear that its caller gave up.
type deaf struct{ agentv1.SiteServiceClient }

func (d deaf) Activate(ctx context.Context, req *agentv1.ActivateSiteRequest, opts ...grpc.CallOption) (*agentv1.ActivateSiteResponse, error) {
	return d.SiteServiceClient.Activate(context.WithoutCancel(ctx), req, opts...)
}

// A suspended account's activation waits for the account, as its unfinished
// switches and deploys do.
func TestActivateReleaseLeftByADeadPanelOfASuspendedAccount(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	gone, left, _ := f.kept(t)
	f.die(t, site, first)
	f.die(t, gone, left)
	require.NoError(t, repo.NewDomainRepo(f.db).Delete(t.Context(), gone.ID))
	f.exec(t, `UPDATE accounts SET status='suspended' WHERE id=$1`, f.account.ID)
	require.NoError(t, f.svc.FinishAbandoned(t.Context()))
	assert.Empty(t, f.node.takeCalls())
	require.NotNil(t, f.activation(t, site))
	assert.True(t, f.activation(t, site).Running)
	assert.Nil(t, f.activation(t, gone), "a removed domain waits for nothing")
	// Suspended only after it was listed.
	require.NoError(t, f.svc.FinishActivations(t.Context(), []models.StaticActivation{*f.activation(t, site)}))
	assert.Empty(t, f.node.takeCalls())
	assert.True(t, f.activation(t, site).Running)
	f.exec(t, `UPDATE accounts SET status='active' WHERE id=$1`, f.account.ID)
	require.NoError(t, f.svc.FinishAbandoned(t.Context()))
	f.requireLive(t, site, first)
}

func TestActivateReleaseLeftByADeadPanelWhileTheNodeIsAway(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.served(t)
	f.die(t, site, first)
	f.node.set(func(n *deployNode) {
		n.makeLive(site.Name, first.String())
		n.listErr = status.Error(codes.Unavailable, "down")
	})
	require.ErrorIs(t, f.svc.FinishAbandoned(t.Context()), staticsite.ErrNodeUnavailable)
	assert.Nil(t, f.activation(t, site), "deploys of the site do not wait for the node")
	assert.Equal(t, second, *f.site(t, site.ID).ActiveRelease)
	_, err := f.svc.Releases(t.Context(), site)
	require.ErrorIs(t, err, staticsite.ErrNodeUnavailable)
	f.node.set(func(n *deployNode) { n.listErr = nil })
	assert.True(t, f.listed(t, site, first).Live)
	f.requireLive(t, site, first)
}

// The last look at the versions has one limit, whatever holds it up.
func TestActivateReleaseAnswersInTime(t *testing.T) {
	f := setupSites(t)
	site, first, _ := f.kept(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(20*time.Second, 10*time.Millisecond).WithAnswerTime(time.Second, 5*time.Second).WithLookTime(300 * time.Millisecond)
	start := time.Now()
	done := f.activateAsync(t, site, first)
	f.waitStatic(t, site)
	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = repo.NewStaticSiteRepo(tx).FindForUpdate(t.Context(), site.ID)
	require.NoError(t, err)
	select {
	case got := <-done:
		require.NoError(t, got.err)
		assert.True(t, got.out.Running)
		assert.Equal(t, first.String(), got.out.ID)
		assert.Less(t, time.Since(start), 3*time.Second)
	case <-time.After(5 * time.Second):
		assert.Fail(t, "no answer while the site's row is locked")
		_ = tx.Rollback()
		<-done
	}
}

// The node deleted the version and the panel could not write it down. The
// customer may ask again, and the next reading sets the deploy right.
func TestDeleteReleaseWithoutTheDatabase(t *testing.T) {
	f := setupSites(t)
	f.node.set(func(n *deployNode) { n.keep = 9 })
	site := f.addSite(t)
	first := f.finish(t, site)
	_, stop := f.start(t)
	f.waitState(t, first.ID, models.StaticDeployActive)
	second := f.finish(t, site)
	f.waitState(t, second.ID, models.StaticDeployActive)
	stop()
	db, broken := breakable(t)
	f.node.set(func(n *deployNode) { n.onDelete = func() error { broken.down.Store(true); return nil } })
	err := f.newService(db).DeleteRelease(t.Context(), site, first.ID, nil)
	require.Error(t, err)
	require.NotErrorIs(t, err, staticsite.ErrNodeUnavailable)
	assert.Equal(t, models.StaticDeployKept, f.stored(t, first.ID).State)
	_, err = f.svc.Releases(t.Context(), site)
	require.NoError(t, err)
	assert.Equal(t, models.StaticDeployRemoved, f.stored(t, first.ID).State)
	require.NoError(t, f.svc.DeleteRelease(t.Context(), site, first.ID, nil))
}

// A terminated account takes the site with it, wherever an activation is.
func TestActivateReleaseOfATerminatedAccount(t *testing.T) {
	terminate := func(t *testing.T, f *siteFixture) {
		t.Helper()
		require.NoError(t, service.NewAccountService(f.db, nil, nil).TerminateAccount(t.Context(), f.account.ID))
	}
	for _, served := range []bool{true, false} {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		if served {
			site, first, _ = f.served(t)
		}
		arrived, leave := f.holdActivate(t, true)
		done := f.activateAsync(t, site, first)
		<-arrived
		f.node.takeCalls()
		terminate(t, f)
		leave()
		require.ErrorIs(t, (<-done).err, staticsite.ErrDomainGone)
		assert.Empty(t, f.node.takeCalls())
	}
	f := setupSites(t)
	site, first, _ := f.kept(t)
	f.node.set(func(n *deployNode) { n.neverLoads = true })
	f.svc.WithConfirmTime(10*time.Second, 10*time.Millisecond)
	done := f.activateAsync(t, site, first)
	f.waitStatic(t, site)
	terminate(t, f)
	require.ErrorIs(t, (<-done).err, staticsite.ErrDomainGone)
	require.NoError(t, f.svc.FinishAbandoned(t.Context()))
}

// An account that moves to another node during an activation is asked about
// where it is now.
func TestActivateReleaseBesideANodeMove(t *testing.T) {
	f := setupSites(t)
	site, first, second := f.served(t)
	target := newDeployNode()
	dialTarget := target.serve(t)
	node := &models.Node{
		Name: "sr-target-" + uuid.NewString()[:8], Hostname: "sr-target.test", IPAddress: "127.0.0.1", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusActive, MaxAccounts: 100, AgentURL: "bufnet", AgentToken: "test",
	}
	require.NoError(t, repo.NewNodeRepo(f.db).Create(t.Context(), node))
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		_, err := f.db.ExecContext(ctx, `UPDATE accounts SET node_id=$2 WHERE id=$1`, f.account.ID, *f.account.NodeID)
		_, derr := f.db.ExecContext(ctx, `DELETE FROM nodes WHERE id=$1`, node.ID)
		assert.NoError(t, errors.Join(err, derr))
	})
	f.svc.WithSiteDialer(func(next staticsite.SiteDialer) staticsite.SiteDialer {
		return func(ctx context.Context, id uuid.UUID) (agentv1.SiteServiceClient, func() error, error) {
			if id != node.ID {
				return next(ctx, id)
			}
			conn, err := dialTarget()
			if err != nil {
				return nil, nil, err
			}
			return agentv1.NewSiteServiceClient(conn), conn.Close, nil
		}
	})
	arrived, leave := f.holdActivate(t, false)
	done := f.activateAsync(t, site, first)
	<-arrived
	// The files were copied before the old node switched.
	target.set(func(n *deployNode) {
		n.releases[site.Name] = []string{first.String(), second.String()}
		n.makeLive(site.Name, second.String())
	})
	require.NoError(t, repo.NewAccountRepo(f.db).MoveSuspendedAccount(t.Context(), f.account.ID, node.ID))
	f.exec(t, `UPDATE accounts SET status='active' WHERE id=$1`, f.account.ID)
	leave()
	got := <-done
	require.NoError(t, got.err)
	assert.Equal(t, second.String(), got.out.ID, "what the node of the account serves")
	assert.True(t, got.out.Live)
	f.requireLive(t, site, second)
}

// Activations of a first version push like deploys do: what changes
// meanwhile outlasts the push, and a panel that went away told nobody for
// sure.
func TestActivateReleasePushesLikeADeploy(t *testing.T) {
	t.Run("a new mode meanwhile", func(t *testing.T) {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
		arrived, leave := f.holdPush(t, site)
		done := f.activateAsync(t, site, first)
		requireArrived(t, arrived)
		_, err := f.newService(f.db).Enable(t.Context(), f.domain(t, site.ID), models.StaticSPAModeOn)
		require.NoError(t, err)
		require.Eventually(t, func() bool { return f.pushedMode(parked) == models.StaticSPAModeOn }, 5*time.Second, 5*time.Millisecond)
		leave()
		require.NoError(t, (<-done).err)
		assert.Equal(t, models.StaticSPAModeOn, f.pushedMode(site))
		assert.Equal(t, models.StaticSPAModeOn, f.pushedMode(parked))
		f.requireLive(t, site, first)
	})
	t.Run("a panel that stops during the push", func(t *testing.T) {
		f := setupSites(t)
		site, first, _ := f.kept(t)
		parked := f.addDomain(t, models.DomainTypeParked, site.DocumentRoot, &site.ID)
		arrived, leave := f.holdPush(t, site)
		done := f.activateAsync(t, site, first)
		requireArrived(t, arrived)
		stopped := make(chan error, 1)
		go func() { stopped <- f.svc.Stop(context.WithoutCancel(t.Context())) }()
		time.Sleep(50 * time.Millisecond)
		leave()
		require.NoError(t, <-stopped)
		require.Error(t, (<-done).err)
		f.takeNotices()
		require.NoError(t, f.newService(f.db).FinishAbandoned(t.Context()))
		f.requireLive(t, site, first)
		assert.Equal(t, []string{site.Name, parked.Name}, f.takeNotices())
	})
	t.Run("going on with an unfinished switch", func(t *testing.T) {
		f := setupSites(t)
		site := f.addSite(t)
		release := f.abandon(t, site, "1 minute")
		f.node.set(func(n *deployNode) { n.neverLoads = true })
		f.svc.WithConfirmTime(50*time.Millisecond, 10*time.Millisecond)
		_, err := f.svc.Activate(t.Context(), site, release, false, nil)
		require.ErrorIs(t, err, staticsite.ErrVhostNotConfirmed)
		f.requireTakenBack(t, site)
	})
}
