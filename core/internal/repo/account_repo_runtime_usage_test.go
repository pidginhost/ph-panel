package repo_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedRuntimeUsageAccount creates the minimum rows the accounts FK
// chain needs, places the account on a fresh node, and returns a
// cleanup that removes them in reverse order.
func seedRuntimeUsageAccount(t *testing.T, db *sql.DB) (nodeID, accountID uuid.UUID, cleanup func()) {
	t.Helper()
	nodeID, cleanupNode := createTestNode(t, db)
	ownerID := uuid.New()
	userID := uuid.New()
	accountID = uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		ownerID, "ro-"+uuid.NewString()[:8], "ro-"+uuid.NewString()[:8]+"@usage.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		userID, "ru-"+uuid.NewString()[:8], "ru-"+uuid.NewString()[:8]+"@usage.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, plan_id, node_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, $4, 'active', $5)`,
		accountID, userID, ownerID, nodeID, "usage-"+uuid.NewString()[:8]+".test")
	require.NoError(t, err)
	return nodeID, accountID, func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
		cleanupNode()
	}
}

// cpu_pct_5min is double precision, but the sentinel comparison
// "$2 < 0" let Postgres infer the parameter as integer, so lib/pq sent
// a fractional CPU reading as text for an integer column and the whole
// statement failed with 22P02. Every tenant_usage event carrying CPU
// was dropped, taking concurrent_procs and error_count_5min with it.
func TestAccountRepoUpdateRuntimeUsageAcceptsFractionalCPU(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, accountID, cleanup := seedRuntimeUsageAccount(t, db)
	defer cleanup()

	r := repo.NewAccountRepo(db)
	require.NoError(t, r.UpdateRuntimeUsage(t.Context(), nodeID, accountID, 0.03, 4, 7))

	var cpu float64
	var procs, errors int
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT cpu_pct_5min, concurrent_procs, error_count_5min FROM accounts WHERE id = $1`,
		accountID).Scan(&cpu, &procs, &errors))
	assert.InDelta(t, 0.03, cpu, 0.0001)
	assert.Equal(t, 4, procs)
	assert.Equal(t, 7, errors)
}

// The negative sentinel still means "leave this column alone".
func TestAccountRepoUpdateRuntimeUsageKeepsSentinelColumns(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, accountID, cleanup := seedRuntimeUsageAccount(t, db)
	defer cleanup()

	r := repo.NewAccountRepo(db)
	require.NoError(t, r.UpdateRuntimeUsage(t.Context(), nodeID, accountID, 1.5, 9, 3))
	require.NoError(t, r.UpdateRuntimeUsage(t.Context(), nodeID, accountID, -1, -1, 11))

	var cpu float64
	var procs, errors int
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT cpu_pct_5min, concurrent_procs, error_count_5min FROM accounts WHERE id = $1`,
		accountID).Scan(&cpu, &procs, &errors))
	assert.InDelta(t, 1.5, cpu, 0.0001, "a negative cpu reading must not clobber the stored value")
	assert.Equal(t, 9, procs)
	assert.Equal(t, 11, errors)
}
