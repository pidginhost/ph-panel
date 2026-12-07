package service_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// nodeProvisionFixture creates a node with the given default services and an
// account to provision onto it. Rows are removed when the test ends.
func nodeProvisionFixture(t *testing.T, db *sql.DB, services ...models.NodeService) (nodeID, accountID uuid.UUID) {
	t.Helper()
	node := &models.Node{
		Name:        "provision-test-" + uuid.NewString(),
		Hostname:    "provision-test-host",
		IPAddress:   "192.0.2.40",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 10,
		AgentURL:    "https://192.0.2.40:9090",
		AgentToken:  "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	svcRepo := repo.NewNodeServiceRepo(db)
	for i := range services {
		services[i].NodeID = node.ID
		services[i].IsDefault = true
		if services[i].ExtraConfig == nil {
			services[i].ExtraConfig = json.RawMessage(`{}`)
		}
		require.NoError(t, svcRepo.Create(t.Context(), &services[i]))
	}

	userID, accountID := uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "np-"+uuid.NewString()[:8], "np-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain, node_id)
		VALUES ($1, $2, $2, 'active', $3, $4)`,
		accountID, userID, "np-"+uuid.NewString()[:8]+".test", node.ID)
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM app_registry WHERE account_id = $1", accountID)
		_, _ = db.Exec("DELETE FROM app_connections WHERE account_id = $1", accountID)
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", userID)
		_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", node.ID)
	})
	return node.ID, accountID
}

// syncBuffer is a bytes.Buffer safe to hand to a logger while other
// goroutines may still write to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A node service template is copied into app_connections for every account
// placed on the node. A template whose protocol the app must not use (here
// "local", which would serve the panel VM filesystem) is skipped with a
// warning: the account and its other connections are still provisioned, and
// the app stays enabled so it launches with core's agent session.
func TestProvisionAccountConnectionsSkipsProtocolOutsideAllowlist(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openFleetTestDB(t)
	t.Cleanup(func() { _ = db.Close() })

	var logs syncBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	mariadb := "mariadb"
	nodeID, accountID := nodeProvisionFixture(t, db,
		models.NodeService{ServiceType: models.ServiceTypeDatabase, Engine: &mariadb, Protocol: "mysql", Host: "db.example.test", Port: 3306},
		models.NodeService{ServiceType: models.ServiceTypeFileManager, Protocol: "local", Host: "localhost", Port: 0, RootPath: "/"},
	)

	err := service.NewNodeProvisionService(db).ProvisionAccountConnections(t.Context(), accountID, nodeID, "tenant", "/home/tenant")
	require.NoError(t, err)

	conns := repo.NewAppConnectionRepo(db)
	dbConn, err := conns.FindByAccountAndApp(t.Context(), accountID, "db-manager")
	require.NoError(t, err)
	require.NotNil(t, dbConn, "the valid template must still be provisioned")
	assert.Equal(t, "mysql", dbConn.Protocol)
	fmConn, err := conns.FindByAccountAndApp(t.Context(), accountID, "file-manager")
	require.NoError(t, err)
	assert.Nil(t, fmConn, "a refused template must not be stored")

	registry, err := repo.NewAppRegistryRepo(db).ListByAccount(t.Context(), accountID)
	require.NoError(t, err)
	enabled := map[string]bool{}
	for _, entry := range registry {
		enabled[entry.App] = entry.Enabled
	}
	assert.Equal(t, map[string]bool{"db-manager": true, "file-manager": true}, enabled)

	logged := logs.String()
	assert.Contains(t, logged, "level=WARN")
	assert.Contains(t, logged, nodeID.String())
	assert.Contains(t, logged, "app=file-manager")
	assert.Contains(t, logged, "protocol=local")
}

func TestProvisionAccountConnectionsCopiesAllowedTemplates(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openFleetTestDB(t)
	t.Cleanup(func() { _ = db.Close() })

	nodeID, accountID := nodeProvisionFixture(t, db,
		models.NodeService{ServiceType: models.ServiceTypeFileManager, Protocol: "ftp", Host: "ftp.example.test", Port: 21, RootPath: "/srv"},
	)

	require.NoError(t, service.NewNodeProvisionService(db).ProvisionAccountConnections(t.Context(), accountID, nodeID, "tenant", "/home/tenant"))

	conn, err := repo.NewAppConnectionRepo(db).FindByAccountAndApp(t.Context(), accountID, "file-manager")
	require.NoError(t, err)
	require.NotNil(t, conn)
	assert.Equal(t, "ftp", conn.Protocol)
	assert.Equal(t, "/home/tenant", conn.RootPath)
}
