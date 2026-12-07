package account

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// nodeLocalDBHost is the DB host the panel bakes into a tenant app's config
// when the account is not placed on a supported matching-engine HA cluster: the
// node-local socket/PgBouncer the agent provisions the database on.
const nodeLocalDBHost = "localhost"

// normalizeDBEngine folds the engine spellings the panel, agent and WordPress
// use ("mysql" == "mariadb", "postgres" == "postgresql") onto the
// db_clusters.engine vocabulary so a cluster's engine can be compared to a
// database's engine without false mismatches.
func normalizeDBEngine(engine string) string {
	switch strings.ToLower(strings.TrimSpace(engine)) {
	case "mysql", "mariadb":
		return models.DbClusterEngineMariaDB
	case "postgres", "postgresql":
		return models.DbClusterEnginePostgreSQL
	default:
		return strings.ToLower(strings.TrimSpace(engine))
	}
}

// clusterTenantDBHost returns the "host:port" a tenant app must use to reach a
// database of the given engine, or "" when no cluster override applies and the
// caller should keep the node-local host. PostgreSQL HA clusters are
// remote-app ready. The MariaDB provisioner still creates localhost-scoped
// users, so emitting a MariaDB VIP would bake an unreachable host into tenant
// apps.
func clusterTenantDBHost(cluster *models.DbCluster, engine string) string {
	if cluster == nil || cluster.Status != models.DbClusterStatusActive {
		return ""
	}
	clusterEngine := normalizeDBEngine(cluster.Engine)
	if clusterEngine != models.DbClusterEnginePostgreSQL {
		return ""
	}
	if clusterEngine != normalizeDBEngine(engine) {
		return ""
	}
	endpointHost := strings.TrimSpace(cluster.EndpointHost)
	if endpointHost == "" || cluster.WritePort <= 0 {
		return ""
	}
	return net.JoinHostPort(endpointHost, strconv.Itoa(cluster.WritePort))
}

// tenantDBHost resolves the DB connection host the panel should emit into a
// tenant app's config for a database of the given engine. It returns the
// cluster VIP when the account is placed on a supported matching-engine HA
// cluster, else the node-local host.
//
// NOTE: emitting a cluster host is only correct once the database is actually
// provisioned on that cluster and the generated credentials permit tenant-app
// connections through the VIP. PostgreSQL DB events are routed to cluster
// members; MariaDB keeps node-local hosts until its remote-app auth path exists.
func (h *Handler) tenantDBHost(ctx context.Context, account *models.Account, engine string) string {
	if account == nil || account.DbClusterID == nil || h.dbClusters == nil {
		return nodeLocalDBHost
	}
	cluster, err := h.dbClusters.FindByID(ctx, *account.DbClusterID)
	if err != nil {
		slog.Warn("tenant db host: cluster lookup failed; using node-local host",
			"account_id", account.ID, "db_cluster_id", *account.DbClusterID, "error", err)
		return nodeLocalDBHost
	}
	if host := clusterTenantDBHost(cluster, engine); host != "" {
		return host
	}
	return nodeLocalDBHost
}

// defaultPostgresPort is left out of a database's connection details: every
// client assumes it. Only PostgreSQL clusters resolve to a host with a port.
const defaultPostgresPort = 5432

// splitDBHost splits what tenantDBHost returns into the host and port shown
// to the customer. Port is 0 when the engine's default port applies.
func splitDBHost(hostport string) (string, int) {
	host, portText, err := net.SplitHostPort(hostport)
	if err != nil {
		return hostport, 0
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port == defaultPostgresPort {
		return host, 0
	}
	return host, port
}

// databaseEndpoints returns a lookup from a database engine to the host and
// port the account's apps reach that engine on. Resolve the placement before
// a create can commit and issue a one-time password.
func (h *Handler) databaseEndpoints(ctx context.Context, accountID uuid.UUID) (func(engine string) (string, int), error) {
	account, err := h.accounts.FindByID(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("load account: %w", err)
	}
	if account == nil {
		return nil, fmt.Errorf("account %s not found", accountID)
	}
	var cluster *models.DbCluster
	if account.DbClusterID != nil {
		cluster, err = h.dbClusters.FindByID(ctx, *account.DbClusterID)
		if err != nil {
			return nil, fmt.Errorf("load database cluster: %w", err)
		}
		if cluster == nil {
			return nil, fmt.Errorf("database cluster %s not found", *account.DbClusterID)
		}
	}
	return func(engine string) (string, int) {
		if host := clusterTenantDBHost(cluster, engine); host != "" {
			return splitDBHost(host)
		}
		return nodeLocalDBHost, 0
	}, nil
}
