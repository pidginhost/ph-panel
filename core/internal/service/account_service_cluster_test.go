package service_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestCreateAccount_AssignsPostgreSQLClusterWhenAvailable(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	skipIfEligiblePostgreSQLClusterExists(t, db)

	cr := repo.NewDbClusterRepo(db)
	cluster := newClusterRow(t, db, cr, "postgresql")
	memberID := seedClusterMemberNode(t, db, "bufnet://pg-account-create")
	require.NoError(t, cr.AddMember(t.Context(), &models.DbClusterMember{
		ClusterID:   cluster.ID,
		NodeID:      memberID,
		PatroniName: "pg-account",
		RestURL:     "http://10.0.0.1:8008",
	}))
	nodeID := seedNode(t, db)

	ownerID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@svc.test")
	require.NoError(t, err)
	defer func() { _, _ = db.Exec("DELETE FROM users WHERE id = $1", ownerID) }()

	svc := service.NewAccountService(db, nil, service.NewEventDispatcher())
	acct, user, err := svc.CreateAccount(t.Context(), service.CreateAccountInput{
		Username:   "u-" + uuid.NewString()[:8],
		Email:      "u-" + uuid.NewString()[:8] + "@svc.test",
		Password:   "supersecret",
		ResellerID: ownerID,
		NodeID:     &nodeID,
	})
	require.NoError(t, err)
	defer func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", acct.ID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", user.ID)
	}()

	require.NotNil(t, acct.DbClusterID, "new account should be placed on the available PostgreSQL cluster")
	require.Equal(t, cluster.ID, *acct.DbClusterID)

	local, localUser, err := svc.CreateAccount(t.Context(), service.CreateAccountInput{
		Username: "local-" + uuid.NewString()[:8], Email: "local-" + uuid.NewString()[:8] + "@svc.test",
		Password: "supersecret", ResellerID: ownerID, NodeID: &nodeID, NodeLocalDatabases: true,
	})
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec("DELETE FROM accounts WHERE id = $1", local.ID)
		require.NoError(t, err)
		_, err = db.Exec("DELETE FROM users WHERE id = $1", localUser.ID)
		require.NoError(t, err)
	}()
	require.Nil(t, local.DbClusterID, "an archive import must provision databases on the node that holds its dumps")
}

func TestCreateAccount_MemberlessClusterLeavesNull(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	skipIfEligiblePostgreSQLClusterExists(t, db)

	cr := repo.NewDbClusterRepo(db)
	_ = newClusterRow(t, db, cr, "postgresql")

	nodeID := seedNode(t, db)
	ownerID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`, ownerID, "o-"+uuid.NewString()[:8], "o-"+uuid.NewString()[:8]+"@svc.test")
	require.NoError(t, err)
	defer func() { _, _ = db.Exec("DELETE FROM users WHERE id = $1", ownerID) }()

	svc := service.NewAccountService(db, nil, service.NewEventDispatcher())
	acct, user, err := svc.CreateAccount(t.Context(), service.CreateAccountInput{
		Username:   "u-" + uuid.NewString()[:8],
		Email:      "u-" + uuid.NewString()[:8] + "@svc.test",
		Password:   "supersecret",
		ResellerID: ownerID,
		NodeID:     &nodeID,
	})
	require.NoError(t, err)
	defer func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", acct.ID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", user.ID)
	}()

	require.Nil(t, acct.DbClusterID, "memberless cluster is not ready, account must stay node-local")
}

func skipIfEligiblePostgreSQLClusterExists(t *testing.T, db *sql.DB) {
	t.Helper()
	cluster, err := repo.NewDbClusterRepo(db).PickWithCapacity(t.Context(), models.DbClusterEnginePostgreSQL)
	require.NoError(t, err)
	if cluster != nil {
		t.Skipf("skipping against database with existing eligible PostgreSQL cluster %s", cluster.ID)
	}
}
