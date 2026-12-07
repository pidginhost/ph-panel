package repo_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDNSClusterSettleAppliedPreservesClaimBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name      string
		conflicts int64
		failed    int64
	}{
		{name: "resolved wait"},
		{name: "conflicts", conflicts: 1},
		{name: "failed zones", failed: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, r, nodeID := clusterStateDB(t)
			ctx := t.Context()
			require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
			require.NoError(t, r.FoldMarks(ctx))
			claim, err := r.Claim(ctx, nodeID, time.Minute)
			require.NoError(t, err)
			require.NotNil(t, claim)
			require.NoError(t, r.SaveDesired(ctx, claim, 1, bytes.Repeat([]byte{1}, 32), []byte("request"), true))
			require.NoError(t, r.Record(ctx, claim, repo.DNSClusterOutcome{
				State: repo.DNSClusterStateApplied, Applied: true, Reason: "pending problem",
				Counts: &[3]int64{2, tc.conflicts, tc.failed}, Retry: time.Minute,
			}))
			require.NoError(t, r.Release(ctx, claim))
			require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
			require.NoError(t, r.FoldMarks(ctx))
			claim, err = r.Claim(ctx, nodeID, time.Minute)
			require.NoError(t, err)
			require.NotNil(t, claim)
			require.True(t, claim.State.Dirty())
			before, err := r.Get(ctx, nodeID)
			require.NoError(t, err)
			// A later trigger must survive settlement of the captured view.
			require.NoError(t, repo.MarkDNSClusterNodeDirty(ctx, db, nodeID))
			require.NoError(t, r.FoldMarks(ctx))
			require.NoError(t, r.SettleApplied(ctx, claim))
			after, err := r.Get(ctx, nodeID)
			require.NoError(t, err)
			assert.True(t, after.Dirty())
			assert.False(t, claim.State.Dirty())
			assert.Equal(t, claim.State.DirtyRevision, after.ReconciledRevision)
			if tc.conflicts == 0 && tc.failed == 0 {
				assert.Empty(t, after.LastReason)
				assert.Zero(t, after.Attempts)
			} else {
				assert.Equal(t, before.LastReason, after.LastReason)
				assert.Equal(t, before.Attempts, after.Attempts)
			}
			assert.Equal(t, after.LastReason, claim.State.LastReason)
			assert.Equal(t, after.Attempts, claim.State.Attempts)
			assert.Equal(t, before.AppliedAt, after.AppliedAt)
			assert.Equal(t, before.LastResultAt, after.LastResultAt)
			assert.Equal(t, before.AppliedGeneration, after.AppliedGeneration)
			assert.Equal(t, before.AppliedDigest, after.AppliedDigest)
			assert.Equal(t, before.AppliedZones, after.AppliedZones)
			assert.Equal(t, tc.conflicts, after.ConflictCount)
			assert.Equal(t, tc.failed, after.FailedZones)

			require.NoError(t, r.Release(ctx, claim))
			next, err := r.Claim(ctx, nodeID, time.Minute)
			require.NoError(t, err)
			require.NotNil(t, next)
			require.NoError(t, r.Record(ctx, next, repo.DNSClusterOutcome{
				State: repo.DNSClusterStateFailed, Reason: "new problem", Retry: time.Minute,
			}))
			stale := claim.State
			require.ErrorIs(t, r.SettleApplied(ctx, claim), repo.ErrDNSClusterLeaseLost)
			assert.Equal(t, stale, claim.State, "a refused write does not mutate the claim")
			after, err = r.Get(ctx, nodeID)
			require.NoError(t, err)
			assert.Equal(t, "new problem", after.LastReason)
			assert.Equal(t, next.State.Attempts, after.Attempts)
			require.NoError(t, r.Release(ctx, next))
		})
	}
}
