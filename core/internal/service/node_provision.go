package service

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// NodeProvisionService maps node service templates into app_connections when
// an account is assigned to a node.
type NodeProvisionService struct {
	accounts     *repo.AccountRepo
	nodeServices *repo.NodeServiceRepo
	appConns     *repo.AppConnectionRepo
	appRegistry  *repo.AppRegistryRepo
}

func NewNodeProvisionService(db *sql.DB) *NodeProvisionService {
	return &NodeProvisionService{
		nodeServices: repo.NewNodeServiceRepo(db),
		accounts:     repo.NewAccountRepo(db),
		appConns:     repo.NewAppConnectionRepo(db),
		appRegistry:  repo.NewAppRegistryRepo(db),
	}
}

// ProvisionAccountConnections creates app_connections and app_registry entries
// for an account based on the default services of a node.
func (s *NodeProvisionService) ProvisionAccountConnections(
	ctx context.Context,
	accountID uuid.UUID,
	nodeID uuid.UUID,
	username string,
	homeDir string,
) error {
	defaults, err := s.nodeServices.ListDefaultsByNode(ctx, nodeID)
	if err != nil {
		return err
	}

	if len(defaults) == 0 {
		return nil
	}
	acct, err := s.accounts.FindByID(ctx, accountID)
	if err != nil {
		return err
	}
	if acct == nil {
		return ErrAccountNotFound
	}
	for _, svc := range defaults {
		if acct.Kind == models.KindStatic && svc.ServiceType != models.ServiceTypeFileManager {
			continue
		}
		appName, ok := models.ServiceTypeToApp[svc.ServiceType]
		if !ok {
			continue
		}

		// Templates written before the protocol allowlist can still carry a
		// refused protocol, such as the old "sftp" file manager default. The
		// connection is left out, so the launch falls back to core's agent
		// session, and the app is still enabled.
		if models.ValidAppConnectionProtocol(appName, svc.Protocol) {
			if err := s.storeConnection(ctx, svc, appName, accountID, username, homeDir); err != nil {
				return err
			}
		} else {
			slog.WarnContext(ctx, "node service template skipped: protocol not allowed for app",
				"node_id", nodeID, "service_id", svc.ID, "app", appName, "protocol", svc.Protocol)
		}

		if err := s.appRegistry.SetEnabled(ctx, accountID, appName, true); err != nil {
			return err
		}
	}

	return nil
}

func (s *NodeProvisionService) storeConnection(
	ctx context.Context,
	svc models.NodeService,
	appName string,
	accountID uuid.UUID,
	username string,
	homeDir string,
) error {
	rootPath := svc.RootPath
	if svc.ServiceType == models.ServiceTypeFileManager && homeDir != "" {
		rootPath = homeDir
	}
	return s.appConns.Upsert(ctx, &models.AppConnection{
		AccountID:   accountID,
		App:         appName,
		Protocol:    svc.Protocol,
		Host:        svc.Host,
		Port:        svc.Port,
		Username:    username,
		RootPath:    rootPath,
		ExtraConfig: svc.ExtraConfig,
	})
}
