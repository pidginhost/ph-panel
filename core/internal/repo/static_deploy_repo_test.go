package repo_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// claimStatic takes deploys until none is left and returns those of
// domains. ClaimNext serves the whole panel, so a deploy left by another
// test is released rather than asserted on.
func claimStatic(t *testing.T, r *repo.StaticDeployRepo, claimant string, domains ...uuid.UUID) []models.StaticDeploy {
	t.Helper()
	mine := map[uuid.UUID]bool{}
	for _, id := range domains {
		mine[id] = true
	}
	var got, foreign []models.StaticDeploy
	// Give back what is not ours even when the test stops early, so no
	// deploy of another test stays held.
	defer func() {
		for _, d := range foreign {
			_ = r.ReleaseLease(context.WithoutCancel(t.Context()), d.ID, claimant)
		}
	}()
	for range 100 {
		d, err := r.ClaimNext(t.Context(), claimant)
		require.NoError(t, err)
		if d == nil {
			break
		}
		if mine[d.DomainID] {
			got = append(got, *d)
		} else {
			foreign = append(foreign, *d)
		}
	}
	return got
}

func claimedIDs(deploys []models.StaticDeploy) []uuid.UUID {
	ids := make([]uuid.UUID, 0, len(deploys))
	for _, d := range deploys {
		ids = append(ids, d.ID)
	}
	return ids
}

func TestStaticDeployInsertRoundTrips(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()

	sum := sha256.Sum256([]byte("round trip ticket"))
	token := uuid.New()
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	d := &models.StaticDeploy{
		DomainID:        site.ID,
		AccountID:       f.accountID,
		TicketHash:      sum[:],
		TicketExpiresAt: expires,
		StatusExpiresAt: expires.Add(23 * time.Hour),
		Note:            "first version",
		Source:          models.StaticDeploySourceAPIToken,
		APITokenID:      &token,
	}
	require.NoError(t, deploys.Insert(ctx, d))
	require.NotEqual(t, uuid.Nil, d.ID)
	require.Equal(t, models.StaticDeployPending, d.State)

	got, err := deploys.FindByID(ctx, d.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, site.ID, got.DomainID)
	require.Equal(t, f.accountID, got.AccountID)
	require.Equal(t, models.StaticDeployPending, got.State)
	require.Equal(t, sum[:], []byte(got.TicketHash))
	require.True(t, got.TicketExpiresAt.Equal(expires))
	require.True(t, got.StatusExpiresAt.Equal(expires.Add(23*time.Hour)))
	require.Equal(t, "first version", got.Note)
	require.Equal(t, models.StaticDeploySourceAPIToken, got.Source)
	require.Equal(t, token, *got.APITokenID)
	require.Nil(t, got.CreatedBy)
	require.NotNil(t, got.Notices, "no notices is an empty list, not null")
	require.Empty(t, got.Notices)
	require.Nil(t, got.FinishSeq)
	require.Nil(t, got.ClaimedAt)

	missing, err := deploys.FindByID(ctx, uuid.New())
	require.NoError(t, err)
	require.Nil(t, missing)
}

func TestStaticDeployListsByDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	other := f.domain(t, models.DomainTypeAddon, "sites/other")
	deploys := repo.NewStaticDeployRepo(f.db)

	pending := f.deploy(t, site.ID)
	applying := f.applying(t, site.ID)
	failed := f.deploy(t, site.ID)
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='failed' WHERE id=$1`, failed.ID)
	require.NoError(t, err)
	f.deploy(t, other.ID)

	all, err := deploys.ListByDomain(t.Context(), site.ID)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{failed.ID, applying.ID, pending.ID}, claimedIDs(all), "newest first")

	running, err := deploys.ListRunning(t.Context(), site.ID)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{pending.ID, applying.ID}, claimedIDs(running))
}

// Two requests for one deploy never write its archive at once: the second
// is told the upload is busy rather than waiting, and what the first
// changed is stored only when it succeeds.
func TestStaticDeployWithUploadFromTwoConnections(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	d := f.deploy(t, site.ID)
	first := repo.NewStaticDeployRepo(f.db)
	second := repo.NewStaticDeployRepo(openCpanelTestDB(t))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	require.NoError(t, first.WithUpload(ctx, d.ID, func(current *models.StaticDeploy) error {
		err := second.WithUpload(ctx, d.ID, func(*models.StaticDeploy) error {
			t.Error("a second upload must not run while the first holds the deploy")
			return nil
		})
		require.ErrorIs(t, err, repo.ErrUploadBusy)
		current.State = models.StaticDeployUploading
		current.StagingID = "slot-1"
		current.TotalBytes = 100
		current.ReceivedBytes = 40
		return nil
	}))
	stored, err := first.FindByID(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployUploading, stored.State)
	require.Equal(t, "slot-1", stored.StagingID)
	require.Equal(t, int64(100), stored.TotalBytes)
	require.Equal(t, int64(40), stored.ReceivedBytes)

	failure := errors.New("node refused the slice")
	require.ErrorIs(t, second.WithUpload(ctx, d.ID, func(current *models.StaticDeploy) error {
		require.Equal(t, int64(40), current.ReceivedBytes, "the second request reads what the first stored")
		current.ReceivedBytes = 80
		return failure
	}), failure)
	stored, err = first.FindByID(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, int64(40), stored.ReceivedBytes)

	require.ErrorIs(t, first.WithUpload(ctx, uuid.New(), func(*models.StaticDeploy) error {
		t.Error("an unknown deploy has nothing to upload to")
		return nil
	}), repo.ErrStaticDeployNotFound)
}

// Only an applying deploy whose retry is due is handed out, only the first
// finished one of its domain, and never one of an account that is not
// active.
func TestStaticDeployClaimNextPicksTheDueHeadOfEachSite(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	suspended := newStaticFixture(t, models.StatusSuspended)
	first := f.domain(t, models.DomainTypeAddon, "sites/first")
	second := f.domain(t, models.DomainTypeAddon, "sites/second")
	waiting := f.domain(t, models.DomainTypeAddon, "sites/waiting")
	frozen := suspended.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)

	f.deploy(t, first.ID) // still uploading: not the runner's
	head := f.applying(t, first.ID)
	f.applying(t, first.ID) // finished later: waits for head
	other := f.applying(t, second.ID)
	notDue := f.applying(t, waiting.ID)
	f.applying(t, waiting.ID) // behind a deploy that waits for its retry
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET next_attempt_at = NOW() + interval '1 minute' WHERE id=$1`, notDue.ID)
	require.NoError(t, err)
	suspended.applying(t, frozen.ID)

	got := claimStatic(t, deploys, "runner-a", first.ID, second.ID, waiting.ID, frozen.ID)
	require.Equal(t, []uuid.UUID{head.ID, other.ID}, claimedIDs(got), "in the order of finish")
	require.Equal(t, "runner-a", got[0].ClaimedBy)
	require.NotNil(t, got[0].ClaimedAt)
	require.Equal(t, models.StaticDeployApplying, got[0].State)

	_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys SET next_attempt_at = NOW() - interval '1 second' WHERE id=$1`, notDue.ID)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{notDue.ID}, claimedIDs(claimStatic(t, deploys, "runner-a", waiting.ID)))
}

// A runner that died leaves its lease; once repo.StaticDeployLease has
// passed the deploy is handed out again, and not before.
func TestStaticDeployClaimNextTakesOverAPassedLease(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	d := f.applying(t, site.ID)

	require.Len(t, claimStatic(t, deploys, "runner-a", site.ID), 1)
	require.Empty(t, claimStatic(t, deploys, "runner-b", site.ID), "a live lease is not taken over")

	age := func(by time.Duration) {
		t.Helper()
		_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET claimed_at = NOW() - make_interval(secs => $2) WHERE id=$1`,
			d.ID, (repo.StaticDeployLease + by).Seconds())
		require.NoError(t, err)
	}
	age(-10 * time.Second)
	require.Empty(t, claimStatic(t, deploys, "runner-b", site.ID), "a lease about to pass is not taken over")
	age(time.Second)
	got := claimStatic(t, deploys, "runner-b", site.ID)
	require.Equal(t, []uuid.UUID{d.ID}, claimedIDs(got))
	require.Equal(t, "runner-b", got[0].ClaimedBy)
	require.ErrorIs(t, deploys.RefreshLease(t.Context(), d.ID, "runner-a"), repo.ErrStaticDeployLeaseLost)
	require.NoError(t, deploys.RefreshLease(t.Context(), d.ID, "runner-b"))
}

// A site stays with the runner that holds a lease on any of its deploys,
// even after that deploy left applying, until the runner lets go.
func TestStaticDeployClaimNextWaitsForTheSiteHolder(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	head := f.applying(t, site.ID)
	next := f.applying(t, site.ID)

	require.Equal(t, []uuid.UUID{head.ID}, claimedIDs(claimStatic(t, deploys, "runner-a", site.ID)))
	// The site is turned off while runner-a still works on head.
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='failed', error_code='site_removed' WHERE id=$1`, head.ID)
	require.NoError(t, err)
	require.ErrorIs(t, deploys.RefreshLease(t.Context(), head.ID, "runner-a"), repo.ErrStaticDeployLeaseLost,
		"the holder learns that its deploy left applying")
	require.Empty(t, claimStatic(t, deploys, "runner-b", site.ID), "runner-a still holds the site")

	require.NoError(t, deploys.ReleaseLease(t.Context(), head.ID, "runner-a"))
	require.Equal(t, []uuid.UUID{next.ID}, claimedIDs(claimStatic(t, deploys, "runner-b", site.ID)))
	stored, err := deploys.FindByID(t.Context(), head.ID)
	require.NoError(t, err)
	require.Empty(t, stored.ClaimedBy)
	require.Nil(t, stored.ClaimedAt)
}

// What a second connection sees while a first one claims, under read
// committed: an uncommitted claim hides the whole site, and so does a
// committed one; the next deploy is handed out only after the first is
// done and its lease released, both committed.
func TestStaticDeployClaimNextFromTwoConnections(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	other := repo.NewStaticDeployRepo(openCpanelTestDB(t))
	head := f.applying(t, site.ID)
	next := f.applying(t, site.ID)
	ctx := t.Context()

	tx, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	inTx := repo.NewStaticDeployRepo(tx)
	var claimed *models.StaticDeploy
	var foreign []uuid.UUID
	for range 100 {
		claimed, err = inTx.ClaimNext(ctx, "runner-a")
		require.NoError(t, err)
		if claimed == nil || claimed.DomainID == site.ID {
			break
		}
		foreign = append(foreign, claimed.ID)
	}
	// Deploys of other tests go back before the claim commits.
	for _, id := range foreign {
		require.NoError(t, inTx.ReleaseLease(ctx, id, "runner-a"))
	}
	require.NotNil(t, claimed)
	require.Equal(t, head.ID, claimed.ID)
	require.Empty(t, claimStatic(t, other, "runner-b", site.ID), "an uncommitted claim hides the site")
	require.NoError(t, tx.Commit())
	require.Empty(t, claimStatic(t, other, "runner-b", site.ID), "a committed claim hides the site")

	// runner-a finishes head in one transaction; until it commits, the
	// other connection still sees head applying and next behind it.
	tx, err = f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.ExecContext(ctx, `UPDATE static_deploys SET state='active' WHERE id=$1`, head.ID)
	require.NoError(t, err)
	require.NoError(t, repo.NewStaticDeployRepo(tx).ReleaseLease(ctx, head.ID, "runner-a"))
	require.Empty(t, claimStatic(t, other, "runner-b", site.ID))
	require.NoError(t, tx.Commit())
	require.Equal(t, []uuid.UUID{next.ID}, claimedIDs(claimStatic(t, other, "runner-b", site.ID)))
}

// Many runners on separate connections claim at once. At no moment do two of
// them hold the same site, and each site's deploys run in finish order.
func TestStaticDeployConcurrentRunnersNeverShareASite(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	const sites, perSite, runners = 3, 4, 6
	order := map[uuid.UUID][]uuid.UUID{}
	for range sites {
		site := f.domain(t, models.DomainTypeAddon, "sites/"+uuid.NewString()[:8])
		for range perSite {
			order[site.ID] = append(order[site.ID], f.applying(t, site.ID).ID)
		}
	}

	var (
		mu       sync.Mutex
		holder   = map[uuid.UUID]string{}
		ran      = map[uuid.UUID][]uuid.UUID{}
		done     atomic.Int32
		failures []string
	)
	fail := func(msg string) {
		mu.Lock()
		failures = append(failures, msg)
		mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range runners {
		db := openCpanelTestDB(t)
		deploys := repo.NewStaticDeployRepo(db)
		name := "runner-" + string(rune('a'+i))
		wg.Go(func() {
			for done.Load() < sites*perSite && ctx.Err() == nil {
				d, err := deploys.ClaimNext(ctx, name)
				if err != nil {
					fail("claim: " + err.Error())
					return
				}
				if d == nil {
					time.Sleep(time.Millisecond)
					continue
				}
				if _, ours := order[d.DomainID]; !ours {
					_ = deploys.ReleaseLease(ctx, d.ID, name)
					continue
				}
				mu.Lock()
				if other, held := holder[d.DomainID]; held {
					failures = append(failures, name+" claimed a site "+other+" holds")
				}
				holder[d.DomainID] = name
				ran[d.DomainID] = append(ran[d.DomainID], d.ID)
				mu.Unlock()

				time.Sleep(2 * time.Millisecond)

				// Let go in memory before the database does, so a claim the
				// database allows is never mistaken for an overlap.
				mu.Lock()
				delete(holder, d.DomainID)
				mu.Unlock()
				if _, err := db.ExecContext(ctx, `UPDATE static_deploys SET state='active' WHERE id=$1`, d.ID); err != nil {
					fail("finish: " + err.Error())
					return
				}
				if err := deploys.ReleaseLease(ctx, d.ID, name); err != nil {
					fail("release: " + err.Error())
					return
				}
				done.Add(1)
			}
		})
	}
	wg.Wait()

	require.Empty(t, failures)
	require.Equal(t, int32(sites*perSite), done.Load())
	require.Equal(t, order, ran)
}

func TestStaticDeployReleaseLeaseOnlyForTheHolder(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	d := f.applying(t, site.ID)
	require.Len(t, claimStatic(t, deploys, "runner-a", site.ID), 1)

	require.NoError(t, deploys.ReleaseLease(t.Context(), d.ID, "runner-b"))
	stored, err := deploys.FindByID(t.Context(), d.ID)
	require.NoError(t, err)
	require.Equal(t, "runner-a", stored.ClaimedBy, "another runner cannot release a lease it does not hold")
}

// The sweep ends unfinished deploys whose upload time has passed, and
// leaves an upload that is writing right now to the next sweep.
func TestStaticDeployExpireEndsUnfinishedDeploys(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	sweeper := repo.NewStaticDeployRepo(openCpanelTestDB(t))
	stale := f.deploy(t, site.ID)
	uploading := f.deploy(t, site.ID)
	busy := f.deploy(t, site.ID)
	fresh := f.deploy(t, site.ID)
	finished := f.applying(t, site.ID)
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET ticket_expires_at = NOW() - interval '1 second'
		WHERE id = ANY($1)`, pq.Array([]string{stale.ID.String(), uploading.ID.String(), busy.ID.String(), finished.ID.String()}))
	require.NoError(t, err)
	_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='uploading' WHERE id=$1`, uploading.ID)
	require.NoError(t, err)

	var expired []models.StaticDeploy
	require.NoError(t, deploys.WithUpload(t.Context(), busy.ID, func(*models.StaticDeploy) error {
		expired, err = sweeper.Expire(t.Context(), time.Now())
		return err
	}))
	var mine []uuid.UUID
	for _, d := range expired {
		if d.DomainID == site.ID {
			require.Equal(t, models.StaticDeployExpired, d.State)
			mine = append(mine, d.ID)
		}
	}
	require.ElementsMatch(t, []uuid.UUID{stale.ID, uploading.ID}, mine)
	for id, want := range map[uuid.UUID]string{
		stale.ID:     models.StaticDeployExpired,
		uploading.ID: models.StaticDeployExpired,
		busy.ID:      models.StaticDeployPending,
		fresh.ID:     models.StaticDeployPending,
		finished.ID:  models.StaticDeployApplying,
	} {
		stored, err := deploys.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, want, stored.State)
	}

	expired, err = sweeper.Expire(t.Context(), time.Now())
	require.NoError(t, err)
	require.Contains(t, claimedIDs(expired), busy.ID, "the next sweep ends it")
}

// Removing an account removes its domains, and with them their static
// sites and deploys.
func TestStaticRowsGoWithTheirDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	require.NoError(t, repo.NewStaticSiteRepo(f.db).Upsert(t.Context(), &models.StaticSite{DomainID: site.ID, SPAMode: models.StaticSPAModeAuto}))
	d := f.deploy(t, site.ID)

	_, err := f.db.ExecContext(t.Context(), `DELETE FROM accounts WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	gone, err := repo.NewStaticSiteRepo(f.db).Find(t.Context(), site.ID)
	require.NoError(t, err)
	require.Nil(t, gone)
	deploy, err := repo.NewStaticDeployRepo(f.db).FindByID(t.Context(), d.ID)
	require.NoError(t, err)
	require.Nil(t, deploy)
}

// Turning a site off ends its running deploys and leaves the rest, and a
// runner holding one learns it at its next refresh.
func TestStaticDeployFailRunningEndsWhatHasNotEnded(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	other := f.domain(t, models.DomainTypeAddon, "other")
	deploys := repo.NewStaticDeployRepo(f.db)
	pending := f.deploy(t, site.ID)
	uploading := f.deploy(t, site.ID)
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='uploading' WHERE id=$1`, uploading.ID)
	require.NoError(t, err)
	applying := f.applying(t, site.ID)
	require.Len(t, claimStatic(t, deploys, "runner-a", site.ID), 1)
	active := f.applying(t, site.ID)
	expired := f.deploy(t, site.ID)
	_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='active' WHERE id=$1`, active.ID)
	require.NoError(t, err)
	_, err = f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state='expired' WHERE id=$1`, expired.ID)
	require.NoError(t, err)
	elsewhere := f.deploy(t, other.ID)

	failed, err := deploys.FailRunning(t.Context(), site.ID, "site_removed", "turned off")
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{pending.ID, uploading.ID, applying.ID}, claimedIDs(failed))
	for id, want := range map[uuid.UUID]string{
		pending.ID:   models.StaticDeployFailed,
		uploading.ID: models.StaticDeployFailed,
		applying.ID:  models.StaticDeployFailed,
		active.ID:    models.StaticDeployActive,
		expired.ID:   models.StaticDeployExpired,
		elsewhere.ID: models.StaticDeployPending,
	} {
		stored, err := deploys.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, want, stored.State)
		if want == models.StaticDeployFailed {
			require.Equal(t, "site_removed", stored.ErrorCode)
			require.Equal(t, "turned off", stored.ErrorMessage)
		}
	}
	held, err := deploys.FindByID(t.Context(), applying.ID)
	require.NoError(t, err)
	require.Equal(t, "runner-a", held.ClaimedBy, "the lease stays with its holder")
	require.ErrorIs(t, deploys.RefreshLease(t.Context(), applying.ID, "runner-a"), repo.ErrStaticDeployLeaseLost)
	require.NoError(t, deploys.ReleaseLease(t.Context(), applying.ID, "runner-a"))
}

func TestStaticDeployMarkRemovedEndsTheNamedVersions(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	other := f.domain(t, models.DomainTypeAddon, "other")
	deploys := repo.NewStaticDeployRepo(f.db)
	set := func(id uuid.UUID, state string) {
		_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state=$2 WHERE id=$1`, id, state)
		require.NoError(t, err)
	}
	active, kept, failed, elsewhere := f.applying(t, site.ID), f.applying(t, site.ID), f.applying(t, site.ID), f.applying(t, other.ID)
	set(active.ID, models.StaticDeployActive)
	set(kept.ID, models.StaticDeployKept)
	set(failed.ID, models.StaticDeployFailed)
	set(elsewhere.ID, models.StaticDeployActive)

	later := f.applying(t, site.ID)
	set(later.ID, models.StaticDeployKept)

	// Only the versions named, of this domain, that are not live.
	require.NoError(t, deploys.MarkRemoved(t.Context(), site.ID, []uuid.UUID{active.ID, kept.ID, failed.ID, elsewhere.ID}))
	for id, want := range map[uuid.UUID]string{
		active.ID:    models.StaticDeployActive,
		kept.ID:      models.StaticDeployRemoved,
		failed.ID:    models.StaticDeployFailed,
		elsewhere.ID: models.StaticDeployActive,
		later.ID:     models.StaticDeployKept,
	} {
		stored, err := deploys.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, want, stored.State)
	}
}

// Turning a site off keeps its live version: it becomes kept, and the
// kept versions of the domain are returned, so they can be deleted later.
func TestStaticDeployKeepActive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	other := f.domain(t, models.DomainTypeAddon, "other")
	deploys := repo.NewStaticDeployRepo(f.db)
	set := func(id uuid.UUID, state string) {
		_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys SET state=$2 WHERE id=$1`, id, state)
		require.NoError(t, err)
	}
	active, kept, failed, elsewhere := f.applying(t, site.ID), f.applying(t, site.ID), f.applying(t, site.ID), f.applying(t, other.ID)
	set(active.ID, models.StaticDeployActive)
	set(kept.ID, models.StaticDeployKept)
	set(failed.ID, models.StaticDeployFailed)
	set(elsewhere.ID, models.StaticDeployActive)

	ids, err := deploys.KeepActive(t.Context(), site.ID)
	require.NoError(t, err)
	require.ElementsMatch(t, []uuid.UUID{active.ID, kept.ID}, ids)
	for id, want := range map[uuid.UUID]string{
		active.ID:    models.StaticDeployKept,
		kept.ID:      models.StaticDeployKept,
		failed.ID:    models.StaticDeployFailed,
		elsewhere.ID: models.StaticDeployActive,
	} {
		stored, err := deploys.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, want, stored.State)
	}
}

// Open tickets are the account's deploys that still take uploads: pending
// or uploading, with their hour not yet passed. Other accounts, ended
// deploys and finished ones do not count.
func TestStaticDeployCountOpenTickets(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	other := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()

	count := func() int {
		n, err := deploys.CountOpenTickets(ctx, f.accountID, time.Now())
		require.NoError(t, err)
		return n
	}
	require.Equal(t, 0, count())

	f.deploy(t, site.ID)
	uploading := f.deploy(t, site.ID)
	_, err := f.db.ExecContext(ctx, `UPDATE static_deploys SET state='uploading', total_bytes=10 WHERE id=$1`, uploading.ID)
	require.NoError(t, err)
	require.Equal(t, 2, count())

	passed := f.deploy(t, site.ID)
	_, err = f.db.ExecContext(ctx, `UPDATE static_deploys SET ticket_expires_at=NOW() - interval '1 second' WHERE id=$1`, passed.ID)
	require.NoError(t, err)
	failed := f.deploy(t, site.ID)
	_, err = f.db.ExecContext(ctx, `UPDATE static_deploys SET state='failed', error_code='upload_lost' WHERE id=$1`, failed.ID)
	require.NoError(t, err)
	f.applying(t, site.ID)
	other.deploy(t, other.domain(t, models.DomainTypeAddon, "public_html").ID)
	require.Equal(t, 2, count(), "only the account's deploys that still take uploads")
}

// FindForUpdate holds the deploy for the caller's transaction and, like
// WithUpload, refuses at once while another request holds it.
func TestStaticDeployFindForUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	d := f.deploy(t, site.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	tx, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	got, err := repo.NewStaticDeployRepo(tx).FindForUpdate(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, d.ID, got.ID)

	second := repo.NewStaticDeployRepo(openCpanelTestDB(t))
	_, err = second.FindForUpdate(ctx, d.ID)
	require.ErrorIs(t, err, repo.ErrUploadBusy)
	require.ErrorIs(t, second.WithUpload(ctx, d.ID, func(*models.StaticDeploy) error { return nil }), repo.ErrUploadBusy)
	require.NoError(t, tx.Rollback())

	missing, err := second.FindForUpdate(ctx, uuid.New())
	require.NoError(t, err)
	require.Nil(t, missing)
}

// MarkFinished starts an uploaded deploy: applying, with its hash and the
// next place in the finish order. A deploy that no longer takes uploads is
// left alone.
func TestStaticDeployMarkFinished(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()
	sum := sha256.Sum256([]byte("archive"))

	first := f.deploy(t, site.ID)
	second := f.deploy(t, site.ID)
	for _, d := range []*models.StaticDeploy{first, second} {
		_, err := f.db.ExecContext(ctx, `UPDATE static_deploys SET state='uploading', total_bytes=7, received_bytes=7 WHERE id=$1`, d.ID)
		require.NoError(t, err)
	}
	require.NoError(t, deploys.MarkFinished(ctx, first.ID, sum[:]))
	require.NoError(t, deploys.MarkFinished(ctx, second.ID, sum[:]))

	a, err := deploys.FindByID(ctx, first.ID)
	require.NoError(t, err)
	b, err := deploys.FindByID(ctx, second.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployApplying, a.State)
	require.Equal(t, sum[:], a.ArchiveSHA256)
	require.NotNil(t, a.FinishSeq)
	require.NotNil(t, a.FinishedAt)
	require.Less(t, *a.FinishSeq, *b.FinishSeq, "finish order is the order of the calls")

	require.ErrorIs(t, deploys.MarkFinished(ctx, first.ID, sum[:]), repo.ErrStaticDeployNotUploading,
		"a finished deploy is not finished again")
	failed := f.deploy(t, site.ID)
	_, err = f.db.ExecContext(ctx, `UPDATE static_deploys SET state='failed', error_code='upload_lost' WHERE id=$1`, failed.ID)
	require.NoError(t, err)
	require.ErrorIs(t, deploys.MarkFinished(ctx, failed.ID, sum[:]), repo.ErrStaticDeployNotUploading)
}

// Fail ends one deploy that has not ended and reports whether it did.
func TestStaticDeployFail(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()

	uploading := f.deploy(t, site.ID)
	_, err := f.db.ExecContext(ctx, `UPDATE static_deploys SET state='uploading' WHERE id=$1`, uploading.ID)
	require.NoError(t, err)
	for _, d := range []*models.StaticDeploy{f.deploy(t, site.ID), uploading} {
		ended, err := deploys.Fail(ctx, d.ID, "cancelled", "The API token was revoked.")
		require.NoError(t, err)
		require.True(t, ended)
		got, err := deploys.FindByID(ctx, d.ID)
		require.NoError(t, err)
		require.Equal(t, models.StaticDeployFailed, got.State)
		require.Equal(t, "cancelled", got.ErrorCode)
		require.Equal(t, "The API token was revoked.", got.ErrorMessage)

		ended, err = deploys.Fail(ctx, d.ID, "upload_lost", "again")
		require.NoError(t, err)
		require.False(t, ended, "an ended deploy keeps its first error")
		got, err = deploys.FindByID(ctx, d.ID)
		require.NoError(t, err)
		require.Equal(t, "cancelled", got.ErrorCode)
	}

	// Fail ends a deploy before its finish only: a finished one belongs
	// to whoever applies it.
	applying := f.applying(t, site.ID)
	ended, err := deploys.Fail(ctx, applying.ID, "cancelled", "late")
	require.NoError(t, err)
	require.False(t, ended)
	got, err := deploys.FindByID(ctx, applying.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployApplying, got.State)
	require.Empty(t, got.ErrorCode)
}

// FailApplying is the runner's: it ends a deploy the runner holds, once,
// and nothing else.
func TestStaticDeployFailApplyingOnlyForTheHolder(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()
	failure := repo.StaticDeployFailure{Code: "config_invalid", Message: "Unknown key.", Line: 7}

	uploading := f.deploy(t, site.ID)
	require.ErrorIs(t, deploys.FailApplying(ctx, uploading.ID, "runner-a", failure), repo.ErrStaticDeployLeaseLost,
		"a deploy before its finish is not the runner's")
	d := f.applying(t, site.ID)
	require.ErrorIs(t, deploys.FailApplying(ctx, d.ID, "", failure), repo.ErrStaticDeployLeaseLost,
		"a deploy nobody holds is not ended")
	require.Len(t, claimStatic(t, deploys, "runner-a", site.ID), 1)
	require.ErrorIs(t, deploys.FailApplying(ctx, d.ID, "runner-b", failure), repo.ErrStaticDeployLeaseLost)
	got, err := deploys.FindByID(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployApplying, got.State)

	require.NoError(t, deploys.FailApplying(ctx, d.ID, "runner-a", failure))
	got, err = deploys.FindByID(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployFailed, got.State)
	require.Equal(t, "config_invalid", got.ErrorCode)
	require.Equal(t, "Unknown key.", got.ErrorMessage)
	require.Equal(t, 7, got.ErrorLine)
	require.Equal(t, "runner-a", got.ClaimedBy, "the site stays held until the runner lets go")

	require.ErrorIs(t, deploys.FailApplying(ctx, d.ID, "runner-a", repo.StaticDeployFailure{Code: "again"}),
		repo.ErrStaticDeployLeaseLost, "an ended deploy keeps its first error")
}

// A retry waits its delay, never past the hour after finish, and lets the
// site go at once.
func TestStaticDeployRetry(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()
	d := f.applying(t, site.ID)
	require.Len(t, claimStatic(t, deploys, "runner-a", site.ID), 1)
	require.ErrorIs(t, deploys.Retry(ctx, d.ID, "runner-b", time.Minute, "node down"), repo.ErrStaticDeployLeaseLost)

	require.NoError(t, deploys.Retry(ctx, d.ID, "runner-a", time.Minute, "node down"))
	got, err := deploys.FindByID(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployApplying, got.State)
	require.Equal(t, 1, got.Attempts)
	require.Empty(t, got.ClaimedBy)
	require.NotNil(t, got.NextAttemptAt)
	require.Equal(t, time.Minute, got.NextAttemptAt.Sub(got.UpdatedAt))

	_, err = f.db.ExecContext(ctx, `UPDATE static_deploys SET next_attempt_at=NULL,
		finished_at=NOW() - INTERVAL '58 minutes' WHERE id=$1`, d.ID)
	require.NoError(t, err)
	require.Len(t, claimStatic(t, deploys, "runner-a", site.ID), 1)
	require.NoError(t, deploys.Retry(ctx, d.ID, "runner-a", 5*time.Minute, "node full"))
	got, err = deploys.FindByID(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, 2, got.Attempts)
	require.Equal(t, "node full", got.LastError, "the reason of the last attempt")
	require.Equal(t, repo.StaticDeployRetryTime, got.NextAttemptAt.Sub(*got.FinishedAt), "the hour bounds the last wait")
}

// The size the node lists is stored for a live version that has none.
func TestStaticDeployRecordSize(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()
	d := f.applying(t, site.ID)
	size := func() []int64 {
		t.Helper()
		got, err := deploys.FindByID(ctx, d.ID)
		require.NoError(t, err)
		return []int64{int64(got.Files), got.Bytes}
	}
	require.NoError(t, deploys.RecordSize(ctx, d.ID, 3, 4096))
	require.Equal(t, []int64{0, 0}, size(), "not live")

	require.Len(t, claimStatic(t, deploys, "runner-a", site.ID), 1)
	require.NoError(t, deploys.MarkActive(ctx, d.ID, "runner-a", repo.StaticDeployResult{}))
	require.NoError(t, deploys.RecordSize(ctx, d.ID, 3, 4096))
	require.Equal(t, []int64{3, 4096}, size())
	require.NoError(t, deploys.RecordSize(ctx, d.ID, 9, 1))
	require.Equal(t, []int64{3, 4096}, size(), "what is known stays")
}

// Past its hour a deploy is handed out only to be ended, whatever became
// of its account, and under the same rules of one runner per site.
func TestStaticDeployClaimOverdue(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, accountStatus := range []string{models.StatusActive, models.StatusSuspended, models.StatusDeleted} {
		t.Run(accountStatus, func(t *testing.T) {
			f := newStaticFixture(t, accountStatus)
			site := f.domain(t, models.DomainTypeAddon, "public_html")
			deploys := repo.NewStaticDeployRepo(f.db)
			ctx := t.Context()
			overdue := func(claimant string) *models.StaticDeploy {
				for {
					d, err := deploys.ClaimOverdue(ctx, claimant)
					require.NoError(t, err)
					if d == nil || d.DomainID == site.ID {
						return d
					}
				}
			}
			first, second := f.applying(t, site.ID), f.applying(t, site.ID)
			require.Nil(t, overdue("runner-a"), "within the hour")

			_, err := f.db.ExecContext(ctx, `UPDATE static_deploys SET finished_at=NOW() - INTERVAL '61 minutes',
				next_attempt_at=NOW() - INTERVAL '1 minute' WHERE domain_id=$1`, site.ID)
			require.NoError(t, err)
			require.Empty(t, claimStatic(t, deploys, "runner-a", site.ID), "an overdue deploy is not applied")
			got := overdue("runner-a")
			require.NotNil(t, got)
			require.Equal(t, first.ID, got.ID)
			require.Nil(t, overdue("runner-b"), "the site is held")
			require.NoError(t, deploys.Retry(ctx, first.ID, "runner-a", time.Minute, "node down"))
			require.Nil(t, overdue("runner-a"), "an end that could not be stored waits too")
			_, err = f.db.ExecContext(ctx, `UPDATE static_deploys SET next_attempt_at=NOW() WHERE id=$1`, first.ID)
			require.NoError(t, err)
			require.Equal(t, first.ID, overdue("runner-a").ID)
			require.NoError(t, deploys.FailApplying(ctx, first.ID, "runner-a", repo.StaticDeployFailure{Code: "node_unreachable"}))
			require.Nil(t, overdue("runner-b"), "and stays held until the lease is released")
			require.NoError(t, deploys.ReleaseLease(ctx, first.ID, "runner-a"))
			got = overdue("runner-b")
			require.NotNil(t, got)
			require.Equal(t, second.ID, got.ID)
		})
	}
}

// A deploy becomes the one active version of its site, and only its holder
// can say so.
func TestStaticDeployMarkActive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()
	earlier := f.applying(t, site.ID)
	_, err := f.db.ExecContext(ctx, `UPDATE static_deploys SET state='active' WHERE id=$1`, earlier.ID)
	require.NoError(t, err)
	d := f.applying(t, site.ID)
	require.Len(t, claimStatic(t, deploys, "runner-a", site.ID), 1)
	result := repo.StaticDeployResult{Files: 3, Bytes: 5 << 30, Skipped: 1, Notices: []string{"one", "two"}}
	require.ErrorIs(t, deploys.MarkActive(ctx, d.ID, "runner-b", result), repo.ErrStaticDeployLeaseLost)
	got, err := deploys.FindByID(ctx, earlier.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployActive, got.State, "a runner without the lease changes nothing")

	require.NoError(t, deploys.MarkActive(ctx, d.ID, "runner-a", result))
	got, err = deploys.FindByID(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployActive, got.State)
	require.Equal(t, 3, got.Files)
	require.Equal(t, int64(5<<30), got.Bytes)
	require.Equal(t, 1, got.Skipped)
	require.Equal(t, []string{"one", "two"}, got.Notices)
	got, err = deploys.FindByID(ctx, earlier.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticDeployKept, got.State)
	require.ErrorIs(t, deploys.MarkActive(ctx, d.ID, "runner-a", result), repo.ErrStaticDeployLeaseLost, "only once")
}

// SyncReleases follows the node: which version is live, which are kept and
// which are gone. Deploys that never became a version, or are being
// applied, stay as they are.
func TestStaticDeploySyncReleases(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newStaticFixture(t, models.StatusActive)
	site := f.domain(t, models.DomainTypeAddon, "public_html")
	deploys := repo.NewStaticDeployRepo(f.db)
	ctx := t.Context()
	row := func(state string) uuid.UUID {
		d := f.applying(t, site.ID)
		code := ""
		if state == models.StaticDeployFailed {
			code = "node_unreachable"
		}
		_, err := f.db.ExecContext(ctx, `UPDATE static_deploys SET state=$2, error_code=$3 WHERE id=$1`, d.ID, state, code)
		require.NoError(t, err)
		return d.ID
	}
	active, kept, gone, removed := row("active"), row("kept"), row("kept"), row("removed")
	failedLive, failedKept, applying := row("failed"), row("failed"), row("applying")
	pending := f.deploy(t, site.ID).ID
	state := func(id uuid.UUID) string {
		d, err := deploys.FindByID(ctx, id)
		require.NoError(t, err)
		return d.State
	}

	// No live version named: nothing is called live or no longer live.
	require.NoError(t, deploys.SyncReleases(ctx, site.ID, nil, []uuid.UUID{active, kept, gone}))
	require.Equal(t, "active", state(active))

	// A failed deploy the node made live after all is the live one.
	require.NoError(t, deploys.SyncReleases(ctx, site.ID, &failedLive,
		[]uuid.UUID{active, kept, removed, failedLive, failedKept, applying}))
	require.Equal(t, "kept", state(active))
	require.Equal(t, "kept", state(kept))
	require.Equal(t, "removed", state(gone))
	require.Equal(t, "kept", state(removed))
	require.Equal(t, "active", state(failedLive))
	require.Equal(t, "failed", state(failedKept))
	require.Equal(t, "applying", state(applying))
	require.Equal(t, "pending", state(pending))
	d, err := deploys.FindByID(ctx, failedLive)
	require.NoError(t, err)
	require.Empty(t, d.ErrorCode)

	require.NoError(t, deploys.SyncReleases(ctx, site.ID, nil, nil))
	require.Equal(t, "removed", state(failedLive))
}
