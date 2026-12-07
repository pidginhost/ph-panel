package repo_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func newTestCluster(name string) *models.DbCluster {
	return &models.DbCluster{
		Name:         name,
		Engine:       models.DbClusterEnginePostgreSQL,
		EndpointHost: "10.0.0.10",
		WritePort:    5000,
		ReadPort:     5001,
		MaxDatabases: 0,
		SyncMode:     models.DbClusterSyncModeOn,
		EtcdTopology: models.DbClusterEtcdDedicated,
		Status:       models.DbClusterStatusActive,
	}
}

func enableNodeDatabaseEngine(t *testing.T, db *sql.DB, nodeID uuid.UUID, engine string) {
	t.Helper()
	var err error
	switch engine {
	case models.DbClusterEnginePostgreSQL:
		_, err = db.Exec("UPDATE nodes SET postgresql_enabled = true WHERE id = $1", nodeID)
	case models.DbClusterEngineMariaDB:
		_, err = db.Exec("UPDATE nodes SET mysql_enabled = true WHERE id = $1", nodeID)
	default:
		t.Fatalf("unsupported test engine %q", engine)
	}
	if err != nil {
		t.Fatalf("enable node database engine: %v", err)
	}
}

func addTestClusterMember(t *testing.T, db *sql.DB, r *repo.DbClusterRepo, c *models.DbCluster, patroniName string) func() {
	t.Helper()
	nodeID, cleanupNode := createTestNode(t, db)
	enableNodeDatabaseEngine(t, db, nodeID, c.Engine)
	if err := r.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID:   c.ID,
		NodeID:      nodeID,
		PatroniName: patroniName,
		RestURL:     "http://10.0.0.11:8008",
	}); err != nil {
		t.Fatalf("add cluster member: %v", err)
	}
	return cleanupNode
}

func TestDbClusterRepo_CreateAndFind(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("ha-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()

	if c.ID == uuid.Nil {
		t.Fatal("expected Create to populate ID")
	}
	if c.CreatedAt.IsZero() || c.UpdatedAt.IsZero() {
		t.Fatal("expected Create to populate timestamps")
	}

	got, err := r.FindByID(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if got == nil {
		t.Fatal("expected cluster, got nil")
	}
	if got.Name != c.Name || got.Engine != models.DbClusterEnginePostgreSQL {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	if got.WritePort != 5000 || got.ReadPort != 5001 {
		t.Fatalf("ports not persisted: %+v", got)
	}
	if got.SyncMode != models.DbClusterSyncModeOn || got.EtcdTopology != models.DbClusterEtcdDedicated {
		t.Fatalf("sync/etcd not persisted: %+v", got)
	}
	if string(got.Config) != "{}" {
		t.Fatalf("expected default empty config, got %q", string(got.Config))
	}
	if got.CredentialsEnc != nil {
		t.Fatalf("expected nil credentials, got %v", got.CredentialsEnc)
	}
}

func TestDbClusterRepo_UpdateCredentialsEnc(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("ha-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()

	sealed := []byte{0x01, 0x02, 0x03, 0x04}
	if err := r.UpdateCredentialsEnc(t.Context(), c.ID, sealed); err != nil {
		t.Fatalf("update credentials: %v", err)
	}
	got, err := r.FindByID(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if string(got.CredentialsEnc) != string(sealed) {
		t.Fatalf("credentials not persisted: got %v", got.CredentialsEnc)
	}

	if err := r.UpdateCredentialsEnc(t.Context(), uuid.New(), sealed); err != sql.ErrNoRows {
		t.Fatalf("expected ErrNoRows for unknown cluster, got %v", err)
	}
}

func TestDbClusterRepo_UpdateCredentialsEncIfUnchanged(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("ha-cas-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()

	first := []byte{0x01, 0x02}
	updated, err := r.UpdateCredentialsEncIfUnchanged(t.Context(), c.ID, nil, first)
	if err != nil {
		t.Fatalf("initial cas update: %v", err)
	}
	if !updated {
		t.Fatal("initial cas update should match NULL credentials")
	}

	stale := []byte{0x09}
	updated, err = r.UpdateCredentialsEncIfUnchanged(t.Context(), c.ID, nil, stale)
	if err != nil {
		t.Fatalf("stale cas update: %v", err)
	}
	if updated {
		t.Fatal("stale cas update should not replace credentials")
	}

	next := []byte{0x03, 0x04}
	updated, err = r.UpdateCredentialsEncIfUnchanged(t.Context(), c.ID, first, next)
	if err != nil {
		t.Fatalf("matching cas update: %v", err)
	}
	if !updated {
		t.Fatal("matching cas update should persist credentials")
	}
	got, err := r.FindByID(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("find: %v", err)
	}
	if string(got.CredentialsEnc) != string(next) {
		t.Fatalf("credentials not persisted: got %v", got.CredentialsEnc)
	}
}

func TestDbClusterRepo_FindByIDMissing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	got, err := repo.NewDbClusterRepo(db).FindByID(t.Context(), uuid.New())
	if err != nil {
		t.Fatalf("find missing: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil for missing cluster, got %+v", got)
	}
}

func TestDbClusterRepo_ListActive(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	active := newTestCluster("ha-active-" + uuid.NewString()[:8])
	disabled := newTestCluster("ha-disabled-" + uuid.NewString()[:8])
	disabled.Status = models.DbClusterStatusDisabled
	if err := r.Create(t.Context(), active); err != nil {
		t.Fatalf("create active: %v", err)
	}
	if err := r.Create(t.Context(), disabled); err != nil {
		t.Fatalf("create disabled: %v", err)
	}
	defer func() {
		_, _ = db.Exec("DELETE FROM db_clusters WHERE id IN ($1, $2)", active.ID, disabled.ID)
	}()

	list, err := r.ListActive(t.Context())
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	var sawActive, sawDisabled bool
	for _, c := range list {
		if c.ID == active.ID {
			sawActive = true
		}
		if c.ID == disabled.ID {
			sawDisabled = true
		}
	}
	if !sawActive {
		t.Fatal("active cluster missing from ListActive")
	}
	if sawDisabled {
		t.Fatal("disabled cluster leaked into ListActive")
	}

	all, err := r.List(t.Context())
	if err != nil {
		t.Fatalf("list all: %v", err)
	}
	sawActive, sawDisabled = false, false
	for _, c := range all {
		if c.ID == active.ID {
			sawActive = true
		}
		if c.ID == disabled.ID {
			sawDisabled = true
		}
	}
	if !sawActive || !sawDisabled {
		t.Fatalf("List should include active and disabled clusters, saw active=%v disabled=%v", sawActive, sawDisabled)
	}
}

func TestDbClusterRepo_Membership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("ha-mem-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()

	nodeID, cleanupNode := createTestNode(t, db)
	defer cleanupNode()
	enableNodeDatabaseEngine(t, db, nodeID, c.Engine)

	m := &models.DbClusterMember{
		ClusterID:   c.ID,
		NodeID:      nodeID,
		PatroniName: "pg1",
		RestURL:     "http://10.0.0.11:8008",
		Role:        models.DbClusterMemberRoleLeader,
	}
	if err := r.AddMember(t.Context(), m); err != nil {
		t.Fatalf("add member: %v", err)
	}

	// AddMember must also stamp nodes.db_cluster_id so the node is
	// marked a clustered member (source of the db-only profile).
	var nodeCluster uuid.UUID
	if err := db.QueryRow("SELECT db_cluster_id FROM nodes WHERE id = $1", nodeID).Scan(&nodeCluster); err != nil {
		t.Fatalf("read node cluster: %v", err)
	}
	if nodeCluster != c.ID {
		t.Fatalf("expected node.db_cluster_id %s, got %s", c.ID, nodeCluster)
	}

	members, err := r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	if len(members) != 1 || members[0].NodeID != nodeID || members[0].Role != models.DbClusterMemberRoleLeader {
		t.Fatalf("unexpected members: %+v", members)
	}

	found, err := r.FindByNodeID(t.Context(), nodeID)
	if err != nil {
		t.Fatalf("find by node: %v", err)
	}
	if found == nil || found.ID != c.ID {
		t.Fatalf("FindByNodeID mismatch: %+v", found)
	}

	if err := r.SetMemberRole(t.Context(), c.ID, nodeID, models.DbClusterMemberRoleReplica); err != nil {
		t.Fatalf("set role: %v", err)
	}
	members, err = r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members after role update: %v", err)
	}
	if members[0].Role != models.DbClusterMemberRoleReplica {
		t.Fatalf("role not updated: %+v", members[0])
	}
}

func TestDbClusterRepo_RejectsDuplicateNodeMembership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	first := newTestCluster("ha-node-a-" + uuid.NewString()[:8])
	second := newTestCluster("ha-node-b-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), first); err != nil {
		t.Fatalf("create first cluster: %v", err)
	}
	if err := r.Create(t.Context(), second); err != nil {
		t.Fatalf("create second cluster: %v", err)
	}
	defer func() {
		_, _ = db.Exec("DELETE FROM db_clusters WHERE id IN ($1, $2)", first.ID, second.ID)
	}()

	nodeID, cleanupNode := createTestNode(t, db)
	defer cleanupNode()
	enableNodeDatabaseEngine(t, db, nodeID, first.Engine)

	if err := r.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID:   first.ID,
		NodeID:      nodeID,
		PatroniName: "pg1",
		RestURL:     "http://10.0.0.11:8008",
	}); err != nil {
		t.Fatalf("add first member: %v", err)
	}
	if err := r.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID:   second.ID,
		NodeID:      nodeID,
		PatroniName: "pg2",
		RestURL:     "http://10.0.0.12:8008",
	}); err == nil {
		t.Fatal("expected duplicate node membership to fail")
	}

	var nodeCluster uuid.UUID
	if err := db.QueryRow("SELECT db_cluster_id FROM nodes WHERE id = $1", nodeID).Scan(&nodeCluster); err != nil {
		t.Fatalf("read node cluster: %v", err)
	}
	if nodeCluster != first.ID {
		t.Fatalf("node marker drifted to %s, want %s", nodeCluster, first.ID)
	}
	members, err := r.ListMembers(t.Context(), second.ID)
	if err != nil {
		t.Fatalf("list second cluster members: %v", err)
	}
	if len(members) != 0 {
		t.Fatalf("duplicate membership left rows behind: %+v", members)
	}
}

func TestDbClusterRepo_RejectsDuplicatePatroniName(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("ha-patroni-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()

	firstNode, cleanupFirst := createTestNode(t, db)
	defer cleanupFirst()
	enableNodeDatabaseEngine(t, db, firstNode, c.Engine)
	secondNode, cleanupSecond := createTestNode(t, db)
	defer cleanupSecond()
	enableNodeDatabaseEngine(t, db, secondNode, c.Engine)

	if err := r.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID:   c.ID,
		NodeID:      firstNode,
		PatroniName: "pg1",
		RestURL:     "http://10.0.0.11:8008",
	}); err != nil {
		t.Fatalf("add first member: %v", err)
	}
	if err := r.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID:   c.ID,
		NodeID:      secondNode,
		PatroniName: "pg1",
		RestURL:     "http://10.0.0.12:8008",
	}); err == nil {
		t.Fatal("expected duplicate patroni name to fail")
	}

	members, err := r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	if len(members) != 1 || members[0].NodeID != firstNode {
		t.Fatalf("duplicate patroni name changed membership: %+v", members)
	}

	var stamped sql.NullString
	if err := db.QueryRow("SELECT db_cluster_id FROM nodes WHERE id = $1", secondNode).Scan(&stamped); err != nil {
		t.Fatalf("read second node cluster: %v", err)
	}
	if stamped.Valid {
		t.Fatalf("failed duplicate insert still stamped second node: %s", stamped.String)
	}
}

func TestDbClusterRepo_RejectsNodeWithoutEngineCapability(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("ha-no-cap-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()

	nodeID, cleanupNode := createTestNode(t, db)
	defer cleanupNode()

	if err := r.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID:   c.ID,
		NodeID:      nodeID,
		PatroniName: "pg1",
		RestURL:     "http://10.0.0.11:8008",
	}); err != sql.ErrNoRows {
		t.Fatalf("expected sql.ErrNoRows for node without database capability, got %v", err)
	}

	var stamped sql.NullString
	if err := db.QueryRow("SELECT db_cluster_id FROM nodes WHERE id = $1", nodeID).Scan(&stamped); err != nil {
		t.Fatalf("read node cluster: %v", err)
	}
	if stamped.Valid {
		t.Fatalf("node without database capability was stamped as a member: %s", stamped.String)
	}
	members, err := r.ListMembers(t.Context(), c.ID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	if len(members) != 0 {
		t.Fatalf("failed capability check left member rows behind: %+v", members)
	}
}

func TestDbClusterRepo_FindByNodeIDMissing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	got, err := repo.NewDbClusterRepo(db).FindByNodeID(t.Context(), uuid.New())
	if err != nil {
		t.Fatalf("find by node missing: %v", err)
	}
	if got != nil {
		t.Fatalf("expected nil for unclustered node, got %+v", got)
	}
}

func TestDbClusterRepo_PickWithCapacity(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	// Capped cluster, already full (max_databases=1, one db placed).
	full := newTestCluster("ha-full-" + uuid.NewString()[:8])
	full.MaxDatabases = 1
	if err := r.Create(t.Context(), full); err != nil {
		t.Fatalf("create full: %v", err)
	}
	// Roomy cluster with capacity.
	roomy := newTestCluster("ha-roomy-" + uuid.NewString()[:8])
	roomy.MaxDatabases = 10
	if err := r.Create(t.Context(), roomy); err != nil {
		t.Fatalf("create roomy: %v", err)
	}
	defer func() {
		_, _ = db.Exec("DELETE FROM db_clusters WHERE id IN ($1, $2)", full.ID, roomy.ID)
	}()
	cleanupFullNode := addTestClusterMember(t, db, r, full, "pg-full-"+uuid.NewString()[:8])
	defer cleanupFullNode()
	cleanupRoomyNode := addTestClusterMember(t, db, r, roomy, "pg-roomy-"+uuid.NewString()[:8])
	defer cleanupRoomyNode()

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()
	// Place the account on the full cluster and give it one database so
	// the cluster is at capacity.
	if _, err := db.Exec("UPDATE accounts SET db_cluster_id = $1 WHERE id = $2", full.ID, accountID); err != nil {
		t.Fatalf("place account: %v", err)
	}
	if _, err := db.Exec(
		"INSERT INTO databases (account_id, name, engine, username) VALUES ($1, $2, 'postgresql', 'u')",
		accountID, "db_"+uuid.NewString()[:8]); err != nil {
		t.Fatalf("seed database: %v", err)
	}

	if n, err := r.CountDatabases(t.Context(), full.ID); err != nil || n != 1 {
		t.Fatalf("CountDatabases full: n=%d err=%v", n, err)
	}
	if n, err := r.CountDatabases(t.Context(), roomy.ID); err != nil || n != 0 {
		t.Fatalf("CountDatabases roomy: n=%d err=%v", n, err)
	}

	pick, err := r.PickWithCapacity(t.Context(), models.DbClusterEnginePostgreSQL)
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if pick == nil {
		t.Fatal("expected a cluster with capacity")
	}
	if pick.ID == full.ID {
		t.Fatal("picked a full cluster")
	}
}

func TestDbClusterRepo_PickWithCapacityRequiresMember(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("000-ha-memberless-" + uuid.NewString()[:8])
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()

	pick, err := r.PickWithCapacity(t.Context(), models.DbClusterEnginePostgreSQL)
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if pick != nil && pick.ID == c.ID {
		t.Fatal("memberless cluster must not be considered available for placement")
	}
}

func TestDbClusterRepo_CapacityIgnoresDifferentEngineDatabases(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("000000-ha-engine-cap-" + uuid.NewString()[:8])
	c.MaxDatabases = 1
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()
	cleanupNode := addTestClusterMember(t, db, r, c, "pg-engine-"+uuid.NewString()[:8])
	defer cleanupNode()

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()
	if _, err := db.Exec("UPDATE accounts SET db_cluster_id = $1 WHERE id = $2", c.ID, accountID); err != nil {
		t.Fatalf("place account: %v", err)
	}
	if _, err := db.Exec(
		"INSERT INTO databases (account_id, name, engine, username) VALUES ($1, $2, 'mariadb', 'u')",
		accountID, "db_"+uuid.NewString()[:8]); err != nil {
		t.Fatalf("seed mariadb database: %v", err)
	}

	if n, err := r.CountDatabases(t.Context(), c.ID); err != nil || n != 0 {
		t.Fatalf("different-engine database should not consume PostgreSQL capacity: n=%d err=%v", n, err)
	}
	pick, err := r.PickWithCapacity(t.Context(), models.DbClusterEnginePostgreSQL)
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if pick == nil || pick.ID != c.ID {
		t.Fatalf("different-engine database excluded cluster from capacity pick: %+v", pick)
	}
}

func TestDbClusterRepo_CapacityIgnoresDeletedAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewDbClusterRepo(db)
	c := newTestCluster("000-ha-deleted-capacity-" + uuid.NewString()[:8])
	c.Engine = models.DbClusterEngineMariaDB
	c.MaxDatabases = 1
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatalf("create cluster: %v", err)
	}
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) }()
	cleanupNode := addTestClusterMember(t, db, r, c, "mdb-deleted-"+uuid.NewString()[:8])
	defer cleanupNode()

	accountID, cleanup := seedDatabaseTestAccount(t, db)
	defer cleanup()
	if _, err := db.Exec("UPDATE accounts SET db_cluster_id = $1, status = 'deleted' WHERE id = $2", c.ID, accountID); err != nil {
		t.Fatalf("place deleted account: %v", err)
	}
	if _, err := db.Exec(
		"INSERT INTO databases (account_id, name, engine, username) VALUES ($1, $2, 'mariadb', 'u')",
		accountID, "db_"+uuid.NewString()[:8]); err != nil {
		t.Fatalf("seed database: %v", err)
	}

	if n, err := r.CountDatabases(t.Context(), c.ID); err != nil || n != 0 {
		t.Fatalf("deleted account should not consume capacity: n=%d err=%v", n, err)
	}

	pick, err := r.PickWithCapacity(t.Context(), models.DbClusterEngineMariaDB)
	if err != nil {
		t.Fatalf("pick: %v", err)
	}
	if pick == nil || pick.ID != c.ID {
		t.Fatalf("deleted-account database excluded cluster from capacity pick: %+v", pick)
	}
}
