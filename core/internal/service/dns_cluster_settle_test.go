package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/alerts"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// Matching snapshot content must not erase evidence of an unresolved problem.
func TestDNSClusterSettlePreservesProblems(t *testing.T) {
	for _, tc := range []struct {
		name         string
		state        string
		conflicts    uint32
		failed       uint32
		incompatible bool
		drift        bool
		retry        bool
	}{
		{name: "applied conflicts", state: repo.DNSClusterStateApplied, conflicts: 1},
		{name: "applied failed zones", state: repo.DNSClusterStateApplied, failed: 1},
		{name: "rejected", state: repo.DNSClusterStateRejected},
		{name: "incompatible", state: repo.DNSClusterStateApplied, incompatible: true},
		{name: "conflicts", state: repo.DNSClusterStateConflicts, conflicts: 1, retry: true},
		{name: "drift", state: repo.DNSClusterStateApplied, drift: true, retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := clusterTestDB(t)
			p1, p2, members := twoPublishers(t, db)
			h := newClusterHarness(t, db, members, p1, p2)
			ctx := t.Context()
			require.NoError(t, h.r.ReconcileNode(ctx, p1))
			const reason = "unresolved agent problem"
			_, err := db.Exec(`UPDATE dns_cluster_node_state SET last_state = $2, last_reason = $3,
				attempts = 2, conflict_count = $4, failed_zones = $5, incompatible = $6 WHERE node_id = $1`,
				p1, tc.state, reason, tc.conflicts, tc.failed, tc.incompatible)
			require.NoError(t, err)
			if tc.drift {
				_, err = db.Exec(`UPDATE node_dns_identity SET applied_generation = 0,
					reported_at = NOW() + interval '1 second' WHERE node_id = $1`, p1)
				require.NoError(t, err)
			}
			var since time.Time
			require.NoError(t, db.QueryRow(`SELECT problem_since FROM dns_cluster_node_state WHERE node_id = $1`, p1).Scan(&since))
			h.stubs[p1].set(func(s *clusterStub) {
				s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
					return &agentv1.ApplyDNSClusterResponse{Generation: req.GetGeneration(),
						State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_FAILED, Reason: reason,
						ConflictCount: tc.conflicts, FailedZones: tc.failed}, nil
				}
			})
			require.NoError(t, h.r.ReconcileNode(ctx, p1))
			st := clusterState(t, db, p1)
			attempts, calls, state := 2, 1, tc.state
			if tc.retry {
				attempts, calls, state = 3, 2, repo.DNSClusterStateFailed
			}
			assert.Equal(t, state, st.LastState)
			assert.Equal(t, reason, st.LastReason)
			assert.Equal(t, attempts, st.Attempts)
			assert.Equal(t, int64(tc.conflicts), st.ConflictCount)
			assert.Equal(t, int64(tc.failed), st.FailedZones)
			assert.Len(t, h.stubs[p1].applied(), calls)
			report, err := NewDNSClusterHealthService(db, clusterTestKeyring(t), h.r.agent, nil).Report(ctx)
			require.NoError(t, err)
			assert.Equal(t, reason, report.Apply[p1].Reason)
			assert.Equal(t, attempts, report.Apply[p1].Attempts)
			problems, err := alerts.NewDNSClusterAdapter(db).DNSClusterNodeProblems(ctx)
			require.NoError(t, err)
			found := false
			for _, problem := range problems {
				if problem.NodeID == p1 {
					found = true
					assert.Equal(t, reason, problem.ApplyReason)
					assert.Equal(t, attempts, problem.Attempts)
					require.NotNil(t, problem.ProblemSince)
					assert.True(t, since.Equal(*problem.ProblemSince), "the original alert age survives")
				}
			}
			assert.True(t, found, "the unresolved problem remains visible to alerts")
		})
	}
}
