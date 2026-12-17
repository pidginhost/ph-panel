package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

type poolConflictProvider struct{ provider.Adapter }

func (poolConflictProvider) Create(context.Context, provider.CreateRequest) (*provider.CreateResult, error) {
	return &provider.CreateResult{VMID: "vm", IPv4: "192.0.2.239"}, nil
}

func (poolConflictProvider) Status(context.Context, string) (*provider.StatusResult, error) {
	return &provider.StatusResult{State: provider.StateRunning, IPv4: "192.0.2.239"}, nil
}

func TestDedicatedPoolConflictStopsNodeProvisioning(t *testing.T) {
	db := clusterTestDB(t)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	nodes := repo.NewNodeRepo(tx)
	n := &models.Node{Name: uuid.NewString(), Hostname: "pool.example.test", Mode: models.NodeModeAllInOne, Status: models.NodeStatusProvisioning}
	require.NoError(t, nodes.Create(t.Context(), n))
	_, err = nodes.IPPool().Add(t.Context(), n.ID, "192.0.2.239", "")
	require.NoError(t, err)
	p := NewNodeProvisioner(NodeProvisionerConfig{Nodes: nodes})
	t.Cleanup(p.Shutdown)
	require.ErrorIs(t, p.stageCreate(t.Context(), n, ProvisionSpec{}, poolConflictProvider{}), repo.ErrIPAddressExists)
	stored, err := nodes.FindByID(t.Context(), n.ID)
	require.NoError(t, err)
	require.Equal(t, new("vm"), stored.ProviderVMID, "retry must not create another VM")
	require.ErrorIs(t, p.stagePollUntilRunning(t.Context(), stored, poolConflictProvider{}), repo.ErrIPAddressExists)
	require.Empty(t, stored.IPAddress)
	require.Empty(t, stored.AgentURL)
}
