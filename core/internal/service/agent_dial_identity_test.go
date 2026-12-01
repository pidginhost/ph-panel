package service_test

import (
	"context"
	"crypto/tls"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/ca/catest"
	"github.com/pidginhost/phpanel/core/internal/service"
)

// pointNodeAt serves leaf on loopback and makes it nodeID's agent_url,
// which is what a node's root can do to the address the panel dials.
func pointNodeAt(t *testing.T, db *sql.DB, fleet *catest.Fleet, nodeID uuid.UUID, leaf tls.Certificate) <-chan error {
	t.Helper()
	endpoint, handshake := fleet.ServeAgentTLS(t, leaf)
	_, err := db.Exec(`UPDATE nodes SET agent_url = $2 WHERE id = $1`, nodeID, endpoint)
	require.NoError(t, err)
	return handshake
}

// Every enrolled agent holds a leaf the panel CA signed. The pusher must
// only complete a handshake with the agent of the node it is pushing
// to, or another node's agent receives that node's tenants.
func TestApplyChangePusherOnlyTalksToTheDialedNodesAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	fleet := catest.NewFleet(t)
	nodeID := seedNode(t, db)
	pusher := service.NewApplyChangePusher(db, quietLogger(), fleet.NodeTLS(t))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	pointNodeAt(t, db, fleet, nodeID, fleet.AgentLeaf(t, uuid.New()))
	_, err := pusher.Push(ctx, nodeID, &agentv1.ChangeRequest{TenantId: uuid.NewString()})
	require.ErrorContains(t, err, "does not match node", "another node's agent must be refused")

	_, err = pusher.GetResource(ctx, nodeID, uuid.NewString(), "domain", "example.test")
	require.ErrorContains(t, err, "does not match node")

	handshake := pointNodeAt(t, db, fleet, nodeID, fleet.AgentLeaf(t, nodeID))
	_, err = pusher.Push(ctx, nodeID, &agentv1.ChangeRequest{TenantId: uuid.NewString()})
	require.Error(t, err, "nothing speaks gRPC behind the test listener")
	catest.RequireHandshake(t, handshake)
}

// Restore dials the account's node directly rather than through the
// pusher, so it carries its own copy of the identity check.
func TestRestoreServiceOnlyTalksToTheAccountNodesAgent(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	fleet := catest.NewFleet(t)
	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	restore := service.NewRestoreServiceFromPusher(db, quietLogger(), fleet.NodeTLS(t), nil, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	pointNodeAt(t, db, fleet, nodeID, fleet.AgentLeaf(t, uuid.New()))
	_, err := restore.ListSnapshots(ctx, accountID)
	require.ErrorContains(t, err, "does not match node")

	handshake := pointNodeAt(t, db, fleet, nodeID, fleet.AgentLeaf(t, nodeID))
	_, err = restore.ListSnapshots(ctx, accountID)
	require.Error(t, err, "nothing speaks gRPC behind the test listener")
	catest.RequireHandshake(t, handshake)
}
