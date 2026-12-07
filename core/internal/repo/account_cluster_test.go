package repo_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestAccountRepo_DbClusterIDRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	cr := repo.NewDbClusterRepo(db)
	cluster := newTestCluster("ha-acct-" + uuid.NewString()[:8])
	if err := cr.Create(t.Context(), cluster); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()

	ownerID := uuid.New()
	userID := uuid.New()
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@c.test"); err != nil {
		t.Fatalf("seed owner: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`, userID, "u-"+uuid.NewString()[:8], "u-"+uuid.NewString()[:8]+"@c.test"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID) }()

	ar := repo.NewAccountRepo(db)
	acct := &models.Account{
		UserID:      userID,
		ResellerID:  ownerID,
		MainDomain:  "c-" + uuid.NewString()[:8] + ".test",
		HomeDir:     "/home/x",
		Status:      models.StatusActive,
		DbClusterID: &cluster.ID,
	}
	if err := ar.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM accounts WHERE id = $1", acct.ID) }()

	got, err := ar.FindByID(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("find account: %v", err)
	}
	if got == nil || got.DbClusterID == nil || *got.DbClusterID != cluster.ID {
		t.Fatalf("db_cluster_id not persisted: %+v", got)
	}
}

func TestNodeRepo_DbClusterIDRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	cr := repo.NewDbClusterRepo(db)
	cluster := newTestCluster("ha-node-" + uuid.NewString()[:8])
	if err := cr.Create(t.Context(), cluster); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()

	// Bare node has no cluster.
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	// Node must support postgresql to join a postgresql cluster.
	if _, err := db.Exec("UPDATE nodes SET postgresql_enabled = true WHERE id = $1", nodeID); err != nil {
		t.Fatalf("enable pg: %v", err)
	}

	nr := repo.NewNodeRepo(db)
	got, err := nr.FindByID(t.Context(), nodeID)
	if err != nil || got == nil {
		t.Fatalf("find node: %v", err)
	}
	if got.DbClusterID != nil {
		t.Fatalf("expected nil cluster on bare node, got %v", got.DbClusterID)
	}

	if err := cr.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID: cluster.ID, NodeID: nodeID, PatroniName: "pg1", RestURL: "http://10.0.0.9:8008",
	}); err != nil {
		t.Fatalf("add member: %v", err)
	}

	got, err = nr.FindByID(t.Context(), nodeID)
	if err != nil || got == nil {
		t.Fatalf("re-find node: %v", err)
	}
	if got.DbClusterID == nil || *got.DbClusterID != cluster.ID {
		t.Fatalf("node db_cluster_id not surfaced after AddMember: %+v", got.DbClusterID)
	}
}
