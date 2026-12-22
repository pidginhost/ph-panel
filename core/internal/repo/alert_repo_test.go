package repo_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAlertRepo_UpsertFiringInsertsThenPromotes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// First call inserts.
	id1, inserted, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "test_rule", ScopeKey: "node:" + nodeID.String(),
		NodeID: &nodeID, Severity: models.AlertSeverityWarn,
		Message: "test", Metadata: json.RawMessage(`{"k":"v"}`),
	}, now)
	require.NoError(t, err)
	assert.True(t, inserted, "first upsert should report inserted=true")
	assert.NotEqual(t, uuid.Nil, id1)

	// Second call with same (rule, scope_key) on a still-firing row updates.
	later := now.Add(5 * time.Minute)
	id2, inserted, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "test_rule", ScopeKey: "node:" + nodeID.String(),
		NodeID: &nodeID, Severity: models.AlertSeverityError,
		Message: "test updated",
	}, later)
	require.NoError(t, err)
	assert.False(t, inserted, "duplicate (rule, scope_key) should report inserted=false")
	assert.Equal(t, id1, id2, "same row should be returned")

	// Verify the row was promoted.
	got, err := r.FindByID(ctx, id1)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.AlertSeverityError, got.Severity)
	assert.Equal(t, "test updated", got.Message)
	assert.WithinDuration(t, later, got.LastFiredAt, time.Second)
	assert.WithinDuration(t, now, got.FirstFiredAt, time.Second)
}

func TestAlertRepo_UpsertFiringRevivesResolvedRow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	t1 := time.Now().UTC().Truncate(time.Microsecond)

	// Fire, then resolve, then re-fire.
	id, _, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "test_rule", ScopeKey: "scope-revive",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "x",
	}, t1)
	require.NoError(t, err)
	require.NoError(t, r.MarkNotified(ctx, id, t1))

	_, err = r.MarkResolved(ctx, "test_rule", []string{"other"}, t1.Add(time.Minute))
	require.NoError(t, err)

	resolved, err := r.FindByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, resolved.ResolvedAt)

	// Re-fire same scope_key — row should be promoted, resolved_at cleared.
	t2 := t1.Add(2 * time.Minute)
	id2, inserted, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "test_rule", ScopeKey: "scope-revive",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "back",
	}, t2)
	require.NoError(t, err)
	assert.False(t, inserted, "revive should not insert a fresh row")
	assert.Equal(t, id, id2)

	revived, err := r.FindByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, revived)
	assert.Nil(t, revived.ResolvedAt, "revive should clear resolved_at")
	assert.Equal(t, "back", revived.Message)
	assert.Nil(t, revived.LastNotifiedAt, "a recurrence must not inherit the previous notification delay")
	pending, err := r.ListPendingNotify(ctx, 24*time.Hour, t2)
	require.NoError(t, err)
	var found bool
	for _, a := range pending {
		found = found || a.ID == id
	}
	assert.True(t, found, "a recurrence must be eligible for immediate delivery")
}

func TestAlertRepo_MarkResolved(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	for _, scope := range []string{"a", "b", "c"} {
		_, _, err := r.UpsertFiring(ctx, &models.Alert{
			Rule: "demo", ScopeKey: scope,
			NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: scope,
		}, now)
		require.NoError(t, err)
	}

	// keep b only — a and c should resolve.
	n, err := r.MarkResolved(ctx, "demo", []string{"b"}, now.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, int64(2), n)

	// b is still firing.
	firing, _, err := r.List(ctx, repo.AlertFilter{Rule: "demo", State: models.AlertStateFiring})
	require.NoError(t, err)
	require.Len(t, firing, 1)
	assert.Equal(t, "b", firing[0].ScopeKey)
}

func TestAlertRepo_MarkResolvedEmptyKeepResolvesAll(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	_, _, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "no-keep", ScopeKey: "z",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "z",
	}, now)
	require.NoError(t, err)

	n, err := r.MarkResolved(ctx, "no-keep", nil, now.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
}

func TestAlertRepo_Silence(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	id, _, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "to-silence", ScopeKey: "s",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "s",
	}, now)
	require.NoError(t, err)

	require.NoError(t, r.Silence(ctx, id, "noisy", now.Add(time.Minute)))
	got, err := r.FindByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.ResolvedAt)
	require.NotNil(t, got.SilencedReason)
	assert.Equal(t, "noisy", *got.SilencedReason)
	require.NotNil(t, got.LastNotifiedAt)
	assert.WithinDuration(t, *got.ResolvedAt, *got.LastNotifiedAt, time.Microsecond,
		"silence stamps last_notified_at = resolved_at to suppress the resolution notification")

	// Silencing again returns ErrAlertNotOpen because the row is now resolved.
	err = r.Silence(ctx, id, "still noisy", now.Add(2*time.Minute))
	assert.ErrorIs(t, err, repo.ErrAlertNotOpen)
}

// TestAlertRepo_SilenceHoldsWhileConditionHolds pins the silence model: a
// silenced alert stays silenced while its rule keeps reporting the fact, the
// silence ends when the fact goes away, and a later recurrence fires anew.
func TestAlertRepo_SilenceHoldsWhileConditionHolds(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	rule := "silence-hold-" + uuid.NewString()[:8]
	fire := func(at time.Time) uuid.UUID {
		t.Helper()
		id, _, err := r.UpsertFiring(ctx, &models.Alert{
			Rule: rule, ScopeKey: "s", NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "disk full",
		}, at)
		require.NoError(t, err)
		return id
	}
	pending := func(id uuid.UUID) bool {
		t.Helper()
		due, err := r.ListPendingNotify(ctx, 24*time.Hour, now.Add(time.Hour))
		require.NoError(t, err)
		for _, a := range due {
			if a.ID == id {
				return true
			}
		}
		return false
	}

	id := fire(now)
	require.NoError(t, r.Silence(ctx, id, "noisy", now.Add(time.Minute)))

	// The next evaluator tick still sees the fact.
	require.Equal(t, id, fire(now.Add(5*time.Minute)))
	got, err := r.FindByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.ResolvedAt, "a tick must not re-open a silenced alert")
	require.NotNil(t, got.SilencedReason)
	assert.Equal(t, "noisy", *got.SilencedReason)
	assert.False(t, pending(id), "a silenced alert must not notify")

	// The fact goes away: the silence ends without a resolution notification.
	n, err := r.MarkResolved(ctx, rule, nil, now.Add(10*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, int64(0), n, "ending a silence resolves nothing new")
	got, err = r.FindByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got.ResolvedAt)
	assert.Nil(t, got.SilencedReason)
	assert.False(t, pending(id), "ending a silence must not page anyone")

	// A recurrence after that is a fresh alert.
	fire(now.Add(15 * time.Minute))
	got, err = r.FindByID(ctx, id)
	require.NoError(t, err)
	assert.Nil(t, got.ResolvedAt, "a recurrence after the silence ended must fire")
	assert.True(t, pending(id), "a recurrence must notify without waiting for the repeat interval")

	require.NoError(t, r.MarkNotified(ctx, id, now.Add(16*time.Minute)))
	fire(now.Add(20 * time.Minute))
	assert.False(t, pending(id), "refreshing a firing alert must preserve the repeat interval")
}

func TestAlertRepo_SilenceSuppressesLateNotification(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	for _, afterEnd := range []bool{false, true} {
		name := "during silence"
		if afterEnd {
			name = "after silence"
		}
		t.Run(name, func(t *testing.T) {
			rule := "late-notify-" + uuid.NewString()
			id, _, err := r.UpsertFiring(ctx, &models.Alert{
				Rule: rule, ScopeKey: "s", NodeID: &nodeID,
				Severity: models.AlertSeverityWarn, Message: "disk full",
			}, now)
			require.NoError(t, err)
			require.NoError(t, r.Silence(ctx, id, "noisy", now.Add(time.Minute)))

			if !afterEnd {
				require.NoError(t, r.MarkNotified(ctx, id, now))
			}
			n, err := r.MarkResolved(ctx, rule, nil, now.Add(5*time.Minute))
			require.NoError(t, err)
			assert.Zero(t, n)
			if afterEnd {
				require.NoError(t, r.MarkNotified(ctx, id, now))
			}

			got, err := r.FindByID(ctx, id)
			require.NoError(t, err)
			require.NotNil(t, got)
			require.NotNil(t, got.LastNotifiedAt)
			assert.Equal(t, now.Add(time.Minute), *got.LastNotifiedAt,
				"a delivery from an earlier tick must not undo silence suppression")
			assert.Equal(t, 1, got.NotifyCount)
			pending, err := r.ListPendingNotify(ctx, 24*time.Hour, now.Add(time.Hour))
			require.NoError(t, err)
			for _, a := range pending {
				assert.NotEqual(t, id, a.ID, "ending a silence must not send a resolution")
			}
		})
	}
}

func TestAlertRepo_MarkResolvedKeepsActiveSilences(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	rule := "mixed-resolve-" + uuid.NewString()
	ids := make(map[string]uuid.UUID)
	for _, scope := range []string{"keep-silenced", "end-silenced", "keep-firing", "end-firing", "resolved"} {
		id, _, err := r.UpsertFiring(ctx, &models.Alert{
			Rule: rule, ScopeKey: scope, NodeID: &nodeID,
			Severity: models.AlertSeverityWarn, Message: scope,
		}, now)
		require.NoError(t, err)
		ids[scope] = id
	}
	n, err := r.MarkResolved(ctx, rule,
		[]string{"keep-silenced", "end-silenced", "keep-firing", "end-firing"}, now.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)
	for _, scope := range []string{"keep-silenced", "end-silenced"} {
		require.NoError(t, r.Silence(ctx, ids[scope], "noisy", now.Add(time.Minute)))
	}
	n, err = r.MarkResolved(ctx, rule, []string{"keep-silenced", "keep-firing"}, now.Add(5*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "only newly resolved firing rows count")

	for _, tc := range []struct {
		scope    string
		silenced bool
		resolved time.Time
	}{
		{scope: "keep-silenced", silenced: true, resolved: now.Add(time.Minute)},
		{scope: "end-silenced", resolved: now.Add(time.Minute)},
		{scope: "keep-firing"},
		{scope: "end-firing", resolved: now.Add(5 * time.Minute)},
		{scope: "resolved", resolved: now.Add(time.Minute)},
	} {
		got, err := r.FindByID(ctx, ids[tc.scope])
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, tc.silenced, got.SilencedReason != nil, tc.scope)
		if tc.resolved.IsZero() {
			assert.Nil(t, got.ResolvedAt, tc.scope)
		} else {
			require.NotNil(t, got.ResolvedAt, tc.scope)
			assert.Equal(t, tc.resolved, *got.ResolvedAt, tc.scope)
		}
	}
	rows, err := r.ListPendingNotify(ctx, 24*time.Hour, now.Add(time.Hour))
	require.NoError(t, err)
	pending := make(map[uuid.UUID]bool)
	for _, a := range rows {
		pending[a.ID] = true
	}
	assert.False(t, pending[ids["keep-silenced"]])
	assert.False(t, pending[ids["end-silenced"]])
	assert.True(t, pending[ids["keep-firing"]])
	assert.True(t, pending[ids["end-firing"]])
	assert.True(t, pending[ids["resolved"]])

	n, err = r.MarkResolved(ctx, rule, []string{"keep-silenced", "keep-firing"}, now.Add(10*time.Minute))
	require.NoError(t, err)
	assert.Zero(t, n, "repeating the same resolution must change nothing")
}

func TestAlertRepo_MarkResolvedFailurePreservesSilence(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	r := repo.NewAlertRepo(db)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	rule := "cancel-resolve-" + uuid.NewString()
	ids := make(map[string]uuid.UUID)
	for _, scope := range []string{"silenced", "firing"} {
		id, _, err := r.UpsertFiring(ctx, &models.Alert{
			Rule: rule, ScopeKey: scope, NodeID: &nodeID,
			Severity: models.AlertSeverityWarn, Message: scope,
		}, now)
		require.NoError(t, err)
		ids[scope] = id
	}
	require.NoError(t, r.Silence(ctx, ids["silenced"], "noisy", now.Add(time.Minute)))

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	var lockedID uuid.UUID
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT id FROM alerts WHERE id = $1 FOR UPDATE`, ids["firing"]).Scan(&lockedID))
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	resolveCtx, cancelResolve := context.WithCancel(ctx)
	defer cancelResolve()
	done := make(chan error, 1)
	go func() {
		_, err := r.MarkResolved(resolveCtx, rule, nil, now.Add(5*time.Minute))
		done <- err
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
	cancelResolve()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-ctx.Done():
		t.Fatal("resolution did not stop after cancellation")
	}
	require.NoError(t, tx.Rollback())
	got, err := r.FindByID(ctx, ids["silenced"])
	require.NoError(t, err)
	require.NotNil(t, got)
	require.NotNil(t, got.SilencedReason, "a failed resolution must not commit only the silence change")
	assert.Equal(t, "noisy", *got.SilencedReason)
	got, err = r.FindByID(ctx, ids["firing"])
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Nil(t, got.ResolvedAt)
}

func TestAlertRepo_MarkResolvedWaitsForSilence(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	r := repo.NewAlertRepo(db)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	rule := "concurrent-silence-" + uuid.NewString()
	id, _, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: rule, ScopeKey: "s", NodeID: &nodeID,
		Severity: models.AlertSeverityWarn, Message: "disk full",
	}, now)
	require.NoError(t, err)

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.ExecContext(ctx, `UPDATE alerts
		SET resolved_at = $2, last_notified_at = $2, silenced_reason = 'noisy'
		WHERE id = $1`, id, now.Add(time.Minute))
	require.NoError(t, err)
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	type result struct {
		resolved int64
		err      error
	}
	done := make(chan result, 1)
	go func() {
		n, err := r.MarkResolved(ctx, rule, nil, now.Add(5*time.Minute))
		done <- result{resolved: n, err: err}
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	select {
	case got := <-done:
		require.NoError(t, got.err)
		assert.Zero(t, got.resolved, "a concurrent silence must not count as a normal resolution")
	case <-ctx.Done():
		t.Fatal("resolution did not finish after the silence committed")
	}
	got, err := r.FindByID(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Nil(t, got.SilencedReason, "a missing scope must end even a concurrent silence")
	require.NotNil(t, got.ResolvedAt)
	assert.Equal(t, now.Add(time.Minute), *got.ResolvedAt)
	require.NotNil(t, got.LastNotifiedAt)
	assert.Equal(t, *got.ResolvedAt, *got.LastNotifiedAt)
}

func TestAlertRepo_ListPendingNotify(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	r := repo.NewAlertRepo(db)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)

	// 1. Firing, never notified — should be due.
	idA, _, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "pn", ScopeKey: "a",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "a",
	}, now.Add(-30*time.Minute))
	require.NoError(t, err)

	// 2. Firing, notified 30m ago, ReNotifyAfter 24h — NOT due.
	idB, _, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "pn", ScopeKey: "b",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "b",
	}, now.Add(-30*time.Minute))
	require.NoError(t, err)
	require.NoError(t, r.MarkNotified(ctx, idB, now.Add(-30*time.Minute)))

	// 3. Resolved after last notify — should be due (resolution notification).
	idC, _, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "pn", ScopeKey: "c",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "c",
	}, now.Add(-2*time.Hour))
	require.NoError(t, err)
	require.NoError(t, r.MarkNotified(ctx, idC, now.Add(-2*time.Hour)))
	_, err = r.MarkResolved(ctx, "pn", []string{"a", "b"}, now.Add(-time.Hour))
	require.NoError(t, err)

	// 4. Silenced — last_notified_at = resolved_at suppresses the resolved notification.
	idD, _, err := r.UpsertFiring(ctx, &models.Alert{
		Rule: "pn", ScopeKey: "d",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "d",
	}, now.Add(-2*time.Hour))
	require.NoError(t, err)
	require.NoError(t, r.Silence(ctx, idD, "shut up", now.Add(-time.Hour)))

	pending, err := r.ListPendingNotify(ctx, 24*time.Hour, now)
	require.NoError(t, err)
	got := map[uuid.UUID]bool{}
	for _, a := range pending {
		got[a.ID] = true
	}
	assert.True(t, got[idA], "firing-never-notified must be pending")
	assert.False(t, got[idB], "firing-recently-notified must NOT be pending")
	assert.True(t, got[idC], "resolved-since-last-notify must be pending")
	assert.False(t, got[idD], "silenced row must NOT be pending")
}

func TestStaticStorageEscalation(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id, cleanup := createTestNode(t, db)
	defer cleanup()
	r := repo.NewAlertRepo(db)
	now := time.Now().UTC().Truncate(time.Microsecond)
	ctx := t.Context()
	fire := func(level int) *models.Alert {
		t.Helper()
		now = now.Add(time.Minute)
		metadata, err := json.Marshal(map[string]int{"threshold": level})
		require.NoError(t, err)
		severity := models.AlertSeverityWarn
		if level >= 80 {
			severity = models.AlertSeverityError
		}
		row, _, err := r.UpsertFiring(ctx, &models.Alert{Rule: "static_storage_capacity", NodeID: &id, ScopeKey: id.String() + ":homes", Message: "capacity", Severity: severity, Metadata: metadata}, now)
		require.NoError(t, err)
		got, err := r.FindByID(ctx, row)
		require.NoError(t, err)
		return got
	}
	a := fire(70)
	require.NoError(t, r.MarkNotified(ctx, a.ID, now))
	require.NotNil(t, fire(70).LastNotifiedAt)
	require.Nil(t, fire(80).LastNotifiedAt)
	require.NoError(t, r.MarkNotified(ctx, a.ID, now))
	require.NotNil(t, fire(80).LastNotifiedAt)
	require.Nil(t, fire(90).LastNotifiedAt)
	require.NoError(t, r.MarkNotified(ctx, a.ID, now))
	require.Nil(t, fire(95).LastNotifiedAt)
	require.NoError(t, r.MarkNotified(ctx, a.ID, now))
	require.NotNil(t, fire(90).LastNotifiedAt)
	unavailable := &models.Alert{
		Rule: "static_storage_capacity", NodeID: &id, ScopeKey: a.ScopeKey, Message: "unavailable",
		Severity: models.AlertSeverityError, Metadata: json.RawMessage(`{"unavailable":true}`),
	}
	_, _, err := r.UpsertFiring(ctx, unavailable, now)
	require.NoError(t, err)
	missing, err := r.FindByID(ctx, a.ID)
	require.NoError(t, err)
	require.Nil(t, missing.LastNotifiedAt)
	require.NoError(t, r.MarkNotified(ctx, a.ID, now))
	_, _, err = r.UpsertFiring(ctx, unavailable, now)
	require.NoError(t, err)
	missing, err = r.FindByID(ctx, a.ID)
	require.NoError(t, err)
	require.NotNil(t, missing.LastNotifiedAt)
	require.NotNil(t, fire(70).LastNotifiedAt)
	require.NoError(t, r.Silence(ctx, a.ID, "maintenance", now))
	require.NotNil(t, fire(95).ResolvedAt)
	require.NotNil(t, fire(95).LastNotifiedAt)
}

func TestStaticStorageDashboardPriority(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	id, cleanup := createTestNode(t, db)
	defer cleanup()
	r := repo.NewAlertRepo(db)
	now := time.Now()
	for i, level := range []int{95, 90, 80, 70} {
		metadata, err := json.Marshal(map[string]int{"threshold": level})
		require.NoError(t, err)
		_, _, err = r.UpsertFiring(t.Context(), &models.Alert{Rule: "static_storage_capacity", NodeID: &id, ScopeKey: id.String() + ":" + []string{"system", "homes", "releases", "uploads"}[i], Message: "capacity", Severity: models.AlertSeverityWarn, Metadata: metadata}, now.Add(time.Duration(i)*time.Minute))
		require.NoError(t, err)
	}
	rows, count, err := r.List(t.Context(), repo.AlertFilter{NodeID: id, Rule: "static_storage_capacity", State: models.AlertStateFiring, Limit: 1})
	require.NoError(t, err)
	require.Equal(t, 4, count)
	require.Len(t, rows, 1)
	require.JSONEq(t, `{"threshold":95}`, string(rows[0].Metadata))
}
