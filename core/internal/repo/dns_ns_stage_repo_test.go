package repo_test

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// nsStageDB returns a database with no stage jobs, cleaned up after the
// test: the table allows one unfinished stage per database.
func nsStageDB(t *testing.T) *sql.DB {
	t.Helper()
	db := tsigDB(t)
	clear := func() { _, _ = db.Exec(`DELETE FROM dns_ns_stage_jobs`) }
	clear()
	t.Cleanup(clear)
	return db
}

func newStage(t *testing.T, db repo.DBTX, candidates ...uuid.UUID) *models.NSStageJob {
	t.Helper()
	j := &models.NSStageJob{BaseRevision: 1, Candidates: candidates}
	for i, c := range candidates {
		j.Entries = append(j.Entries, models.NSStageEntry{Name: fmt.Sprintf("ns%d.example.com", i+3), NodeID: c})
	}
	require.NoError(t, repo.CreateNSStageJob(t.Context(), db, j))
	return j
}

func TestNSStageOneUnfinishedAtATime(t *testing.T) {
	db := nsStageDB(t)
	ctx := t.Context()
	c := uuid.New()
	first := newStage(t, db, c)
	assert.Equal(t, models.NSStagePhaseStaging, first.Phase)
	assert.Equal(t, []uuid.UUID{c}, first.Candidates)
	assert.Equal(t, "ns3.example.com", first.Entries[0].Name)

	err := repo.CreateNSStageJob(ctx, db, &models.NSStageJob{BaseRevision: 1, Candidates: []uuid.UUID{c},
		Entries: []models.NSStageEntry{{Name: "ns9.example.com", NodeID: c}}})
	require.ErrorIs(t, err, repo.ErrNSStageUnfinished)

	got, err := repo.StagingCandidates(ctx, db)
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{c}, got)

	// Canceling still blocks a new stage but no longer offers candidates.
	require.NoError(t, repo.MarkNSStageCanceling(ctx, db, first.ID, uuid.Nil))
	got, err = repo.StagingCandidates(ctx, db)
	require.NoError(t, err)
	assert.Empty(t, got)
	require.ErrorIs(t, repo.CreateNSStageJob(ctx, db, &models.NSStageJob{BaseRevision: 1, Candidates: []uuid.UUID{c},
		Entries: []models.NSStageEntry{{Name: "ns9.example.com", NodeID: c}}}), repo.ErrNSStageUnfinished)
	require.ErrorIs(t, repo.MarkNSStageCanceling(ctx, db, first.ID, uuid.Nil), repo.ErrJobNotRunning, "only a staging job cancels")

	unfinished, err := repo.UnfinishedNSStageJob(ctx, db, false)
	require.NoError(t, err)
	require.NotNil(t, unfinished)
	assert.Equal(t, models.NSStagePhaseCanceling, unfinished.Phase)
	assert.NotNil(t, unfinished.CancelRequestedAt)
}

func TestNSStageConstraints(t *testing.T) {
	db := nsStageDB(t)
	j := newStage(t, db, uuid.New())
	for name, stmt := range map[string]string{
		"activated without revision": `UPDATE dns_ns_stage_jobs SET phase = 'activated', activated_at = NOW() WHERE id = $1`,
		"canceled without request":   `UPDATE dns_ns_stage_jobs SET phase = 'canceled', canceled_at = NOW() WHERE id = $1`,
		"converged while staging":    `UPDATE dns_ns_stage_jobs SET converged_at = NOW() WHERE id = $1`,
		"ready above total":          `UPDATE dns_ns_stage_jobs SET zones_ready = 1 WHERE id = $1`,
		"half a claim":               `UPDATE dns_ns_stage_jobs SET claim_token = gen_random_uuid() WHERE id = $1`,
		"short fingerprint":          `UPDATE dns_ns_stage_jobs SET fingerprint = '\x00' WHERE id = $1`,
		"unknown phase":              `UPDATE dns_ns_stage_jobs SET phase = 'paused' WHERE id = $1`,
	} {
		_, err := db.Exec(stmt, j.ID)
		assert.Error(t, err, name)
	}
	_, err := db.Exec(`INSERT INTO dns_ns_stage_jobs (base_revision, entries, candidates) VALUES (0, '[]', '{}')`)
	assert.Error(t, err, "a stage has entries and candidates")
}

func TestNSStageClaimFencing(t *testing.T) {
	db := nsStageDB(t)
	ctx := t.Context()
	r := repo.NewNSStageRepo(db)
	newStage(t, db, uuid.New())

	claims, err := r.ClaimDue(ctx, time.Minute)
	require.NoError(t, err)
	require.Len(t, claims, 1)
	again, err := r.ClaimDue(ctx, time.Minute)
	require.NoError(t, err)
	assert.Empty(t, again, "a held lease is not claimed twice")

	c := claims[0]
	gens := map[uuid.UUID]int64{uuid.New(): 7}
	fp := make([]byte, 32)
	require.NoError(t, r.RecordProgress(ctx, &c, "waiting", 3, 2, fp, gens))
	latest, err := r.LatestNSStageJob(ctx)
	require.NoError(t, err)
	assert.Equal(t, "waiting", latest.BlockedReason)
	assert.Equal(t, 3, latest.ZonesTotal)
	assert.Equal(t, 2, latest.ZonesReady)
	assert.Equal(t, gens, latest.TargetGenerations)
	assert.NotNil(t, latest.CheckedAt)

	// The lease runs out and another worker takes the job.
	_, err = db.Exec(`UPDATE dns_ns_stage_jobs SET claim_expires_at = NOW() - interval '1 second' WHERE id = $1`, c.Job.ID)
	require.NoError(t, err)
	stolen, err := r.ClaimDue(ctx, time.Minute)
	require.NoError(t, err)
	require.Len(t, stolen, 1)
	require.ErrorIs(t, r.RecordProgress(ctx, &c, "stale", 0, 0, nil, nil), repo.ErrNSStageLeaseLost)
	require.ErrorIs(t, r.RefreshLease(ctx, &c, time.Minute), repo.ErrJobNotRunning)
	require.ErrorIs(t, r.MarkActivated(ctx, db, &c, 2, 0), repo.ErrNSStageLeaseLost)
	require.NoError(t, r.Release(ctx, &c), "releasing a lost claim is a no-op")

	// A progress write is refused once the phase moved under the claim.
	s := stolen[0]
	require.NoError(t, repo.MarkNSStageCanceling(ctx, db, s.Job.ID, uuid.Nil))
	require.ErrorIs(t, r.RecordProgress(ctx, &s, "late", 0, 0, nil, nil), repo.ErrNSStageLeaseLost)
	require.ErrorIs(t, r.MarkActivated(ctx, db, &s, 2, 0), repo.ErrNSStageLeaseLost, "a canceling stage never activates")
	require.NoError(t, r.Release(ctx, &s))
}

func TestNSStageConcurrentClaimsOneWinner(t *testing.T) {
	db := nsStageDB(t)
	newStage(t, db, uuid.New())
	r := repo.NewNSStageRepo(db)
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 8 {
		wg.Go(func() {
			claims, err := r.ClaimDue(t.Context(), time.Minute)
			assert.NoError(t, err)
			mu.Lock()
			won += len(claims)
			mu.Unlock()
		})
	}
	wg.Wait()
	assert.Equal(t, 1, won)
}

func TestNSStageMarksEveryNodeOnPhaseChange(t *testing.T) {
	db := nsStageDB(t)
	count := func(query string) int {
		var n int
		require.NoError(t, db.QueryRow(query).Scan(&n))
		return n
	}
	marks := `SELECT count(*) FROM dns_cluster_dirty_marks WHERE node_id IS NULL`
	wakes := `SELECT count(*) FROM dns_zone_publication_wakes WHERE kind = 'fleet'`
	m0, w0 := count(marks), count(wakes)
	j := newStage(t, db, uuid.New())
	assert.Greater(t, count(marks), m0, "starting a stage changes every snapshot")
	assert.Greater(t, count(wakes), w0, "and what every primary must allow")
	m1 := count(marks)
	_, err := db.Exec(`UPDATE dns_ns_stage_jobs SET blocked_reason = 'x' WHERE id = $1`, j.ID)
	require.NoError(t, err)
	assert.Equal(t, m1, count(marks), "progress alone marks nothing")
	require.NoError(t, repo.MarkNSStageCanceling(t.Context(), db, j.ID, uuid.Nil))
	assert.Greater(t, count(marks), m1, "canceling withdraws the candidates")
}

// TestNSStageMigrationUpDownUp applies every migration to an empty
// database, then rolls 000189 back and applies it again.
func TestNSStageMigrationUpDownUp(t *testing.T) {
	admin := tsigDB(t)
	name := "phpanel_b5mig_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	_, err := admin.Exec(`CREATE DATABASE ` + name)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(`DROP DATABASE IF EXISTS ` + name + ` WITH (FORCE)`) })
	base := os.Getenv("DATABASE_URL")
	if base == "" {
		base = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	u, err := url.Parse(base)
	require.NoError(t, err)
	u.Path = "/" + name
	dir := filepath.Join("..", "..", "migrations")
	require.NoError(t, coredb.RunMigrations(u.String(), os.DirFS(dir)))
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	exists := func() bool {
		var ok bool
		require.NoError(t, db.QueryRow(`SELECT to_regclass('dns_ns_stage_jobs') IS NOT NULL`).Scan(&ok))
		return ok
	}
	run := func(file string) {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(dir, file))
		require.NoError(t, err)
		_, err = db.Exec(string(body))
		require.NoError(t, err, file)
	}
	require.True(t, exists())
	run("000189_dns_ns_stage_jobs.down.sql")
	require.False(t, exists())
	var triggers int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_trigger WHERE tgname LIKE '%ns_stage%'`).Scan(&triggers))
	require.Zero(t, triggers)
	run("000189_dns_ns_stage_jobs.up.sql")
	require.True(t, exists())

	var phase, reason, gens string
	var total, ready int
	require.NoError(t, db.QueryRow(`INSERT INTO dns_ns_stage_jobs (base_revision, entries, candidates)
		VALUES (0, '[{"name":"ns1.example.com","node_id":"`+uuid.NewString()+`"}]', ARRAY[gen_random_uuid()])
		RETURNING phase, blocked_reason, zones_total, zones_ready, target_generations::text`).
		Scan(&phase, &reason, &total, &ready, &gens))
	assert.Equal(t, "staging", phase)
	assert.Empty(t, reason)
	assert.Zero(t, total+ready)
	assert.Equal(t, "{}", gens)
}
