package repo_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// site adds a domain with static hosting turned on.
func (f *staticFixture) site(t *testing.T) uuid.UUID {
	t.Helper()
	d := f.domain(t, models.DomainTypeAddon, "public_html")
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{DomainID: d.ID, SPAMode: "auto"}))
	return d.ID
}

// expire lets the time of the site's activation pass.
func (f *staticFixture) expire(t *testing.T, domainID uuid.UUID) {
	t.Helper()
	_, err := f.db.ExecContext(t.Context(),
		`UPDATE static_activations SET running_until=NOW() - INTERVAL '1 second' WHERE domain_id=$1`, domainID)
	require.NoError(t, err)
}

func TestStaticActivationOneAtATime(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	activations := repo.NewStaticActivationRepo(f.db)
	site, first, second := f.site(t), uuid.New(), uuid.New()
	found, err := activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.Nil(t, found)

	release := uuid.New()
	require.NoError(t, activations.Start(t.Context(), site, release, first, time.Minute))
	require.ErrorIs(t, activations.Start(t.Context(), site, uuid.New(), second, time.Minute), repo.ErrStaticActivationRunning)
	found, err = activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.Equal(t, release, found.Release)
	require.Equal(t, first, found.Holder)
	require.True(t, found.Running)

	// Only its holder may go on with it or end it.
	require.ErrorIs(t, activations.Extend(t.Context(), site, second, time.Minute), repo.ErrStaticActivationLost)
	require.ErrorIs(t, activations.Finish(t.Context(), site, second), repo.ErrStaticActivationLost)
	require.ErrorIs(t, activations.Fail(t.Context(), site, second, repo.StaticDeployFailure{Code: "x"}), repo.ErrStaticActivationLost)
	require.NoError(t, activations.Extend(t.Context(), site, first, time.Minute))

	require.NoError(t, activations.Fail(t.Context(), site, first, repo.StaticDeployFailure{Code: "config_invalid", Message: "Line 3.", Line: 3}))
	found, err = activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.False(t, found.Running)
	require.Equal(t, "config_invalid", found.ErrorCode)
	require.Equal(t, "Line 3.", found.ErrorMessage)
	require.Equal(t, 3, found.ErrorLine)
	require.ErrorIs(t, activations.Extend(t.Context(), site, first, time.Minute), repo.ErrStaticActivationLost)

	// A new one replaces what failed, its error included.
	require.NoError(t, activations.Start(t.Context(), site, release, second, time.Minute))
	found, err = activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.True(t, found.Running)
	require.Empty(t, found.ErrorCode)
	require.Empty(t, found.ErrorMessage)
	require.Zero(t, found.ErrorLine)
	require.NoError(t, activations.Finish(t.Context(), site, second))
	found, err = activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.Nil(t, found)
}

// Once its time passed an activation is over for its holder, and one other
// may take it up.
func TestStaticActivationPassed(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	activations := repo.NewStaticActivationRepo(f.db)
	site, holder, next := f.site(t), uuid.New(), uuid.New()
	lost := func() []uuid.UUID {
		t.Helper()
		all, err := activations.ListLost(t.Context())
		require.NoError(t, err)
		var own []uuid.UUID
		for _, a := range all {
			if a.DomainID == site {
				own = append(own, a.Holder)
			}
		}
		return own
	}
	require.NoError(t, activations.Start(t.Context(), site, uuid.New(), holder, time.Minute))
	require.ErrorIs(t, activations.TakeOver(t.Context(), site, holder, next, time.Minute), repo.ErrStaticActivationLost, "still at work")
	require.Empty(t, lost())
	f.expire(t, site)
	require.Equal(t, []uuid.UUID{holder}, lost())
	require.ErrorIs(t, activations.Extend(t.Context(), site, holder, time.Minute), repo.ErrStaticActivationLost)
	require.ErrorIs(t, activations.Finish(t.Context(), site, holder), repo.ErrStaticActivationLost)
	require.ErrorIs(t, activations.Fail(t.Context(), site, holder, repo.StaticDeployFailure{Code: "x"}), repo.ErrStaticActivationLost)

	require.NoError(t, activations.TakeOver(t.Context(), site, holder, next, time.Minute))
	require.ErrorIs(t, activations.TakeOver(t.Context(), site, holder, uuid.New(), time.Minute), repo.ErrStaticActivationLost, "another panel was first")
	require.Empty(t, lost())
	require.NoError(t, activations.Extend(t.Context(), site, next, time.Minute))

	// Dropping one names its holder, so that a newer one stays.
	require.NoError(t, activations.Drop(t.Context(), site, holder))
	found, err := activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.NotNil(t, found)
	require.NoError(t, activations.Drop(t.Context(), site, next))
	found, err = activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.Nil(t, found)

	// Turning the site off ends it.
	require.NoError(t, activations.Start(t.Context(), site, uuid.New(), holder, time.Minute))
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Delete(t.Context(), site))
	require.ErrorIs(t, activations.Extend(t.Context(), site, holder, time.Minute), repo.ErrStaticActivationLost)
}

// A deploy waits for an activation of its site, and no longer than the
// activation's time.
func TestStaticDeployClaimWaitsForAnActivation(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	deploys, activations := repo.NewStaticDeployRepo(f.db), repo.NewStaticActivationRepo(f.db)
	site, holder := f.site(t), uuid.New()
	busy := func() bool {
		t.Helper()
		b, err := deploys.SiteBusy(t.Context(), site)
		require.NoError(t, err)
		return b
	}
	f.deploy(t, site)
	require.False(t, busy(), "a ticket is not at work on the site")
	require.NoError(t, activations.Start(t.Context(), site, uuid.New(), holder, time.Minute))
	dep := f.applying(t, site)
	require.True(t, busy())
	require.Empty(t, claimStatic(t, deploys, "runner-a", site))
	f.expire(t, site)
	require.Equal(t, []uuid.UUID{dep.ID}, claimedIDs(claimStatic(t, deploys, "runner-a", site)))

	// A runner that still holds a deploy that failed may be at work on the
	// node, as when the site was turned off and on again.
	require.NoError(t, deploys.FailApplying(t.Context(), dep.ID, "runner-a", repo.StaticDeployFailure{Code: "site_removed"}))
	require.True(t, busy())
	require.NoError(t, deploys.ReleaseLease(t.Context(), dep.ID, "runner-a"))
	require.False(t, busy())

	// One that failed keeps nobody waiting.
	require.NoError(t, activations.Start(t.Context(), site, uuid.New(), holder, time.Minute))
	require.NoError(t, activations.Fail(t.Context(), site, holder, repo.StaticDeployFailure{Code: "x"}))
	dep = f.applying(t, site)
	require.Equal(t, []uuid.UUID{dep.ID}, claimedIDs(claimStatic(t, deploys, "runner-a", site)))
}

// An unfinished switch belongs to its activation while that is unfinished.
func TestStaticSiteAbandonedLeavesActivations(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	sites, activations := repo.NewStaticSiteRepo(f.db), repo.NewStaticActivationRepo(f.db)
	id, root, release, holder := f.site(t), "public_html", uuid.New(), uuid.New()
	s := &models.StaticSite{DomainID: id, SPAMode: "auto", PreviousDocumentRoot: &root, ActiveRelease: &release}
	require.NoError(t, sites.Upsert(t.Context(), s))
	still := func() bool {
		t.Helper()
		ok, err := sites.StillAbandoned(t.Context(), *s)
		require.NoError(t, err)
		return ok
	}
	require.True(t, still())
	require.NoError(t, activations.Start(t.Context(), id, release, holder, time.Minute))
	require.False(t, still())
	f.expire(t, id)
	require.False(t, still(), "whoever takes it over finishes the switch")
	require.NoError(t, activations.TakeOver(t.Context(), id, holder, holder, time.Minute))
	require.NoError(t, activations.Fail(t.Context(), id, holder, repo.StaticDeployFailure{Code: "x"}))
	require.True(t, still())
}

// The mark outlasts the site: the node may still hold it after a turning
// off whose push was lost.
func TestStaticSiteAccountMark(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	sites := repo.NewStaticSiteRepo(f.db)
	has := func() bool {
		t.Helper()
		ok, err := sites.AccountHasAny(t.Context(), f.accountID)
		require.NoError(t, err)
		return ok
	}
	require.False(t, has())
	id := f.site(t)
	require.True(t, has())
	require.NoError(t, sites.Delete(t.Context(), id))
	require.False(t, has(), "never switched")
	require.NoError(t, sites.MarkAccount(t.Context(), f.accountID))
	require.True(t, has())
}

// A deleted version keeps its deploy; one that failed keeps its error.
func TestStaticDeployMarkDeleted(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	deploys := repo.NewStaticDeployRepo(f.db)
	site, other := f.site(t), f.site(t)
	for state, want := range map[string]string{
		models.StaticDeployKept: models.StaticDeployRemoved, models.StaticDeployActive: models.StaticDeployRemoved,
		models.StaticDeployFailed: models.StaticDeployFailed, models.StaticDeployApplying: models.StaticDeployApplying,
	} {
		dep := f.applying(t, site)
		_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state=$2 WHERE id=$1`, dep.ID, state)
		require.NoError(t, err)
		require.NoError(t, deploys.MarkDeleted(t.Context(), other, dep.ID))
		got, err := deploys.FindByID(t.Context(), dep.ID)
		require.NoError(t, err)
		require.Equal(t, state, got.State, "a deploy of another site")
		require.NoError(t, deploys.MarkDeleted(t.Context(), site, dep.ID))
		got, err = deploys.FindByID(t.Context(), dep.ID)
		require.NoError(t, err)
		require.Equal(t, want, got.State)
	}
}

// A panel that stops leaves its activation to the next one at once.
func TestStaticActivationGiveBack(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	activations := repo.NewStaticActivationRepo(f.db)
	site, holder := f.site(t), uuid.New()
	require.NoError(t, activations.Start(t.Context(), site, uuid.New(), holder, time.Minute))
	require.NoError(t, activations.GiveBack(t.Context(), site, uuid.New()))
	require.NoError(t, activations.Held(t.Context(), site, holder), "another holder changes nothing")
	require.NoError(t, activations.GiveBack(t.Context(), site, holder))
	require.ErrorIs(t, activations.Held(t.Context(), site, holder), repo.ErrStaticActivationLost)
	require.NoError(t, activations.TakeOver(t.Context(), site, holder, uuid.New(), time.Minute))
	require.NoError(t, activations.GiveBack(t.Context(), uuid.New(), holder), "none is no error")
}

// A removal holds the site like an activation, and a later activation is
// not taken for one.
func TestStaticActivationRemoval(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	activations := repo.NewStaticActivationRepo(f.db)
	site, holder := f.site(t), uuid.New()
	require.NoError(t, activations.StartRemoval(t.Context(), site, uuid.New(), holder, time.Minute))
	require.ErrorIs(t, activations.Start(t.Context(), site, uuid.New(), uuid.New(), time.Minute), repo.ErrStaticActivationRunning)
	found, err := activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.True(t, found.Running)
	require.True(t, found.Removing)
	f.expire(t, site)
	require.NoError(t, activations.Start(t.Context(), site, uuid.New(), holder, time.Minute))
	found, err = activations.Find(t.Context(), site)
	require.NoError(t, err)
	require.False(t, found.Removing)
}

// The lost activation of a suspended account waits for the account, unless
// its domain is gone.
func TestStaticActivationLostOfASuspendedAccount(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	activations := repo.NewStaticActivationRepo(f.db)
	site, gone := f.site(t), f.site(t)
	for _, id := range []uuid.UUID{site, gone} {
		require.NoError(t, activations.Start(t.Context(), id, uuid.New(), uuid.New(), time.Minute))
		f.expire(t, id)
	}
	lost := func() []uuid.UUID {
		t.Helper()
		all, err := activations.ListLost(t.Context())
		require.NoError(t, err)
		var own []uuid.UUID
		for _, a := range all {
			if a.DomainID == site || a.DomainID == gone {
				own = append(own, a.DomainID)
			}
		}
		return own
	}
	require.ElementsMatch(t, []uuid.UUID{site, gone}, lost())
	_, err := f.db.ExecContext(t.Context(), `UPDATE accounts SET billing_hold=true WHERE id=(SELECT account_id FROM domains WHERE id=$1)`, site)
	require.NoError(t, err)
	require.Empty(t, lost(), "billing hold")
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET status='deleted' WHERE id=(SELECT account_id FROM domains WHERE id=$1)`, site)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{site, gone}, lost(), "a deleted account does not wait for its hold to end")
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET status='suspended' WHERE id=(SELECT account_id FROM domains WHERE id=$1)`, site)
	require.NoError(t, err)
	require.Empty(t, lost())
	_, err = f.db.ExecContext(t.Context(), `UPDATE domains SET status='deleted' WHERE id=$1`, gone)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{gone}, lost())
}
