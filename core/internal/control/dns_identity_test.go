package control_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"

	"github.com/pidginhost/phpanel/core/internal/control"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

func startDNSIdentityServer(t *testing.T, svc *control.Service) panelv1.ControlServiceClient {
	t.Helper()
	srv := grpc.NewServer()
	panelv1.RegisterControlServiceServer(srv, svc)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { defer close(done); _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.GracefulStop(); <-done })
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return panelv1.NewControlServiceClient(conn)
}

func TestHeartbeatDNSIdentityIntake(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	identities := repo.NewNodeDNSIdentityRepo(db)
	svc := control.NewService(repo.NewNodeHealthRepo(db), repo.NewNodeEventRepo(db), nil, nil, quietLogger()).
		WithDNSIdentityWriter(identities)
	client := startDNSIdentityServer(t, svc)

	pin := bytes.Repeat([]byte{5}, 32)
	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId:       nodeID.String(),
		AgentVersion: "v1.2.0",
		Capabilities: []string{"dns_cluster_v1"},
		DnsCluster: &panelv1.DNSClusterIdentity{
			TlsPin: pin, KnotVersion: "3.4.6", KnotTls: true, CsmTcpInAllow: true, CsmFirewallActive: true,
			State: panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_STANDALONE,
		},
	})
	require.NoError(t, err)
	got, err := identities.Get(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, models.DNSIdentityStateStandalone, got.State)
	assert.Equal(t, pin, got.ApprovedPin)

	// An old agent, or one that stops reporting, leaves no stale readiness.
	_, err = client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{NodeId: nodeID.String(), AgentVersion: "v1.1.0"})
	require.NoError(t, err)
	got, err = identities.Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Equal(t, models.DNSIdentityStateUnavailable, got.State)
	assert.False(t, got.KnotTLS)
	assert.Equal(t, pin, got.ApprovedPin)
}

type failingDNSIdentityWriter struct{ calls int }

func (f *failingDNSIdentityWriter) ReplaceFromHeartbeat(context.Context, uuid.UUID, *panelv1.DNSClusterIdentity) (bool, error) {
	f.calls++
	return false, errors.New("database unavailable")
}

// Unmet or unrecordable DNS identity never costs the node its liveness.
func TestHeartbeatDNSIdentityFailureKeepsLiveness(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()

	w := &failingDNSIdentityWriter{}
	svc := control.NewService(repo.NewNodeHealthRepo(db), repo.NewNodeEventRepo(db), nil, nil, quietLogger()).
		WithDNSIdentityWriter(w)
	client := startDNSIdentityServer(t, svc)

	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{NodeId: nodeID.String(), AgentVersion: "v1.2.0"})
	require.NoError(t, err)
	assert.Equal(t, 1, w.calls)
	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	require.NoError(t, err)
	require.NotNil(t, h)
}

// The heartbeat that ends an outage, or the first one from a restarted
// agent, wakes the node's waiting publications and reports the return
// once; beats in between do neither. A node's first beat, or one after the
// panel itself restarted, wakes but reports no return.
func TestHeartbeatRecoveryIsReportedOncePerTransition(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	defer func() { _, _ = db.Exec(`DELETE FROM dns_zone_publication_wakes WHERE node_id = $1`, nodeID) }()

	var recovered []uuid.UUID
	service := func(started time.Time) *control.Service {
		return control.NewService(repo.NewNodeHealthRepo(db), repo.NewNodeEventRepo(db), nil, nil, quietLogger()).
			WithRecovery(time.Minute, started, func(id uuid.UUID) { recovered = append(recovered, id) })
	}
	svc := service(time.Now().Add(-2 * time.Hour))
	beat := func(uptime int64) {
		t.Helper()
		_, err := svc.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{NodeId: nodeID.String(), AgentVersion: "v1.2.0", UptimeSeconds: uptime})
		require.NoError(t, err)
	}
	wakes := func() int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM dns_zone_publication_wakes WHERE kind = 'primary' AND node_id = $1`, nodeID).Scan(&n))
		return n
	}

	beat(100)
	assert.Empty(t, recovered, "a node's first heartbeat is no return")
	beat(110)
	beat(120)
	assert.Empty(t, recovered, "fresh-to-fresh heartbeats report nothing")
	assert.Equal(t, 1, wakes())

	_, err := db.Exec(`UPDATE node_health SET received_at = NOW() - interval '1 hour' WHERE node_id = $1`, nodeID)
	require.NoError(t, err)
	beat(3700)
	assert.Equal(t, []uuid.UUID{nodeID}, recovered, "the beat after an outage")
	beat(3710)
	assert.Len(t, recovered, 1)

	beat(20)
	assert.Len(t, recovered, 2, "the first beat of a restarted agent")
	beat(30)
	assert.Len(t, recovered, 2)
	assert.Equal(t, 3, wakes())

	// The panel restarts after the node's last beat: the gap is the
	// panel's, so nothing was lost and nothing is resent.
	_, err = db.Exec(`UPDATE node_health SET received_at = NOW() - interval '10 minutes' WHERE node_id = $1`, nodeID)
	require.NoError(t, err)
	svc = service(time.Now())
	beat(630)
	assert.Len(t, recovered, 2, "a beat after a panel restart is no return")
	assert.Equal(t, 4, wakes(), "but still wakes waiting publications")
}
