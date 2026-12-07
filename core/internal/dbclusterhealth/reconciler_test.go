package dbclusterhealth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type writeCall struct {
	clusterID uuid.UUID
	nodeID    uuid.UUID
	health    repo.MemberHealth
}

// fixtureDeps builds ReconcilerDeps with in-memory fakes. pollByURL maps
// a member rest_url to either a status slice or an error.
func fixtureDeps(clusters []models.DbCluster, members map[uuid.UUID][]models.DbClusterMember,
	pollByURL map[string]pollResult, now time.Time, writes *[]writeCall, writeErr error) ReconcilerDeps {
	return ReconcilerDeps{
		ListActive: func(ctx context.Context) ([]models.DbCluster, error) { return clusters, nil },
		ListMembers: func(ctx context.Context, id uuid.UUID) ([]models.DbClusterMember, error) {
			return members[id], nil
		},
		Poll: func(ctx context.Context, restURL string) ([]MemberStatus, error) {
			pr, ok := pollByURL[restURL]
			if !ok {
				return nil, errors.New("unreachable")
			}
			return pr.status, pr.err
		},
		Write: func(ctx context.Context, clusterID, nodeID uuid.UUID, h repo.MemberHealth) error {
			*writes = append(*writes, writeCall{clusterID, nodeID, h})
			return writeErr
		},
		Interval: time.Minute,
		nowFn:    func() time.Time { return now },
	}
}

type pollResult struct {
	status []MemberStatus
	err    error
}

func TestReconcile_CachesFoldedRolesAndLag(t *testing.T) {
	clusterID := uuid.New()
	leaderNode, replicaNode, syncNode := uuid.New(), uuid.New(), uuid.New()
	members := map[uuid.UUID][]models.DbClusterMember{
		clusterID: {
			{ClusterID: clusterID, NodeID: leaderNode, PatroniName: "pg1", RestURL: "http://1:8008"},
			{ClusterID: clusterID, NodeID: replicaNode, PatroniName: "pg2", RestURL: "http://2:8008"},
			{ClusterID: clusterID, NodeID: syncNode, PatroniName: "pg3", RestURL: "http://3:8008"},
		},
	}
	lag := int64(4096)
	// First member's poll returns the full cluster view.
	poll := map[string]pollResult{
		"http://1:8008": {status: []MemberStatus{
			{Name: "pg1", Role: "leader", State: "running", LagBytes: ptr(int64(0))},
			{Name: "pg2", Role: "replica", State: "streaming", LagBytes: &lag},
			{Name: "pg3", Role: "sync_standby", State: "streaming", LagBytes: nil},
		}},
	}
	now := time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)
	var writes []writeCall
	deps := fixtureDeps([]models.DbCluster{{ID: clusterID, Name: "ha1"}}, members, poll, now, &writes, nil)
	rec, err := NewReconciler(deps)
	if err != nil {
		t.Fatalf("new reconciler: %v", err)
	}
	if err := rec.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if len(writes) != 3 {
		t.Fatalf("want 3 writes, got %d", len(writes))
	}
	byNode := map[uuid.UUID]repo.MemberHealth{}
	for _, w := range writes {
		if w.clusterID != clusterID {
			t.Fatalf("wrong cluster id in write: %v", w.clusterID)
		}
		if !w.health.SeenAt.Equal(now) {
			t.Fatalf("SeenAt = %v, want injected now %v", w.health.SeenAt, now)
		}
		byNode[w.nodeID] = w.health
	}
	if byNode[leaderNode].Role != models.DbClusterMemberRoleLeader {
		t.Fatalf("leader role = %q", byNode[leaderNode].Role)
	}
	if byNode[replicaNode].Role != models.DbClusterMemberRoleReplica || *byNode[replicaNode].LagBytes != 4096 {
		t.Fatalf("replica wrong: %+v", byNode[replicaNode])
	}
	// sync_standby must fold to replica, lag stays nil.
	if byNode[syncNode].Role != models.DbClusterMemberRoleReplica || byNode[syncNode].LagBytes != nil {
		t.Fatalf("sync_standby fold wrong: %+v", byNode[syncNode])
	}
}

func TestReconcile_FailsOverToReachableMember(t *testing.T) {
	clusterID := uuid.New()
	n1, n2 := uuid.New(), uuid.New()
	members := map[uuid.UUID][]models.DbClusterMember{
		clusterID: {
			{ClusterID: clusterID, NodeID: n1, PatroniName: "pg1", RestURL: "http://down:8008"},
			{ClusterID: clusterID, NodeID: n2, PatroniName: "pg2", RestURL: "http://up:8008"},
		},
	}
	poll := map[string]pollResult{
		"http://down:8008": {err: errors.New("connection refused")},
		"http://up:8008": {status: []MemberStatus{
			{Name: "pg1", Role: "replica", State: "stopped"},
			{Name: "pg2", Role: "leader", State: "running", LagBytes: ptr(int64(0))},
		}},
	}
	now := time.Date(2026, 6, 7, 12, 0, 0, 0, time.UTC)
	var writes []writeCall
	deps := fixtureDeps([]models.DbCluster{{ID: clusterID, Name: "ha1"}}, members, poll, now, &writes, nil)
	rec, _ := NewReconciler(deps)
	if err := rec.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	// Even though pg1's own endpoint is down, the reachable pg2 reports
	// the whole cluster, so both members get updated.
	if len(writes) != 2 {
		t.Fatalf("want 2 writes via failover, got %d", len(writes))
	}
}

func TestReconcile_AllMembersUnreachable_NoWrites(t *testing.T) {
	clusterID := uuid.New()
	members := map[uuid.UUID][]models.DbClusterMember{
		clusterID: {{ClusterID: clusterID, NodeID: uuid.New(), PatroniName: "pg1", RestURL: "http://x:8008"}},
	}
	poll := map[string]pollResult{"http://x:8008": {err: errors.New("down")}}
	var writes []writeCall
	deps := fixtureDeps([]models.DbCluster{{ID: clusterID, Name: "ha1"}}, members,
		poll, time.Now(), &writes, nil)
	rec, _ := NewReconciler(deps)
	if err := rec.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(writes) != 0 {
		t.Fatalf("unreachable cluster must produce no writes, got %d", len(writes))
	}
}

func TestReconcile_MemberMissingFromPatroniViewSkipped(t *testing.T) {
	clusterID := uuid.New()
	known, ghost := uuid.New(), uuid.New()
	members := map[uuid.UUID][]models.DbClusterMember{
		clusterID: {
			{ClusterID: clusterID, NodeID: known, PatroniName: "pg1", RestURL: "http://1:8008"},
			{ClusterID: clusterID, NodeID: ghost, PatroniName: "pg-renamed", RestURL: "http://2:8008"},
		},
	}
	poll := map[string]pollResult{
		"http://1:8008": {status: []MemberStatus{{Name: "pg1", Role: "leader", State: "running"}}},
	}
	var writes []writeCall
	deps := fixtureDeps([]models.DbCluster{{ID: clusterID, Name: "ha1"}}, members,
		poll, time.Now(), &writes, nil)
	rec, _ := NewReconciler(deps)
	if err := rec.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(writes) != 1 || writes[0].nodeID != known {
		t.Fatalf("only the member present in patroni view should be written, got %+v", writes)
	}
}

func TestNewReconciler_ValidatesDeps(t *testing.T) {
	_, err := NewReconciler(ReconcilerDeps{Interval: time.Minute})
	if err == nil {
		t.Fatal("expected error when required deps missing")
	}
	good := fixtureDeps(nil, nil, nil, time.Now(), &[]writeCall{}, nil)
	good.Interval = 0
	if _, err := NewReconciler(good); err == nil {
		t.Fatal("expected error on non-positive interval")
	}
}

func ptr[T any](v T) *T { return &v }
