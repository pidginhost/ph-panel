package api

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// A new node's CSM auto-response follows PHPANEL_CSM_AUTO_RESPONSE, off
// unless the operator opted in, and its infra_ips follow
// PHPANEL_CSM_INFRA_IPS, which blocking needs.
func TestCSMInstallerConfigCarriesTheCSMDefaults(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	// Closed by a cleanup registered first, so it runs after the fixture
	// delete below; a deferred close would run before it and leave the
	// node and its encrypted CSM secrets behind for other tests.
	t.Cleanup(func() {
		_ = db.Close()
		_ = redis.Close()
	})

	node := &models.Node{
		Name: "csm-installer-" + uuid.NewString()[:8], Hostname: "csm-installer.test", IPAddress: "192.0.2.50",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, MaxAccounts: 1,
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID) })

	infraIPs := []string{"203.0.113.7", "2001:db8::/48"}
	for _, on := range []bool{false, true} {
		cfg := &config.Config{EncryptionKey: strings.Repeat("ab", 32), CSMAutoResponse: on, CSMInfraIPs: infraIPs}
		got, err := csmInstallerConfig(t.Context(), db, cfg, node.ID, "https://panel.example.com/")
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, on, got.AutoResponse)
		assert.Equal(t, infraIPs, got.InfraIPs)
		assert.Equal(t, "https://panel.example.com/api/csm/agents/"+node.ID.String()+"/verdict", got.VerdictURL)
	}
}
