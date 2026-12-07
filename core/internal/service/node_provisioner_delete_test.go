package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type failingDestroyAdapter struct {
	provider.Adapter
	err error
}

func (a failingDestroyAdapter) Destroy(context.Context, string) error { return a.err }

func TestNodeProvisionerDestroyPropagatesProviderFailures(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openFleetTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	providers := repo.NewProviderRepo(db)
	prov := &models.Provider{Type: "test", Name: uuid.NewString(), CredentialsEnc: []byte("fixture")}
	require.NoError(t, providers.Create(t.Context(), prov))
	t.Cleanup(func() { require.NoError(t, providers.Delete(context.Background(), prov.ID)) })
	vmID := "vm-fixture"
	node := &models.Node{ProviderID: &prov.ID, ProviderVMID: &vmID}
	registry := provider.NewRegistry()
	p := service.NewNodeProvisioner(service.NodeProvisionerConfig{Providers: providers, Registry: registry})
	t.Cleanup(p.Shutdown)
	require.ErrorIs(t, p.DestroyNodeVM(t.Context(), node), provider.ErrUnknownType)
	destroyErr := errors.New("provider unavailable")
	registry.Register("test", func(*models.Provider, *crypto.Keyring) (provider.Adapter, error) {
		return failingDestroyAdapter{err: destroyErr}, nil
	})
	require.ErrorIs(t, p.DestroyNodeVM(t.Context(), node), destroyErr)
	node.ProviderID = new(uuid.New())
	require.Error(t, p.DestroyNodeVM(t.Context(), node), "missing provider must not authorize deletion")
}
