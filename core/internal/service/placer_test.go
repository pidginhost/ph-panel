package service_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestPlacerFindsAllocatedNodeBeyondFirstPage(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	marker := "placer-page-" + uuid.NewString()
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM nodes WHERE hostname=$1`, marker)
		require.NoError(t, err)
	})
	_, err := db.Exec(`INSERT INTO nodes (name, hostname, ip_address, mode, status)
		SELECT 'a-' || $1 || '-' || n, $1, '10.0.0.1', $2, 'active'
		FROM generate_series(1,1000) AS n`, marker, models.NodeModeAllInOne)
	require.NoError(t, err)
	node := &models.Node{Name: "z-" + marker, Hostname: marker, IPAddress: "10.0.0.2",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0"}
	nodes, health := repo.NewNodeRepo(db), repo.NewNodeHealthRepo(db)
	require.NoError(t, nodes.Create(t.Context(), node))
	require.NoError(t, health.Upsert(t.Context(), &models.NodeHealth{NodeID: node.ID}))
	picked, err := service.NewPlacer(nodes, health, 0).PickNodeAllowed(t.Context(), nil, []uuid.UUID{node.ID})
	require.NoError(t, err)
	require.Equal(t, node.ID, picked.ID)
}

// A DNS-only node never receives a tenant, even when it is the only fresh,
// active node the placer may consider.
func TestPlacerSkipsDNSOnlyNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	node := &models.Node{Name: "ns-" + uuid.NewString()[:8], Hostname: "ns.placer.test", IPAddress: "192.0.2.53",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0",
		NodeType: models.NodeTypeDNSOnly}
	nodes, health := repo.NewNodeRepo(db), repo.NewNodeHealthRepo(db)
	require.NoError(t, nodes.Create(t.Context(), node))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM node_health WHERE node_id = $1`, node.ID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID)
	})
	require.NoError(t, health.Upsert(t.Context(), &models.NodeHealth{NodeID: node.ID}))

	picked, err := service.NewPlacer(nodes, health, 0).PickNodeAllowed(t.Context(), nil, []uuid.UUID{node.ID})
	require.ErrorIs(t, err, service.ErrNoEligibleNode)
	require.Nil(t, picked)
}
