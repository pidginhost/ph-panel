package service_test

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// seedRedisAccount inserts the minimal owner/user/plan/account rows needed
// to exercise LimitChecker.RedisQuotaMB and cleans up via t.Cleanup.
func seedRedisAccount(t *testing.T, db *sql.DB, planRedisMB int, overrideRedisMB *int) uuid.UUID {
	t.Helper()

	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()

	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'owner', 'active')`,
		ownerID, "owner-"+uuid.NewString()[:8], "owner-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "acct-"+uuid.NewString()[:8], "acct-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)

	plan := &models.Plan{
		Name:             "Redis " + uuid.NewString()[:8],
		RedisMaxMemoryMB: planRedisMB,
	}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))

	_, err = db.Exec(`INSERT INTO accounts
		(id, user_id, reseller_id, plan_id, status, main_domain, override_redis_max_memory_mb)
		VALUES ($1, $2, $3, $4, 'active', $5, $6)`,
		accountID, userID, ownerID, plan.ID, "redis-"+uuid.NewString()[:8]+".test", overrideRedisMB)
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", plan.ID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	})
	return accountID
}

func TestRedisQuotaMBFromPlan(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID := seedRedisAccount(t, db, 128, nil)
	checker := service.NewLimitChecker(db)

	got, err := checker.RedisQuotaMB(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, 128, got)
}

func TestRedisQuotaMBOverrideWins(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	overrideMB := 64
	accountID := seedRedisAccount(t, db, 128, &overrideMB)
	checker := service.NewLimitChecker(db)

	got, err := checker.RedisQuotaMB(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, 64, got)
}

func TestRedisQuotaMBNoPlanReturnsZero(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	// Create account with no plan.
	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()

	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'owner', 'active')`,
		ownerID, "owner-"+uuid.NewString()[:8], "owner-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "acct-"+uuid.NewString()[:8], "acct-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)

	_, err = db.Exec(`INSERT INTO accounts
		(id, user_id, reseller_id, plan_id, status, main_domain)
		VALUES ($1, $2, $3, NULL, 'active', $4)`,
		accountID, userID, ownerID, "noplan-"+uuid.NewString()[:8]+".test")
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	})

	checker := service.NewLimitChecker(db)
	got, err := checker.RedisQuotaMB(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, 0, got)
}
