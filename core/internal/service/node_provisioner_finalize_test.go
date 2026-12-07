package service

import (
	"database/sql"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type noRDNSAdapter struct{ provider.Adapter }

func (noRDNSAdapter) Capabilities() provider.Capabilities { return provider.Capabilities{} }

func TestNodeProvisionerFinalizePreservesNodeEdits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	if err := db.PingContext(t.Context()); err != nil {
		t.Skip("skipping: postgres not available")
	}
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.Exec(`CREATE TEMP TABLE nodes (LIKE nodes INCLUDING ALL) ON COMMIT DROP`)
	require.NoError(t, err)
	nodes := repo.NewNodeRepo(tx)
	node := &models.Node{
		Name: uuid.NewString(), Hostname: "ns.example.test", IPAddress: "192.0.2.53",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusProvisioning,
		ProvisionState: models.ProvisionStateRegistering,
	}
	require.NoError(t, nodes.Create(t.Context(), node))
	_, err = tx.Exec(`UPDATE nodes SET node_type = 'dns_only', ipv6_address = '2001:db8::53' WHERE id = $1`, node.ID)
	require.NoError(t, err)
	p := NewNodeProvisioner(NodeProvisionerConfig{Nodes: nodes})
	t.Cleanup(p.Shutdown)
	require.NoError(t, p.stageFinalize(t.Context(), node, noRDNSAdapter{}))
	stored, err := nodes.FindByID(t.Context(), node.ID)
	require.NoError(t, err)
	require.Equal(t, models.NodeTypeDNSOnly, stored.NodeType)
	require.Equal(t, "2001:db8::53", stored.IPv6Address)
	require.Equal(t, models.ProvisionStateReady, stored.ProvisionState)
	require.Equal(t, models.NodeStatusActive, stored.Status)

	// A refused status change must reach the state machine as a failure.
	_, err = tx.Exec(`UPDATE nodes SET status = 'provisioning';
		ALTER TABLE nodes ADD CONSTRAINT reject_active CHECK (status <> 'active')`)
	require.NoError(t, err)
	require.ErrorContains(t, p.stageFinalize(t.Context(), node, noRDNSAdapter{}), "reject_active")
}
