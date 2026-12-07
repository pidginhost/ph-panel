package repo_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestDbClusterRepo_UpdateMemberHealth(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("ha-health-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()

	nodeID, cleanupNode := createTestNode(t, db)
	defer cleanupNode()
	enableNodeDatabaseEngine(t, db, nodeID, c.Engine)
	if err := r.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID:   c.ID,
		NodeID:      nodeID,
		PatroniName: "pg1",
		RestURL:     "http://10.0.0.11:8008",
		Role:        models.DbClusterMemberRoleReplica,
	}); err != nil {
		t.Fatalf("add member: %v", err)
	}

	// A never-polled member must carry NULL health (rendered "unknown").
	members, err := r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	if len(members) != 1 {
		t.Fatalf("want 1 member, got %d", len(members))
	}
	if members[0].State != nil || members[0].LagBytes != nil || members[0].LastSeenAt != nil {
		t.Fatalf("fresh member must have nil health, got state=%v lag=%v seen=%v",
			members[0].State, members[0].LagBytes, members[0].LastSeenAt)
	}

	// First poll: leader, running, lag 2048.
	lag := int64(2048)
	seen := time.Now().UTC().Truncate(time.Second)
	if err := r.UpdateMemberHealth(t.Context(), c.ID, nodeID, repo.MemberHealth{
		Role: models.DbClusterMemberRoleLeader, State: "running", LagBytes: &lag, SeenAt: seen,
	}); err != nil {
		t.Fatalf("update member health: %v", err)
	}
	members, err = r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members after first health update: %v", err)
	}
	got := members[0]
	if got.Role != models.DbClusterMemberRoleLeader {
		t.Fatalf("role = %q, want leader", got.Role)
	}
	if got.State == nil || *got.State != "running" {
		t.Fatalf("state = %v, want running", got.State)
	}
	if got.LagBytes == nil || *got.LagBytes != 2048 {
		t.Fatalf("lag = %v, want 2048", got.LagBytes)
	}
	if got.LastSeenAt == nil || !got.LastSeenAt.Equal(seen) {
		t.Fatalf("last_seen = %v, want %v", got.LastSeenAt, seen)
	}

	if _, err := db.Exec(
		`UPDATE db_cluster_members
		    SET lag_bytes = -1
		  WHERE cluster_id = $1 AND node_id = $2`,
		c.ID, nodeID,
	); err == nil {
		t.Fatal("database constraint should reject negative lag")
	}
	members, err = r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members after invalid direct lag update: %v", err)
	}
	got = members[0]
	if got.LagBytes == nil || *got.LagBytes != 2048 {
		t.Fatalf("invalid direct update changed lag to %v", got.LagBytes)
	}

	// Invalid lag must be rejected before mutating the cached row.
	badLag := int64(-1)
	if err := r.UpdateMemberHealth(t.Context(), c.ID, nodeID, repo.MemberHealth{
		Role: models.DbClusterMemberRoleReplica, State: "streaming", LagBytes: &badLag, SeenAt: seen.Add(time.Second),
	}); err == nil {
		t.Fatal("negative lag should fail")
	}
	members, err = r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members after invalid health update: %v", err)
	}
	got = members[0]
	if got.Role != models.DbClusterMemberRoleLeader {
		t.Fatalf("invalid update changed role to %q", got.Role)
	}
	if got.LagBytes == nil || *got.LagBytes != 2048 {
		t.Fatalf("invalid update changed lag to %v", got.LagBytes)
	}

	// Re-poll with nil lag must clear it back to NULL (unknown).
	if err := r.UpdateMemberHealth(t.Context(), c.ID, nodeID, repo.MemberHealth{
		Role: models.DbClusterMemberRoleReplica, State: "streaming", LagBytes: nil, SeenAt: seen,
	}); err != nil {
		t.Fatalf("re-poll: %v", err)
	}
	members, err = r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members after nil lag health update: %v", err)
	}
	if members[0].LagBytes != nil {
		t.Fatalf("lag should be NULL after nil update, got %v", *members[0].LagBytes)
	}
	if members[0].State == nil || *members[0].State != "streaming" {
		t.Fatalf("state = %v, want streaming", members[0].State)
	}

	// Unknown member -> ErrNoRows.
	if err := r.UpdateMemberHealth(t.Context(), c.ID, uuid.New(), repo.MemberHealth{
		Role: models.DbClusterMemberRoleReplica, SeenAt: seen,
	}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown member: want ErrNoRows, got %v", err)
	}
}
