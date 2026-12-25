package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/bootstrap"
	"github.com/pidginhost/ph-panel/core/internal/ca/catest"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// slowProvider holds every Create until released, then refuses it.
type slowProvider struct {
	provider.Adapter
	creates atomic.Int32
	release chan struct{}
}

func (p *slowProvider) Create(ctx context.Context, _ provider.CreateRequest) (*provider.CreateResult, error) {
	p.creates.Add(1)
	select {
	case <-p.release:
	case <-ctx.Done():
	}
	return nil, errors.New("refused")
}

func TestNodeProvisionerRetryStartsOneRun(t *testing.T) {
	db := clusterTestDB(t)
	cloud := &slowProvider{release: make(chan struct{})}
	registry := provider.NewRegistry()
	registry.Register("slow", func(*models.Provider, *crypto.Keyring) (provider.Adapter, error) { return cloud, nil })
	prov := &models.Provider{Type: "slow", Name: uuid.NewString(), Enabled: true, CredentialsEnc: []byte("sealed")}
	require.NoError(t, repo.NewProviderRepo(db).Create(t.Context(), prov))
	nodes := repo.NewNodeRepo(db)
	node := &models.Node{Name: uuid.NewString(), Hostname: "retry.example.test", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusProvisioning, ProviderID: &prov.ID, ProvisionState: models.ProvisionStateError}
	require.NoError(t, nodes.Create(t.Context(), node))
	p := NewNodeProvisioner(NodeProvisionerConfig{Nodes: nodes, Providers: repo.NewProviderRepo(db), Registry: registry,
		Tokens: bootstrap.NewTokenService(repo.NewBootstrapTokenRepo(db), catest.NewFleet(t).Manager), PanelURL: "https://panel.example.test"})
	t.Cleanup(func() {
		p.Shutdown()
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID)
		_, _ = db.Exec(`DELETE FROM providers WHERE id = $1`, prov.ID)
	})
	state := func() string {
		stored, err := nodes.FindByID(t.Context(), node.ID)
		require.NoError(t, err)
		return stored.ProvisionState
	}

	type answer struct {
		res *StartResult
		err error
	}
	answers := make(chan answer, 5)
	for range cap(answers) {
		go func() {
			res, err := p.Resume(t.Context(), node.ID)
			answers <- answer{res, err}
		}()
	}
	var started *StartResult
	for range cap(answers) {
		if a := <-answers; a.err == nil {
			require.Nil(t, started, "two retries started a run")
			started = a.res
		} else {
			require.ErrorIs(t, a.err, ErrProvisionNotRetryable)
		}
	}
	require.NotNil(t, started)
	require.Eventually(t, func() bool { return cloud.creates.Load() > 0 }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, started, p.CurrentInstallCommand(node.ID), "a refused retry must not replace the command in use")

	other := NewNodeProvisioner(NodeProvisionerConfig{Nodes: nodes})
	t.Cleanup(other.Shutdown)
	require.NoError(t, other.SweepInFlight(t.Context()))
	require.Equal(t, models.ProvisionStateCreating, state(), "another replica started during Create")

	// The run ends, so the next retry is accepted.
	close(cloud.release)
	require.Eventually(t, func() bool { return state() == models.ProvisionStateError }, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, int32(1), cloud.creates.Load())
	require.Nil(t, p.CurrentInstallCommand(node.ID))
	_, err := p.Resume(t.Context(), node.ID)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return state() == models.ProvisionStateError }, 5*time.Second, 10*time.Millisecond)

	// A node that is ready has nothing to retry. A run that died without
	// recording its end does, once it has outlived its own time limit.
	for _, tc := range []struct {
		state string
		age   time.Duration
		want  error
	}{
		{models.ProvisionStateReady, 24 * time.Hour, ErrProvisionNotRetryable},
		{models.ProvisionStateRegistering, 30 * time.Minute, ErrProvisionNotRetryable},
		{models.ProvisionStateRegistering, 24 * time.Hour, nil},
	} {
		_, err := db.Exec(`UPDATE nodes SET provision_state = $2, updated_at = NOW() - $3 * INTERVAL '1 second' WHERE id = $1`,
			node.ID, tc.state, tc.age.Seconds())
		require.NoError(t, err)
		_, err = p.Resume(t.Context(), node.ID)
		require.ErrorIs(t, err, tc.want, "%s after %s", tc.state, tc.age)
	}
}

// Only the stored state lets a node be retried, so a failure must reach the
// row even when the context the work ran under has ended.
func TestNodeProvisionerRecordsFailureAfterItsContextEnded(t *testing.T) {
	db := clusterTestDB(t)
	nodes := repo.NewNodeRepo(db)
	node := &models.Node{Name: uuid.NewString(), Hostname: "timeout.example.test", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusProvisioning, ProvisionState: models.ProvisionStateRegistering}
	require.NoError(t, nodes.Create(t.Context(), node))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID) })
	p := NewNodeProvisioner(NodeProvisionerConfig{Nodes: nodes})
	t.Cleanup(p.Shutdown)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p.fail(ctx, node.ID, "timed out")
	stored, err := nodes.FindByID(t.Context(), node.ID)
	require.NoError(t, err)
	require.Equal(t, models.ProvisionStateError, stored.ProvisionState)
}

func TestProvisionSweepRecoversAbandonedRuns(t *testing.T) {
	db := clusterTestDB(t)
	nodes := repo.NewNodeRepo(db)
	node := &models.Node{Name: uuid.NewString(), Hostname: "sweep.example.test", Mode: models.NodeModeAllInOne, Status: models.NodeStatusProvisioning, ProvisionState: models.ProvisionStateCreating}
	require.NoError(t, nodes.Create(t.Context(), node))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM nodes WHERE id=$1", node.ID); require.NoError(t, err) })
	_, err := db.Exec("UPDATE nodes SET updated_at=NOW()-INTERVAL '2 hours' WHERE id=$1", node.ID)
	require.NoError(t, err)
	NewStaleJobSweeper(db, nil).SweepNow(t.Context())
	stored, err := nodes.FindByID(t.Context(), node.ID)
	require.NoError(t, err)
	require.Equal(t, models.ProvisionStateError, stored.ProvisionState)
}

type createdAtShutdown struct {
	provider.Adapter
	cancel context.CancelFunc
}

func (a createdAtShutdown) Create(context.Context, provider.CreateRequest) (*provider.CreateResult, error) {
	a.cancel()
	return &provider.CreateResult{VMID: "existing-vm", IPv4: "192.0.2.31"}, nil
}

func TestProvisionRetryKeepsVMCreatedAtShutdown(t *testing.T) {
	db := clusterTestDB(t)
	nodes := repo.NewNodeRepo(db)
	node := &models.Node{Name: uuid.NewString(), Hostname: "created.example.test", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusProvisioning, ProvisionState: models.ProvisionStatePending}
	require.NoError(t, nodes.Create(t.Context(), node))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM nodes WHERE id=$1", node.ID); require.NoError(t, err) })
	p := NewNodeProvisioner(NodeProvisionerConfig{Nodes: nodes})
	t.Cleanup(p.Shutdown)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := p.stageCreate(ctx, node, ProvisionSpec{}, createdAtShutdown{cancel: cancel})
	require.ErrorIs(t, err, context.Canceled)
	p.fail(ctx, node.ID, err.Error())
	claimed, err := nodes.ClaimProvisionRetry(t.Context(), node.ID, p.staleAfter())
	require.NoError(t, err)
	require.True(t, claimed)
	stored, err := nodes.FindByID(t.Context(), node.ID)
	require.NoError(t, err)
	require.Equal(t, new("existing-vm"), stored.ProviderVMID)
	require.Equal(t, models.ProvisionStateCreating, stored.ProvisionState, "retry must poll the existing VM")
}

func TestExpiredProvisionCannotFailItsReplacement(t *testing.T) {
	db := clusterTestDB(t)
	nodes := repo.NewNodeRepo(db)
	node := &models.Node{Name: uuid.NewString(), Hostname: "replacement.example.test", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusProvisioning, ProvisionState: models.ProvisionStateError}
	require.NoError(t, nodes.Create(t.Context(), node))
	t.Cleanup(func() { _, err := db.Exec("DELETE FROM nodes WHERE id=$1", node.ID); require.NoError(t, err) })
	p := NewNodeProvisioner(NodeProvisionerConfig{Nodes: nodes})
	t.Cleanup(p.Shutdown)
	claimed, err := nodes.ClaimProvisionRetry(t.Context(), node.ID, p.staleAfter())
	require.NoError(t, err)
	require.True(t, claimed)
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-finalizeTimeout-time.Second))
	defer cancel()
	p.fail(expired, node.ID, "late failure")
	claimed, err = nodes.ClaimProvisionRetry(t.Context(), node.ID, p.staleAfter())
	require.NoError(t, err)
	require.False(t, claimed, "the current run must still own the node")
}
