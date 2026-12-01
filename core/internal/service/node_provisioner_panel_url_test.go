package service

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// The install command a provisioner hands out runs as root on the new VM,
// so it needs the panel's configured public URL. Without one the provisioner
// refuses before it creates a node row, mints a token, or changes state: the
// nil repositories and token service would panic if it touched any of them.
func TestNodeProvisionerRefusesWithoutPanelURL(t *testing.T) {
	for _, panelURL := range []string{"", "/", "///"} {
		t.Run("panelURL="+panelURL, func(t *testing.T) {
			p := NewNodeProvisioner(NodeProvisionerConfig{PanelURL: panelURL})
			t.Cleanup(p.Shutdown)

			result, err := p.Start(t.Context(), "node-1", ProvisionSpec{ProviderID: uuid.New(), Hostname: "node-1.example.test"})
			require.ErrorIs(t, err, ErrPanelURLNotConfigured)
			require.Nil(t, result)
			result, err = p.Resume(t.Context(), uuid.New())
			require.ErrorIs(t, err, ErrPanelURLNotConfigured)
			require.Nil(t, result)
		})
	}
}

func TestNodeProvisionerCurrentInstallCommandUsesPanelURL(t *testing.T) {
	for _, panelURL := range []string{"https://panel.example.test:8443", "https://panel.example.test:8443/", "https://panel.example.test:8443///"} {
		t.Run(panelURL, func(t *testing.T) {
			p := NewNodeProvisioner(NodeProvisionerConfig{PanelURL: panelURL})
			t.Cleanup(p.Shutdown)
			nodeID := uuid.New()
			require.Nil(t, p.CurrentInstallCommand(nodeID))
			p.rememberToken(nodeID, "bootstrap-token")
			installURL := "https://panel.example.test:8443/api/install/agent.sh?token=bootstrap-token"
			require.Equal(t, &StartResult{
				NodeID:         nodeID,
				InstallURL:     installURL,
				InstallCommand: "curl -fsSL '" + installURL + "' | sudo bash",
			}, p.CurrentInstallCommand(nodeID))
		})
	}
}
