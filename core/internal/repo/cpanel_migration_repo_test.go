package repo_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestCpanelMigrationUploadSerializesAndReloads(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	m.SourceKind = models.CpanelMigrationSourceUpload
	m.Phase = models.CpanelMigrationPhaseStaging
	insertCpanelMigration(t, r, db, m)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := r.WithArchiveUpload(ctx, m.ID, func(current *models.CpanelMigration) error {
		other := repo.NewCpanelMigrationRepo(db)
		err := other.WithArchiveUpload(ctx, m.ID, func(*models.CpanelMigration) error {
			t.Error("a second request must not touch the archive")
			return nil
		})
		require.ErrorIs(t, err, repo.ErrCpanelMigrationUploadBusy)
		// The runner's SKIP LOCKED claim must not pick this job either.
		claimed, err := r.ClaimNext(ctx, "upload-test", time.Minute)
		require.NoError(t, err)
		if claimed != nil {
			require.NotEqual(t, m.ID, claimed.ID)
			require.NoError(t, r.ReleaseLease(ctx, claimed.ID, "upload-test"))
		}
		current.StagingID, current.ArchiveBytes = "uploaded-slot", 10
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, r.WithArchiveUpload(ctx, m.ID, func(current *models.CpanelMigration) error {
		require.Equal(t, "uploaded-slot", current.StagingID)
		require.Equal(t, int64(10), current.ArchiveBytes)
		return nil
	}))
	_, err = db.ExecContext(ctx, `UPDATE cpanel_migrations SET claimed_by='runner', claimed_at=NOW() WHERE id=$1`, m.ID)
	require.NoError(t, err)
	require.ErrorIs(t, r.WithArchiveUpload(ctx, m.ID, func(*models.CpanelMigration) error {
		t.Error("an active runner must exclude uploads")
		return nil
	}), repo.ErrCpanelMigrationUploadBusy)
	require.NoError(t, r.ReleaseLease(ctx, m.ID, "runner"))

	failure := errors.New("stream failed")
	require.ErrorIs(t, r.WithArchiveUpload(ctx, m.ID, func(current *models.CpanelMigration) error {
		current.ArchiveBytes = 20
		return failure
	}), failure)
	stored, err := r.FindByID(ctx, m.ID)
	require.NoError(t, err)
	require.Equal(t, int64(10), stored.ArchiveBytes)
}

// openCpanelTestDB registers the close as a cleanup rather than a defer.
// Cleanups run last-registered-first and all of them run after the test
// function's defers, so a deferred Close would shut the pool before the row
// deletes registered later ever ran.
func openCpanelTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestCpanelMigrationStaleConfirmationCannotRewind(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	require.NoError(t, r.UpdatePhase(t.Context(), m.ID, models.CpanelMigrationPhaseAwaitingReview))
	stale, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	svc := cpanel.NewMigrationService(cpanel.MigrationDeps{Directory: r})
	require.NoError(t, svc.ConfirmApply(t.Context(), stale))
	require.NoError(t, r.UpdatePhase(t.Context(), m.ID, models.CpanelMigrationPhaseTransferring))

	require.ErrorIs(t, svc.ConfirmApply(t.Context(), stale), cpanel.ErrMigrationNotAwaitingReview)
	stored, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationPhaseTransferring, stored.Phase)
	require.NoError(t, r.MarkCanceled(t.Context(), m.ID, "stop"))
	require.ErrorIs(t, svc.ConfirmApply(t.Context(), stale), repo.ErrCpanelMigrationFinished)
	require.NoError(t, r.Delete(t.Context(), m.ID))
	require.ErrorIs(t, svc.ConfirmApply(t.Context(), stale), repo.ErrCpanelMigrationNotFound)
}

func TestCpanelMigrationConcurrentConfirmations(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	require.NoError(t, r.UpdatePhase(t.Context(), m.ID, models.CpanelMigrationPhaseAwaitingReview))
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			results <- r.ConfirmApply(t.Context(), m.ID)
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, second, repo.ErrCpanelMigrationNotAwaitingReview)
	stored, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationPhaseApplying, stored.Phase)
}

func TestCpanelMigrationRewindIsAtomic(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	require.NoError(t, r.UpdatePhase(t.Context(), m.ID, models.CpanelMigrationPhaseTransferring))
	require.NoError(t, r.AttachStaging(t.Context(), m.ID, "lost-slot", 1024))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.Error(t, r.RewindStaging(ctx, m.ID))
	stored, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, "lost-slot", stored.StagingID)
	require.Equal(t, models.CpanelMigrationPhaseTransferring, stored.Phase)
	require.NoError(t, r.RewindStaging(t.Context(), m.ID))
	stored, err = r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Empty(t, stored.StagingID)
	require.Zero(t, stored.ArchiveBytes)
	require.Equal(t, models.CpanelMigrationPhaseStaging, stored.Phase)
}

func TestCpanelMigrationReleasedLeaseRotatesJobs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	r := repo.NewCpanelMigrationRepo(db)
	first, second := newCpanelMigration(t, db), newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, first)
	insertCpanelMigration(t, r, db, second)
	claimOwn(t, r, "runner-a", first.ID)
	require.NoError(t, r.ReleaseLease(t.Context(), first.ID, "runner-a"))
	next, err := r.ClaimNext(t.Context(), "runner-b", time.Minute)
	require.NoError(t, err)
	require.NotNil(t, next)
	require.Equal(t, second.ID, next.ID, "a waiting phase must not starve another job")
	require.NoError(t, r.UpdatePhase(t.Context(), first.ID, models.CpanelMigrationPhaseAwaitingReview))
	next, err = r.ClaimNext(t.Context(), "runner-c", time.Minute)
	require.NoError(t, err)
	require.Nil(t, next, "review waits must stay out of the worker queue")
}

// claimOwn takes jobs until it gets the one this test inserted. ClaimNext is
// deliberately global -- a runner asks for whatever work is oldest -- so a job
// another test left behind can be handed over first, and a test that assumed
// otherwise would be asserting on someone else's row.
func claimOwn(t *testing.T, r *repo.CpanelMigrationRepo, claimant string, want uuid.UUID) *models.CpanelMigration {
	t.Helper()
	for i := 0; i < 50; i++ {
		got, err := r.ClaimNext(t.Context(), claimant, 5*time.Minute)
		require.NoError(t, err)
		if got == nil {
			break
		}
		if got.ID == want {
			return got
		}
	}
	t.Fatalf("ClaimNext never returned job %s", want)
	return nil
}

// seedCpanelMigrationUser inserts the operator a job is attributed to. Both
// created_by and reseller_id reference users, and the table restricts their
// deletion, so a job's owner has to exist before the job does.
func seedCpanelMigrationUser(t *testing.T, db *sql.DB, role string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', $4)`,
		id, "cm-"+uuid.NewString()[:8], "cm-"+uuid.NewString()[:8]+"@c.test", role)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM users WHERE id = $1", id) })
	return id
}

func newCpanelMigration(t *testing.T, db *sql.DB) *models.CpanelMigration {
	t.Helper()
	owner := seedCpanelMigrationUser(t, db, "owner")
	return &models.CpanelMigration{
		CreatedBy:       owner,
		ResellerID:      owner,
		SourceKind:      models.CpanelMigrationSourceRemote,
		SourceHost:      "cpanel.example.test",
		SourcePort:      2083,
		SourceUsername:  "bob",
		SourceTokenEnc:  []byte("sealed-token"),
		InsecureSkipTLS: true,
		AutoApply:       true,
	}
}

func insertCpanelMigration(t *testing.T, r *repo.CpanelMigrationRepo, db *sql.DB, m *models.CpanelMigration) {
	t.Helper()
	require.NoError(t, r.Insert(t.Context(), m))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM cpanel_migrations WHERE id = $1", m.ID) })
}

func TestCpanelMigrationInsertRoundTrips(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)

	got, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, m.CreatedBy, got.CreatedBy)
	require.Equal(t, m.ResellerID, got.ResellerID)
	require.Equal(t, models.CpanelMigrationSourceRemote, got.SourceKind)
	require.Equal(t, "cpanel.example.test", got.SourceHost)
	require.Equal(t, 2083, got.SourcePort)
	require.Equal(t, "bob", got.SourceUsername)
	require.Equal(t, []byte("sealed-token"), got.SourceTokenEnc)
	require.True(t, got.InsecureSkipTLS)
	require.True(t, got.AutoApply)
	require.Equal(t, models.CpanelMigrationStatusPending, got.Status)
	require.Equal(t, models.CpanelMigrationPhaseValidating, got.Phase)
	require.Nil(t, got.FinishedAt)
}

func TestCpanelMigrationClaimNextTakesOnePendingJob(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)

	claimed := claimOwn(t, r, "runner-a", m.ID)
	require.Equal(t, models.CpanelMigrationStatusRunning, claimed.Status)
	require.Equal(t, "runner-a", claimed.ClaimedBy)
	require.NotNil(t, claimed.ClaimedAt)
	require.NotNil(t, claimed.StartedAt)
}

// TestCpanelMigrationClaimNextSkipsALiveLease is what makes two panel replicas
// safe: a job another runner holds under a live lease must not be handed out
// again, or the same account is imported twice.
func TestCpanelMigrationClaimNextSkipsALiveLease(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)

	first := claimOwn(t, r, "runner-a", m.ID)

	// Whatever else the panel has queued, the job just claimed under a live
	// lease must not come back.
	for i := 0; i < 50; i++ {
		second, err := r.ClaimNext(t.Context(), "runner-b", 5*time.Minute)
		require.NoError(t, err)
		if second == nil {
			break
		}
		require.NotEqual(t, first.ID, second.ID, "a live lease must not be stolen")
	}
}

// TestCpanelMigrationClaimNextReclaimsAnExpiredLease is what makes a killed
// panel recoverable: the job resumes rather than sitting running forever.
func TestCpanelMigrationClaimNextReclaimsAnExpiredLease(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)

	first := claimOwn(t, r, "runner-a", m.ID)

	// Age the lease past its window, as a killed panel would leave it.
	_, err := db.Exec(`UPDATE cpanel_migrations SET claimed_at = NOW() - INTERVAL '1 hour' WHERE id = $1`, m.ID)
	require.NoError(t, err)

	reclaimed := claimOwn(t, r, "runner-b", m.ID)
	require.Equal(t, "runner-b", reclaimed.ClaimedBy)
	require.Equal(t, first.StartedAt.UTC().Truncate(time.Millisecond),
		reclaimed.StartedAt.UTC().Truncate(time.Millisecond),
		"a reclaim resumes the job rather than restarting its clock")
}

// TestCpanelMigrationClaimNextRetriesAFinishedJobsSlot: a finished job whose
// slot the node did not release goes back to the runner, but not straight
// away, so a node that stays down cannot crowd out jobs that are working. Once
// the slot is forgotten the job leaves the queue.
func TestCpanelMigrationClaimNextRetriesAFinishedJobsSlot(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	require.NoError(t, r.AttachStaging(t.Context(), m.ID, "held-slot", 10))
	require.NoError(t, r.MarkFailed(t.Context(), m.ID, "boom"))

	neverClaims := func(msg string) {
		t.Helper()
		for i := 0; i < 50; i++ {
			got, err := r.ClaimNext(t.Context(), "runner-b", 5*time.Minute)
			require.NoError(t, err)
			if got == nil {
				return
			}
			require.NotEqual(t, m.ID, got.ID, msg)
		}
	}
	backdate := func() {
		t.Helper()
		_, err := db.Exec(`UPDATE cpanel_migrations SET updated_at = NOW() - interval '10 minutes' WHERE id = $1`, m.ID)
		require.NoError(t, err)
	}

	neverClaims("a just-finished job must wait before its slot is retried")
	backdate()
	claimed := claimOwn(t, r, "runner-a", m.ID)
	require.Equal(t, models.CpanelMigrationStatusFailed, claimed.Status, "a retry must not revive the job")
	require.Equal(t, "held-slot", claimed.StagingID)
	require.NoError(t, r.RefreshLease(t.Context(), m.ID, "runner-a", claimed.Status),
		"a finished job's cleanup must retain its lease")
	require.ErrorIs(t, r.Delete(t.Context(), m.ID), repo.ErrCpanelMigrationRunning,
		"a slot awaiting release must remain reachable for cleanup")

	require.NoError(t, r.ForgetStaging(t.Context(), m.ID, "another-slot"))
	stored, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, "held-slot", stored.StagingID, "only the slot that was released is forgotten")

	require.NoError(t, r.ForgetStaging(t.Context(), m.ID, "held-slot"))
	require.NoError(t, r.ReleaseLease(t.Context(), m.ID, "runner-a"))
	backdate()
	neverClaims("a finished job with no slot left has nothing to retry")
}

func TestCpanelMigrationRefreshLeaseOnlyForTheHolder(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	claimOwn(t, r, "runner-a", m.ID)

	require.NoError(t, r.RefreshLease(t.Context(), m.ID, "runner-a", models.CpanelMigrationStatusRunning))
	require.Error(t, r.RefreshLease(t.Context(), m.ID, "runner-b", models.CpanelMigrationStatusRunning),
		"a runner that lost its lease must not be able to renew it")
}

// TestCpanelMigrationMarkFailedSatisfiesTheFinishedConstraint: the table
// refuses a terminal row with no finished_at, so a repo that forgets it turns
// every failure into a constraint violation instead of a recorded failure.
func TestCpanelMigrationMarkFailedSatisfiesTheFinishedConstraint(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)

	require.NoError(t, r.MarkFailed(t.Context(), m.ID, "the source refused the token"))

	got, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationStatusFailed, got.Status)
	require.Equal(t, "the source refused the token", got.Error)
	require.NotNil(t, got.FinishedAt)
	require.Nil(t, got.SourceTokenEnc, "a terminal job must not keep the source token")
}

func TestCpanelMigrationCancellationRetainsInFlightCleanup(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	claimOwn(t, r, "fetching", m.ID)
	require.NoError(t, r.AttachSourceState(t.Context(), m.ID, models.CpanelSourceState{FTPUser: "fetch-in-flight"}))
	require.NoError(t, r.MarkCanceled(t.Context(), m.ID, "stop"))
	got, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, models.CpanelMigrationStatusCanceled, got.Status)
	require.NotEmpty(t, got.SourceTokenEnc, "the worker can still be minting a source login")
	require.Equal(t, "fetch-in-flight", got.SourceState.FTPUser)
	require.Equal(t, "fetching", got.ClaimedBy, "cleanup cannot race the phase still holding the lease")
	require.ErrorIs(t, r.RefreshLease(t.Context(), m.ID, "fetching", models.CpanelMigrationStatusRunning), repo.ErrCpanelMigrationLeaseLost,
		"cancellation must still stop the active phase")
	require.ErrorIs(t, r.AttachSourceState(t.Context(), m.ID, models.CpanelSourceState{}), repo.ErrCpanelMigrationFinished)
	require.ErrorIs(t, r.Delete(t.Context(), m.ID), repo.ErrCpanelMigrationRunning)
	require.NoError(t, r.ReleaseLease(t.Context(), m.ID, "fetching"))
	cleanup := claimOwn(t, r, "cleanup", m.ID)
	require.Equal(t, models.CpanelMigrationStatusCanceled, cleanup.Status, "cleanup must not restart the import")
	require.NoError(t, r.RefreshLease(t.Context(), m.ID, "cleanup", cleanup.Status))
	require.NoError(t, r.ClearSourceCredentials(t.Context(), m.ID))
	got, err = r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Empty(t, got.SourceTokenEnc)
	require.Empty(t, got.SourceState.FTPUser)
}

func TestCpanelMigrationCancellationBeforeMintBlocksSourceState(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)
	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	require.NoError(t, r.MarkCanceled(t.Context(), m.ID, "stop"))
	require.ErrorIs(t, r.AttachSourceState(t.Context(), m.ID, models.CpanelSourceState{FTPUser: "too-late"}), repo.ErrCpanelMigrationFinished)
}

func TestCpanelMigrationRevealCredentialsOnlyOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	require.NoError(t, r.StoreCredentials(t.Context(), m.ID, []byte("sealed-passwords")))
	_, err := r.RevealCredentials(t.Context(), m.ID)
	require.ErrorIs(t, err, repo.ErrCpanelMigrationCredentialsNotReady, "an incomplete import must keep its prepared passwords")
	require.NoError(t, r.MarkSucceeded(t.Context(), m.ID))

	blob, err := r.RevealCredentials(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, []byte("sealed-passwords"), blob)

	_, err = r.RevealCredentials(t.Context(), m.ID)
	require.ErrorIs(t, err, repo.ErrCpanelMigrationNoCredentials,
		"generated passwords are revealed exactly once, then nulled")
}

func TestCpanelMigrationAttachPlanAndStaging(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)

	plan := json.RawMessage(`{"databases":["bob_wp"]}`)
	require.NoError(t, r.AttachPlan(t.Context(), m.ID, plan))
	require.NoError(t, r.AttachStaging(t.Context(), m.ID, "slot-1", 4096))
	require.NoError(t, r.UpdatePhase(t.Context(), m.ID, models.CpanelMigrationPhaseAwaitingReview))

	got, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.JSONEq(t, string(plan), string(got.PlanJSON))
	require.Equal(t, "slot-1", got.StagingID)
	require.Equal(t, int64(4096), got.ArchiveBytes)
	require.Equal(t, models.CpanelMigrationPhaseAwaitingReview, got.Phase)
}

func TestCpanelMigrationListByCreatorScopesToTheOperator(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	mine := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, mine)
	theirs := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, theirs)

	jobs, total, err := r.ListByCreator(t.Context(), mine.CreatedBy, 100, 0)
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Len(t, jobs, 1)
	require.Equal(t, mine.ID, jobs[0].ID)
}

// TestCpanelMigrationSourceStateSurvivesAReclaim is what makes
// preparing_source re-entrant. That phase mints an FTP credential on the
// source, triggers a backup, and learns the archive's name; staging needs all
// three. A job reclaimed after a panel restart must find them on the row, or
// it mints a second credential and triggers a second backup against a live
// account.
func TestCpanelMigrationSourceStateSurvivesAReclaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)

	require.NoError(t, r.AttachSourceState(t.Context(), m.ID, models.CpanelSourceState{
		FTPUser:        "mig-abc123",
		BackupPID:      "12345",
		BackupBaseline: []string{"backup-9.1.2026_08-00-00_bob.tar.gz"},
	}))

	got, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, "mig-abc123", got.SourceState.FTPUser)
	require.Equal(t, "12345", got.SourceState.BackupPID)
	require.Equal(t, []string{"backup-9.1.2026_08-00-00_bob.tar.gz"}, got.SourceState.BackupBaseline)
	require.Empty(t, got.SourceState.ArchiveName)

	// The archive name lands on a later poll, and must not clear what
	// preparing_source already recorded.
	require.NoError(t, r.AttachArchiveName(t.Context(), m.ID, "backup-9.5.2026_11-02-33_bob.tar.gz"))
	got, err = r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Equal(t, "backup-9.5.2026_11-02-33_bob.tar.gz", got.SourceState.ArchiveName)
	require.Equal(t, "mig-abc123", got.SourceState.FTPUser)
	require.Equal(t, []string{"backup-9.1.2026_08-00-00_bob.tar.gz"}, got.SourceState.BackupBaseline)
}

// A terminal job keeps recovery credentials only until source cleanup finishes.
func TestCpanelMigrationFinishClearsTheFTPCredential(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openCpanelTestDB(t)

	r := repo.NewCpanelMigrationRepo(db)
	m := newCpanelMigration(t, db)
	insertCpanelMigration(t, r, db, m)
	require.NoError(t, r.AttachSourceState(t.Context(), m.ID, models.CpanelSourceState{FTPUser: "mig-abc123"}))

	require.NoError(t, r.MarkSucceeded(t.Context(), m.ID))
	require.NoError(t, r.ClearSourceCredentials(t.Context(), m.ID))

	got, err := r.FindByID(t.Context(), m.ID)
	require.NoError(t, err)
	require.Empty(t, got.SourceState.FTPUser, "a finished job must not keep a revoked credential's name")
	require.Empty(t, got.SourceTokenEnc)
}
