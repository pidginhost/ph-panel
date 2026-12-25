package repo_test

import (
	"crypto/sha256"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// staticFixture is an account with domains for the static site tests. The
// account row is removed at the end, which takes its domains and their
// static rows with it.
type staticFixture struct {
	db        *sql.DB
	accountID uuid.UUID
}

func newStaticFixture(t *testing.T, status string) *staticFixture {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	accountID, cleanup := seedDomainRepoAccount(t, db)
	t.Cleanup(cleanup)
	if status != models.StatusActive {
		_, err := db.ExecContext(t.Context(), `UPDATE accounts SET status=$2 WHERE id=$1`, accountID, status)
		require.NoError(t, err)
	}
	return &staticFixture{db: db, accountID: accountID}
}

func (f *staticFixture) domain(t *testing.T, typ, root string) *models.Domain {
	t.Helper()
	d := &models.Domain{
		AccountID:    f.accountID,
		Name:         "static-" + uuid.NewString()[:8] + ".test",
		Type:         typ,
		DocumentRoot: root,
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(f.db).Create(t.Context(), d))
	return d
}

// deploy opens a deploy on domain the way a session does.
func (f *staticFixture) deploy(t *testing.T, domainID uuid.UUID) *models.StaticDeploy {
	t.Helper()
	sum := sha256.Sum256([]byte(uuid.NewString()))
	d := &models.StaticDeploy{
		DomainID:        domainID,
		AccountID:       f.accountID,
		TicketHash:      sum[:],
		TicketExpiresAt: time.Now().Add(time.Hour),
		StatusExpiresAt: time.Now().Add(24 * time.Hour),
		Source:          models.StaticDeploySourceSession,
	}
	require.NoError(t, repo.NewStaticDeployRepo(f.db).Insert(t.Context(), d))
	return d
}

// applying moves a deploy to applying as an accepted finish does, taking
// the next place in the finish order.
func (f *staticFixture) applying(t *testing.T, domainID uuid.UUID) *models.StaticDeploy {
	t.Helper()
	d := f.deploy(t, domainID)
	_, err := f.db.ExecContext(t.Context(), `UPDATE static_deploys
		SET state='applying', finish_seq=nextval('static_deploys_finish_seq'), finished_at=NOW()
		WHERE id=$1`, d.ID)
	require.NoError(t, err)
	return d
}

func TestStaticSiteFindIsNilWhenOff(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	d := f.domain(t, models.DomainTypeAddon, "public_html")

	site, err := repo.NewStaticSiteRepo(f.db).Find(t.Context(), d.ID)
	require.NoError(t, err)
	require.Nil(t, site)
}

// The previous root comes back byte for byte, an absolute path with a
// trailing slash included, because turning the feature off restores it.
func TestStaticSiteUpsertRoundTrips(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	d := f.domain(t, models.DomainTypeAddon, "/home/alice/public_html/")
	sites := repo.NewStaticSiteRepo(f.db)
	ctx := t.Context()

	require.NoError(t, sites.Upsert(ctx, &models.StaticSite{DomainID: d.ID, SPAMode: models.StaticSPAModeAuto}))
	site, err := sites.Find(ctx, d.ID)
	require.NoError(t, err)
	require.NotNil(t, site)
	require.Equal(t, models.StaticSPAModeAuto, site.SPAMode)
	require.Nil(t, site.PreviousDocumentRoot)
	require.Nil(t, site.ActiveRelease)
	require.False(t, site.Confirmed)
	created := site.CreatedAt

	previous := "/home/alice/public_html/"
	release := uuid.New()
	site.SPAMode = models.StaticSPAModeOn
	site.PreviousDocumentRoot = &previous
	site.ActiveRelease = &release
	site.Confirmed = true
	tx, err := f.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	locked, err := repo.NewStaticSiteRepo(tx).FindForUpdate(ctx, d.ID)
	require.NoError(t, err)
	require.NotNil(t, locked)
	require.NoError(t, repo.NewStaticSiteRepo(tx).Upsert(ctx, site))
	require.NoError(t, tx.Commit())

	stored, err := sites.Find(ctx, d.ID)
	require.NoError(t, err)
	require.Equal(t, models.StaticSPAModeOn, stored.SPAMode)
	require.Equal(t, previous, *stored.PreviousDocumentRoot)
	require.Equal(t, release, *stored.ActiveRelease)
	require.True(t, stored.Confirmed)
	require.True(t, stored.CreatedAt.Equal(created), "an update keeps the time the feature was turned on")

	require.NoError(t, sites.Delete(ctx, d.ID))
	gone, err := sites.Find(ctx, d.ID)
	require.NoError(t, err)
	require.Nil(t, gone)
	locked, err = sites.FindForUpdate(ctx, d.ID)
	require.NoError(t, err)
	require.Nil(t, locked)
}

// Only an old switch that is not confirmed and has no deploy at work on it
// is abandoned.
func TestStaticSiteListAbandoned(t *testing.T) {
	f := newStaticFixture(t, models.StatusActive)
	sites := repo.NewStaticSiteRepo(f.db)
	root, release := "public_html", uuid.New()
	add := func(confirmed bool, previous *string, active *uuid.UUID, age string) uuid.UUID {
		t.Helper()
		d := f.domain(t, models.DomainTypeAddon, root)
		require.NoError(t, sites.Upsert(t.Context(), &models.StaticSite{
			DomainID: d.ID, SPAMode: "auto", PreviousDocumentRoot: previous, ActiveRelease: active, Confirmed: confirmed,
		}))
		_, err := f.db.ExecContext(t.Context(),
			`UPDATE static_sites SET updated_at=NOW() - $2::interval WHERE domain_id=$1`, d.ID, age)
		require.NoError(t, err)
		return d.ID
	}
	undoing := add(false, &root, nil, "12 minutes")
	switched := add(false, &root, &release, "11 minutes")
	add(true, &root, &release, "11 minutes") // confirmed
	add(false, nil, nil, "11 minutes")       // never switched
	add(false, &root, &release, "9 minutes") // may still be at work
	f.applying(t, add(false, &root, &release, "11 minutes"))
	gone := add(false, &root, &release, "11 minutes")
	_, err := f.db.ExecContext(t.Context(), `UPDATE domains SET status='deleted' WHERE id=$1`, gone)
	require.NoError(t, err)

	// The database is shared: look only at the sites of this account.
	abandoned := func() []uuid.UUID {
		t.Helper()
		all, err := sites.ListAbandoned(t.Context(), 10*time.Minute)
		require.NoError(t, err)
		var own []uuid.UUID
		for _, s := range all {
			d, err := repo.NewDomainRepo(f.db).FindByID(t.Context(), s.DomainID)
			require.NoError(t, err)
			if d != nil && d.AccountID == f.accountID {
				own = append(own, s.DomainID)
			}
		}
		return own
	}
	require.Equal(t, []uuid.UUID{undoing, switched}, abandoned(), "the oldest first")

	// A listed site is abandoned only until something happens to it.
	listed := func(id uuid.UUID) models.StaticSite {
		t.Helper()
		s, err := sites.Find(t.Context(), id)
		require.NoError(t, err)
		return *s
	}
	still := func(s models.StaticSite) bool {
		t.Helper()
		ok, err := sites.StillAbandoned(t.Context(), s)
		require.NoError(t, err)
		return ok
	}
	was := listed(undoing)
	require.True(t, still(was))
	require.NoError(t, sites.Upsert(t.Context(), &was))
	was.UpdatedAt = was.UpdatedAt.Add(-time.Second)
	require.False(t, still(was), "stored again")

	was = listed(switched)
	require.True(t, still(was))
	other := was
	other.ActiveRelease = nil
	require.False(t, still(other), "taken back")
	f.applying(t, switched)
	require.False(t, still(was), "a deploy came")

	// Nothing can be published for an account that is not active.
	_, err = f.db.ExecContext(t.Context(), `UPDATE static_sites SET updated_at=NOW() - INTERVAL '11 minutes' WHERE domain_id=$1`, undoing)
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{undoing}, abandoned())
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET billing_hold=true WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	require.Empty(t, abandoned(), "billing hold")
	_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET billing_hold=false WHERE id=$1`, f.accountID)
	require.NoError(t, err)
	for _, accountStatus := range []string{models.StatusSuspended, models.StatusDeleted} {
		_, err = f.db.ExecContext(t.Context(), `UPDATE accounts SET status=$2 WHERE id=$1`, f.accountID, accountStatus)
		require.NoError(t, err)
		require.Empty(t, abandoned(), accountStatus)
	}
}
