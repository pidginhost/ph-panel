package admin_test

import (
	"database/sql"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/pidginhost/ph-panel/core"
	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestListAccountMigrationsFiltersByAccount(t *testing.T) {
	r, dbConn, ownerID := setupTestRouter(t)
	t.Cleanup(func() { require.NoError(t, dbConn.Close()) })
	migrateAdminTestDB(t, dbConn)

	sourceID := seedMigrationNode(t, dbConn, "source")
	destID := seedMigrationNode(t, dbConn, "dest")
	username := "migacct-" + uuid.NewString()[:8]
	accountID := seedMigrationAccount(t, dbConn, ownerID, sourceID, username)
	otherAccountID := seedMigrationAccount(t, dbConn, ownerID, sourceID, "othermig-"+uuid.NewString()[:8])
	migrationID := seedMigrationRow(t, dbConn, accountID, sourceID, destID, models.AccountMigrationStatusSuccess, models.AccountMigrationPhaseCompleted)
	seedMigrationRow(t, dbConn, otherAccountID, sourceID, destID, models.AccountMigrationStatusFailed, models.AccountMigrationPhaseRestoringDestination)

	req := httptest.NewRequest("GET", "/account-migrations?account_id="+accountID.String(), nil)
	req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data []struct {
			ID             string `json:"id"`
			AccountID      string `json:"account_id"`
			Username       string `json:"username"`
			SourceNodeName string `json:"source_node_name"`
			DestNodeName   string `json:"dest_node_name"`
			Status         string `json:"status"`
			Phase          string `json:"phase"`
		} `json:"data"`
		Meta struct {
			Total int `json:"total"`
		} `json:"meta"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	require.Len(t, resp.Data, 1)
	assert.Equal(t, 1, resp.Meta.Total)
	assert.Equal(t, migrationID.String(), resp.Data[0].ID)
	assert.Equal(t, accountID.String(), resp.Data[0].AccountID)
	assert.Equal(t, username, resp.Data[0].Username)
	assert.Contains(t, resp.Data[0].SourceNodeName, "source")
	assert.Contains(t, resp.Data[0].DestNodeName, "dest")
	assert.Equal(t, models.AccountMigrationStatusSuccess, resp.Data[0].Status)
}

func migrateAdminTestDB(t *testing.T, dbConn *sql.DB) {
	t.Helper()
	_ = dbConn // schema bootstrap is handled centrally via ensureAdminTestSchema; keeping the parameter avoids touching every caller.
	migrationsDir, err := fs.Sub(core.MigrationsFS, "migrations")
	require.NoError(t, err)
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	require.NoError(t, coredb.RunMigrations(dsn, migrationsDir))
}

func seedMigrationNode(t *testing.T, dbConn *sql.DB, name string) uuid.UUID {
	t.Helper()
	node := &models.Node{
		Name:        "mig-" + name + "-" + uuid.NewString()[:8],
		Hostname:    name + ".mig.test",
		IPAddress:   "10.20.30.40",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 100,
		AgentURL:    "bufnet://" + name,
		AgentToken:  "tok",
	}
	require.NoError(t, repo.NewNodeRepo(dbConn).Create(t.Context(), node))
	t.Cleanup(func() {
		_, err := dbConn.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID)
		require.NoError(t, err)
	})
	return node.ID
}

func seedMigrationAccount(t *testing.T, dbConn *sql.DB, ownerID, nodeID uuid.UUID, username string) uuid.UUID {
	t.Helper()
	userID := uuid.New()
	_, err := dbConn.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`, userID, username, username+"@test.local")
	require.NoError(t, err)
	accountID := uuid.New()
	_, err = dbConn.Exec(`INSERT INTO accounts (id, user_id, reseller_id, node_id, main_domain, home_dir, status)
		VALUES ($1, $2, $3, $4, $5, $6, 'active')`,
		accountID, userID, ownerID, nodeID, username+".test", "/home/"+username)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := dbConn.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
		require.NoError(t, err)
		_, err = dbConn.Exec(`DELETE FROM users WHERE id = $1`, userID)
		require.NoError(t, err)
	})
	return accountID
}

func seedMigrationRow(t *testing.T, dbConn *sql.DB, accountID, sourceID, destID uuid.UUID, status, phase string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	var finished any
	if status != models.AccountMigrationStatusRunning {
		finished = "NOW()"
	}
	if finished == nil {
		_, err := dbConn.Exec(`INSERT INTO account_migrations
			(id, account_id, source_node_id, dest_node_id, status, phase)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			id, accountID, sourceID, destID, status, phase)
		require.NoError(t, err)
	} else {
		_, err := dbConn.Exec(`INSERT INTO account_migrations
			(id, account_id, source_node_id, dest_node_id, status, phase, finished_at)
			VALUES ($1, $2, $3, $4, $5, $6, NOW())`,
			id, accountID, sourceID, destID, status, phase)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		_, err := dbConn.Exec(`DELETE FROM account_migrations WHERE id = $1`, id)
		require.NoError(t, err)
	})
	return id
}
