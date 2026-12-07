package repo_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func clusterStateDB(t *testing.T) (*sql.DB, *repo.DNSClusterStateRepo, uuid.UUID) {
	t.Helper()
	db := tsigDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	return db, repo.NewDNSClusterStateRepo(db, testKeyring()), nodeID
}

func dirtyRevisions(t *testing.T, db *sql.DB, nodeID uuid.UUID) (dirty, reconciled int64, due time.Duration) {
	t.Helper()
	var secs float64
	require.NoError(t, db.QueryRow(`SELECT dirty_revision, reconciled_revision,
		EXTRACT(EPOCH FROM next_attempt_at - NOW()) FROM dns_cluster_node_state WHERE node_id = $1`, nodeID).
		Scan(&dirty, &reconciled, &secs))
	return dirty, reconciled, time.Duration(secs * float64(time.Second))
}

func TestDNSClusterStateMarksFoldAndCoalesce(t *testing.T) {
	db, r, nodeID := clusterStateDB(t)
	ctx := t.Context()
	// Start clean: earlier marks for every node may still be in the inbox.
	require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
	require.NoError(t, r.FoldMarks(ctx))
	_, err := db.Exec(`UPDATE dns_cluster_node_state SET reconciled_revision = dirty_revision WHERE node_id = $1`, nodeID)
	require.NoError(t, err)
	base, _, _ := dirtyRevisions(t, db, nodeID)

	for range 10 {
		require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
	}
	require.NoError(t, r.FoldMarks(ctx))
	dirty, reconciled, due := dirtyRevisions(t, db, nodeID)
	assert.Equal(t, base+1, dirty, "one fold of a burst is one revision")
	assert.Equal(t, base, reconciled)
	assert.InDelta(t, 2*time.Second, due, float64(500*time.Millisecond), "due two seconds after the first mark")

	// A later mark while still dirty never pushes the attempt back.
	time.Sleep(300 * time.Millisecond)
	require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
	require.NoError(t, r.FoldMarks(ctx))
	_, _, later := dirtyRevisions(t, db, nodeID)
	assert.LessOrEqual(t, later, due)

	// Marking every node reaches this one too, in the marking transaction.
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, repo.MarkDNSClusterAllDirty(ctx, tx))
	require.NoError(t, tx.Rollback())
	require.NoError(t, r.FoldMarks(ctx))
	dirty, _, _ = dirtyRevisions(t, db, nodeID)
	assert.Equal(t, base+2, dirty, "a rolled back mark is no mark")
	require.NoError(t, repo.MarkDNSClusterAllDirty(ctx, db))
	require.NoError(t, r.FoldMarks(ctx))
	dirty, _, _ = dirtyRevisions(t, db, nodeID)
	assert.Equal(t, base+3, dirty)
}

// Source mutations mark every node in their own transaction.
func TestDNSClusterStateTriggersMarkInSourceTransaction(t *testing.T) {
	db, r, nodeID := clusterStateDB(t)
	ctx := t.Context()
	require.NoError(t, r.FoldMarks(ctx))
	dirty := func() int64 {
		require.NoError(t, r.FoldMarks(ctx))
		d, _, _ := dirtyRevisions(t, db, nodeID)
		return d
	}
	_, err := db.Exec(`INSERT INTO dns_cluster_node_state (node_id) VALUES ($1) ON CONFLICT DO NOTHING`, nodeID)
	require.NoError(t, err)
	start := dirty()

	_, err = db.Exec(`UPDATE nodes SET ipv6_address = '2001:db8::99' WHERE id = $1`, nodeID)
	require.NoError(t, err)
	assert.Equal(t, start+1, dirty(), "address change")
	_, err = db.Exec(`UPDATE nodes SET status = status WHERE id = $1`, nodeID)
	require.NoError(t, err)
	assert.Equal(t, start+1, dirty(), "unrelated node update")

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = tx.Exec(`UPDATE nodes SET dns_enabled = NOT dns_enabled WHERE id = $1`, nodeID)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback())
	assert.Equal(t, start+1, dirty(), "a rolled back change leaves no mark")
}

func TestDNSClusterStateClaimFencing(t *testing.T) {
	_, r, nodeID := clusterStateDB(t)
	ctx := t.Context()

	first, err := r.Claim(ctx, nodeID, 300*time.Millisecond)
	require.NoError(t, err)
	require.NotNil(t, first)
	held, err := r.Claim(ctx, nodeID, time.Minute)
	require.NoError(t, err)
	assert.Nil(t, held, "a held node is not claimed twice")

	time.Sleep(400 * time.Millisecond)
	second, err := r.Claim(ctx, nodeID, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, second, "an expired lease is reclaimed")

	err = r.Record(ctx, first, repo.DNSClusterOutcome{State: repo.DNSClusterStateApplied})
	require.ErrorIs(t, err, repo.ErrDNSClusterLeaseLost)
	require.ErrorIs(t, err, repo.ErrJobNotRunning, "keepAlive stops the stale worker")
	require.ErrorIs(t, r.RefreshLease(ctx, first, time.Minute), repo.ErrDNSClusterLeaseLost)
	require.ErrorIs(t, r.SaveDesired(ctx, first, 1, bytes.Repeat([]byte{1}, 32), []byte("x"), false), repo.ErrDNSClusterLeaseLost)
	require.NoError(t, r.Release(ctx, first), "a stale release is a no-op")

	require.NoError(t, r.Record(ctx, second, repo.DNSClusterOutcome{State: repo.DNSClusterStateWaiting, Reason: "ok"}))
	st, err := r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, "ok", st.LastReason)
}

func TestDNSClusterStateConcurrentClaimsOneWinner(t *testing.T) {
	db, r, nodeID := clusterStateDB(t)
	ctx := t.Context()
	require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
	require.NoError(t, r.FoldMarks(ctx))
	_, err := db.Exec(`UPDATE dns_cluster_node_state SET next_attempt_at = NOW() WHERE node_id = $1`, nodeID)
	require.NoError(t, err)

	var (
		mu  sync.Mutex
		won int
		wg  sync.WaitGroup
	)
	for range 8 {
		wg.Go(func() {
			claims, err := r.ClaimDue(ctx, time.Minute, 100)
			assert.NoError(t, err)
			for _, c := range claims {
				if c.State.NodeID == nodeID {
					mu.Lock()
					won++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	assert.Equal(t, 1, won)
}

func TestDNSClusterStateSealsRequestAndClearsCapturedRevision(t *testing.T) {
	db, r, nodeID := clusterStateDB(t)
	ctx := t.Context()
	require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
	require.NoError(t, r.FoldMarks(ctx))
	c, err := r.Claim(ctx, nodeID, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, c)

	// A trigger arriving after the claim stays dirty.
	require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
	require.NoError(t, r.FoldMarks(ctx))

	request := []byte("secret-bearing request bytes")
	digest := bytes.Repeat([]byte{7}, 32)
	require.NoError(t, r.SaveDesired(ctx, c, 1, digest, request, true))
	var sealed []byte
	require.NoError(t, db.QueryRow(`SELECT desired_request_enc FROM dns_cluster_node_state WHERE node_id = $1`, nodeID).Scan(&sealed))
	assert.False(t, bytes.Contains(sealed, request), "stored request is sealed")

	st, err := r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, request, st.DesiredRequest)
	assert.Equal(t, repo.DNSClusterStateSending, st.LastState)
	assert.True(t, st.Dirty(), "only the captured revision is cleared")
	assert.Equal(t, int64(2), st.DirtyRevision)
	assert.Equal(t, int64(1), st.ReconciledRevision)

	counts := [3]int64{4, 2, 1}
	require.NoError(t, r.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateConflicts, Applied: true,
		Counts: &counts, Conflicts: []repo.DNSClusterConflict{{Zone: "a.example.com", Reason: "local primary"}},
		Retry: 4 * time.Second}))
	st, err = r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), st.AppliedGeneration)
	assert.Equal(t, request, st.AppliedRequest, "the applied request is kept for the expansion gate")
	require.NotNil(t, st.AppliedAt)
	firstApplied := *st.AppliedAt
	var appliedSealed []byte
	require.NoError(t, db.QueryRow(`SELECT applied_request_enc FROM dns_cluster_node_state WHERE node_id = $1`, nodeID).Scan(&appliedSealed))
	assert.False(t, bytes.Contains(appliedSealed, request), "applied request is sealed")

	assert.Equal(t, []repo.DNSClusterConflict{{Zone: "a.example.com", Reason: "local primary"}}, st.Conflicts)
	assert.Equal(t, 1, st.Attempts)
	assert.InDelta(t, float64(4*time.Second), float64(time.Until(st.NextAttemptAt)), float64(time.Second))
	// A later result for the same generation keeps the first applied time.
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, r.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateApplied, Applied: true, Counts: &counts}))
	st, err = r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, firstApplied, *st.AppliedAt)

	// The row opens only with the panel keyring.
	other := mustKeyring("ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100")
	_, err = repo.NewDNSClusterStateRepo(db, other).Get(ctx, nodeID)
	require.Error(t, err)
	assert.False(t, errors.Is(err, sql.ErrNoRows))
}

// Approving a pin marks every node in the approval's transaction: peers
// carry the pin in their snapshots.
func TestDNSClusterPinApprovalMarksEveryNode(t *testing.T) {
	db, r, nodeID := clusterStateDB(t)
	peer, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)
	ctx := t.Context()
	pin, next := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	_, err := db.Exec(`INSERT INTO node_dns_identity (node_id, reported_pin, approved_pin, pending_pin) VALUES ($1, $3, $2, $3)`,
		nodeID, pin, next)
	require.NoError(t, err)
	require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, peer))
	require.NoError(t, r.FoldMarks(ctx))
	before, _, _ := dirtyRevisions(t, db, peer)

	ids := repo.NewNodeDNSIdentityRepo(db).WithReconcileTrigger(repo.MarkDNSClusterPinChanged)
	require.ErrorIs(t, ids.ApprovePendingPin(ctx, nodeID, uuid.New(), pin), repo.ErrDNSPinNotPending)
	require.NoError(t, r.FoldMarks(ctx))
	after, _, _ := dirtyRevisions(t, db, peer)
	assert.Equal(t, before, after, "a refused approval marks nothing")

	var admin uuid.UUID
	require.NoError(t, db.QueryRow(`INSERT INTO users (username, email, password_hash, role) VALUES ($1, $1, 'x', 'owner') RETURNING id`,
		"pin-"+uuid.NewString()).Scan(&admin))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, admin) })
	require.NoError(t, ids.ApprovePendingPin(ctx, nodeID, admin, next))
	require.NoError(t, r.FoldMarks(ctx))
	after, _, _ = dirtyRevisions(t, db, peer)
	assert.Equal(t, before+1, after, "the peer rebuilds with the new pin")
}

func TestDNSClusterStateUncountedRetryKeepsAttempts(t *testing.T) {
	db, r, nodeID := clusterStateDB(t)
	ctx := t.Context()
	c, err := r.Claim(ctx, nodeID, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, c)
	for range 2 {
		require.NoError(t, r.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateWaiting, Retry: time.Minute}))
	}
	require.NoError(t, r.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateWaiting,
		Reason: "moved", Retry: 2 * time.Second, Uncounted: true}))
	assert.Equal(t, 2, c.State.Attempts)
	st, err := r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, 2, st.Attempts, "an uncounted retry neither raises nor resets attempts")
	_, _, due := dirtyRevisions(t, db, nodeID)
	assert.InDelta(t, 2*time.Second, due, float64(time.Second), "due after Retry, not the backoff")
}

// A rejection parks the node until a heartbeat from another agent version
// arrives; the revive makes the stored generation due again.
func TestDNSClusterStateReviveRejected(t *testing.T) {
	db, r, nodeID := clusterStateDB(t)
	ctx := t.Context()
	health := func(version string) {
		_, err := db.Exec(`INSERT INTO node_health (node_id, received_at, agent_version, capabilities)
			VALUES ($1, NOW(), $2, ARRAY[$3]) ON CONFLICT (node_id) DO UPDATE SET agent_version = EXCLUDED.agent_version`,
			nodeID, version, models.DNSClusterCapability)
		require.NoError(t, err)
	}
	c, err := r.Claim(ctx, nodeID, time.Minute)
	require.NoError(t, err)
	require.NoError(t, r.SaveDesired(ctx, c, 1, bytes.Repeat([]byte{7}, 32), []byte("request"), false))
	require.NoError(t, r.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateRejected,
		Reason: "agent rejected the snapshot: bad", IncompatibleVersion: "1.0.0"}))
	require.NoError(t, r.Release(ctx, c))
	before, _, _ := dirtyRevisions(t, db, nodeID)

	health("1.0.0")
	require.NoError(t, r.ReviveIncompatible(ctx))
	st, err := r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, repo.DNSClusterStateRejected, st.LastState, "the version that rejected stays parked")
	assert.Equal(t, "1.0.0", st.IncompatibleVersion)

	health("1.1.0")
	require.NoError(t, r.ReviveIncompatible(ctx))
	st, err = r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.Equal(t, repo.DNSClusterStateWaiting, st.LastState)
	assert.Empty(t, st.IncompatibleVersion)
	assert.False(t, st.Incompatible)
	assert.Equal(t, int64(1), st.DesiredGeneration, "the stored generation is kept")
	assert.Equal(t, []byte("request"), st.DesiredRequest)
	after, _, due := dirtyRevisions(t, db, nodeID)
	assert.Equal(t, before+1, after)
	assert.LessOrEqual(t, due, time.Duration(0))
}

// An incompatible primary and the publisher rebuild wake commit together.
// A failed wake must leave the primary retryable, not parked forever.
func TestDNSClusterIncompatibleMarksAtomically(t *testing.T) {
	db, r, nodeID := clusterStateDB(t)
	ctx := t.Context()
	claim, err := r.Claim(ctx, nodeID, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	t.Cleanup(func() { assert.NoError(t, r.Release(context.Background(), claim)) })
	outcome := repo.DNSClusterOutcome{State: repo.DNSClusterStateSending,
		Incompatible: true, IncompatibleVersion: "1.1.0"}

	lock, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer lock.Rollback() //nolint:errcheck
	_, err = lock.ExecContext(ctx, `LOCK dns_cluster_dirty_marks IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	limited, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	err = r.Record(limited, claim, outcome)
	assert.Error(t, err, "record must wait for its wake to be persisted")
	require.NoError(t, lock.Rollback())
	stored, err := r.Get(ctx, nodeID)
	require.NoError(t, err)
	assert.False(t, stored.Incompatible, "a failed wake rolls back the incompatible flag")
	assert.False(t, claim.State.Incompatible)

	var before, after int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_cluster_dirty_marks WHERE node_id IS NULL`).Scan(&before))
	require.NoError(t, r.Record(ctx, claim, outcome))
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_cluster_dirty_marks WHERE node_id IS NULL`).Scan(&after))
	assert.Equal(t, before+1, after, "publishers rebuild after the primary becomes ineligible")
	assert.True(t, claim.State.Incompatible)
}
