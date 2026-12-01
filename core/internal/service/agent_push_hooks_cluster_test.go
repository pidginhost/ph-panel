package service_test

import (
	"context"
	"database/sql"
	"net"
	"sort"
	"sync"
	"testing"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/core/internal/service"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// recordingDialer wraps a single bufconn-backed stub but records every
// agent endpoint the pusher asked it to dial, and the node identity the
// dial expected there, so a cluster fan-out test can assert which member
// nodes were targeted.
type recordingDialer struct {
	mu        sync.Mutex
	endpoints []string
	nodes     map[string]uuid.UUID
	lis       *bufconn.Listener
}

func (d *recordingDialer) dial(nodeID uuid.UUID, endpoint string) (*agentclient.Client, error) {
	d.mu.Lock()
	d.endpoints = append(d.endpoints, endpoint)
	if d.nodes == nil {
		d.nodes = map[string]uuid.UUID{}
	}
	d.nodes[endpoint] = nodeID
	d.mu.Unlock()
	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return d.lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return nil, err
	}
	return agentclient.NewClientFromConn(conn), nil
}

func (d *recordingDialer) dialedEndpoints() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := append([]string(nil), d.endpoints...)
	sort.Strings(out)
	return out
}

// dialedNodes maps each dialed endpoint to the node id the dial expected.
func (d *recordingDialer) dialedNodes() map[string]uuid.UUID {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]uuid.UUID, len(d.nodes))
	for endpoint, nodeID := range d.nodes {
		out[endpoint] = nodeID
	}
	return out
}

func startClusterStub(t *testing.T, stub agentv1.ProvisioningServiceServer) *recordingDialer {
	t.Helper()
	lis := bufconn.Listen(1 << 16)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, stub)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.GracefulStop()
		<-done
	})
	return &recordingDialer{lis: lis}
}

// seedClusterMemberNode creates a postgresql-capable node with a distinct
// agent URL and returns its id + URL.
func seedClusterMemberNode(t *testing.T, db *sql.DB, agentURL string) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name:              "pgm-" + uuid.NewString()[:8],
		Hostname:          "pgm",
		IPAddress:         "10.0.0.1",
		Mode:              models.NodeModeIndependent,
		Status:            models.NodeStatusActive,
		MaxAccounts:       100,
		AgentURL:          agentURL,
		AgentToken:        "test",
		PostgresqlEnabled: true,
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID) })
	return n.ID
}

// newClusterRow registers an active cluster of the given engine.
func newClusterRow(t *testing.T, db *sql.DB, cr *repo.DbClusterRepo, engine string) *models.DbCluster {
	t.Helper()
	c := &models.DbCluster{
		Name:         "ha-" + uuid.NewString()[:8],
		Engine:       engine,
		EndpointHost: "10.0.0.50",
		Status:       models.DbClusterStatusActive,
	}
	require.NoError(t, cr.Create(t.Context(), c))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", c.ID) })
	return c
}

// seedNodeWithURL creates an all-in-one node with a specific agent URL.
func seedNodeWithURL(t *testing.T, db *sql.DB, agentURL string) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name:        "web-" + uuid.NewString()[:8],
		Hostname:    "web",
		IPAddress:   "10.0.0.2",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 100,
		AgentURL:    agentURL,
		AgentToken:  "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID) })
	return n.ID
}

func TestAgentPushHooks_DatabaseCreated_FansOutToClusterMembers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	cr := repo.NewDbClusterRepo(db)
	cluster := newClusterRow(t, db, cr, "postgresql")
	m1 := seedClusterMemberNode(t, db, "bufnet://pg-leader")
	m2 := seedClusterMemberNode(t, db, "bufnet://pg-replica")
	require.NoError(t, cr.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID: cluster.ID, NodeID: m1, PatroniName: "pg1", RestURL: "http://10.0.0.1:8008", Role: models.DbClusterMemberRoleLeader,
	}))
	require.NoError(t, cr.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID: cluster.ID, NodeID: m2, PatroniName: "pg2", RestURL: "http://10.0.0.2:8008", Role: models.DbClusterMemberRoleReplica,
	}))

	webNode := seedNode(t, db)
	accountID := seedAccountOnNode(t, webNode)
	_, err := db.Exec("UPDATE accounts SET db_cluster_id = $1 WHERE id = $2", cluster.ID, accountID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	dialer := startClusterStub(t, stub)
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer.dial)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	hooks.WithDBClusters(cr)
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	events.Emit(t.Context(), service.Event{
		Type:             service.EventDatabaseCreated,
		AccountID:        accountID,
		Database:         &models.Database{Name: "appdb", Engine: "postgresql", Username: "appuser"},
		DatabasePassword: "secret",
	})
	wg.Wait()

	reqs := stub.snapshotRequests()
	require.Len(t, reqs, 2, "database create must fan out to both cluster members")
	for _, r := range reqs {
		assert.Equal(t, agentv1.ChangeType_CREATE, r.Type)
		dc, ok := r.Change.(*agentv1.ChangeRequest_Database)
		require.True(t, ok)
		assert.Equal(t, "appdb", dc.Database.Name)
		assert.Equal(t, "postgresql", dc.Database.Engine)
	}
	assert.Equal(t, []string{"bufnet://pg-leader", "bufnet://pg-replica"}, dialer.dialedEndpoints(),
		"both member agent URLs must be dialed")
	assert.Equal(t, map[string]uuid.UUID{"bufnet://pg-leader": m1, "bufnet://pg-replica": m2}, dialer.dialedNodes(),
		"each member dial must expect that member's identity")
}

func TestAgentPushHooks_DatabaseCreated_MysqlAliasMatchesMariaDBCluster(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	cr := repo.NewDbClusterRepo(db)
	cluster := newClusterRow(t, db, cr, "mariadb")

	// MariaDB cluster member must have mysql_enabled (repo guard).
	member := &models.Node{
		Name: "mdbm-" + uuid.NewString()[:8], Hostname: "mdbm", IPAddress: "10.0.0.7",
		Mode: models.NodeModeIndependent, Status: models.NodeStatusActive, MaxAccounts: 100,
		AgentURL: "bufnet://maria-1", AgentToken: "test", MysqlEnabled: true,
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), member))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", member.ID) })
	require.NoError(t, cr.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID: cluster.ID, NodeID: member.ID, PatroniName: "m1", RestURL: "http://10.0.0.7:8008",
	}))

	webNode := seedNodeWithURL(t, db, "bufnet://web-node")
	accountID := seedAccountOnNode(t, webNode)
	_, err := db.Exec("UPDATE accounts SET db_cluster_id = $1 WHERE id = $2", cluster.ID, accountID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	dialer := startClusterStub(t, stub)
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer.dial)
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	hooks.WithDBClusters(cr)
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	// Engine "mysql" is an alias for the "mariadb" cluster engine.
	events.Emit(t.Context(), service.Event{
		Type:             service.EventDatabaseCreated,
		AccountID:        accountID,
		Database:         &models.Database{Name: "mdb", Engine: "mysql", Username: "muser"},
		DatabasePassword: "secret",
	})
	wg.Wait()

	require.Len(t, stub.snapshotRequests(), 1, "mysql alias must route to the mariadb cluster member")
	assert.Equal(t, []string{"bufnet://maria-1"}, dialer.dialedEndpoints())
	assert.Equal(t, map[string]uuid.UUID{"bufnet://maria-1": member.ID}, dialer.dialedNodes())
}

func TestAgentPushHooks_DatabaseCreated_OtherEngineFallsBackToNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	cr := repo.NewDbClusterRepo(db)
	cluster := newClusterRow(t, db, cr, "postgresql")
	m1 := seedClusterMemberNode(t, db, "bufnet://pg-leader")
	require.NoError(t, cr.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID: cluster.ID, NodeID: m1, PatroniName: "pg1", RestURL: "http://10.0.0.1:8008", Role: models.DbClusterMemberRoleLeader,
	}))

	webNode := seedNodeWithURL(t, db, "bufnet://web-node")
	accountID := seedAccountOnNode(t, webNode)
	_, err := db.Exec("UPDATE accounts SET db_cluster_id = $1 WHERE id = $2", cluster.ID, accountID)
	require.NoError(t, err)

	stub := &recordingProvisioning{}
	dialer := startClusterStub(t, stub)
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(dialer.dial)

	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	hooks.WithDBClusters(cr)
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	// MariaDB database on a PostgreSQL-cluster account must route to the
	// account's node, not the PG cluster.
	events.Emit(t.Context(), service.Event{
		Type:             service.EventDatabaseCreated,
		AccountID:        accountID,
		Database:         &models.Database{Name: "mdb", Engine: "mariadb", Username: "muser"},
		DatabasePassword: "secret",
	})
	wg.Wait()

	require.Len(t, stub.snapshotRequests(), 1, "mariadb db must go to a single node")
	assert.Equal(t, []string{"bufnet://web-node"}, dialer.dialedEndpoints())
	assert.Equal(t, map[string]uuid.UUID{"bufnet://web-node": webNode}, dialer.dialedNodes())
}
