package api

import (
	"context"
	"database/sql"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func csmInstallerConfig(ctx context.Context, db *sql.DB, cfg *config.Config, nodeID uuid.UUID, panelURL string) (*service.AgentInstallerCSMConfig, error) {
	if db == nil || cfg == nil || cfg.EncryptionKey == "" {
		return nil, nil
	}
	panelURL = strings.TrimRight(strings.TrimSpace(panelURL), "/")
	if panelURL == "" {
		return nil, nil
	}
	keyring, err := cfg.EncryptionKeyring()
	if err != nil {
		return nil, err
	}
	secrets, err := repo.NewCSMRepo(db, keyring).EnsureAgentSecrets(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	nodePath := url.PathEscape(nodeID.String())
	return &service.AgentInstallerCSMConfig{
		PanelBaseURL: panelURL,
		AutoResponse: cfg.CSMAutoResponse,
		InfraIPs:     cfg.CSMInfraIPs,
		WebhookURL:   panelURL + "/api/csm/agents/" + nodePath + "/findings",
		VerdictURL:   panelURL + "/api/csm/agents/" + nodePath + "/verdict",
		WebhookHMAC:  secrets.WebhookHMAC,
		VerdictHMAC:  secrets.VerdictHMAC,
	}, nil
}
