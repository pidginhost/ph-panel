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

// A database for an install at a domain is refused once the domain has
// static hosting on, checked under the account lock that inserts it.
func TestAddSiteDatabaseRefusesAStaticSite(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID := seedRedisAccount(t, db, 0, nil)
	domain := &models.Domain{AccountID: accountID, Name: "static-" + uuid.NewString()[:8] + ".test",
		Type: models.DomainTypeAddon, DocumentRoot: "public_html", Status: models.DomainStatusActive}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), domain))
	checker := service.NewLimitChecker(db)
	row := func(path string) *models.Database {
		name := "wp_" + uuid.NewString()[:8]
		return &models.Database{AccountID: accountID, DomainID: &domain.ID, InstallPath: path,
			Name: name, Engine: "mariadb", Username: name}
	}

	require.NoError(t, service.RefuseStaticSite(t.Context(), db, domain.ID))
	require.NoError(t, checker.AddSiteDatabase(t.Context(), row("/a")))

	require.NoError(t, repo.NewStaticSiteRepo(db).Upsert(t.Context(), &models.StaticSite{DomainID: domain.ID, SPAMode: models.StaticSPAModeAuto}))
	require.ErrorIs(t, service.RefuseStaticSite(t.Context(), db, domain.ID), service.ErrStaticSiteEnabled)
	refused := row("/b")
	require.ErrorIs(t, checker.AddSiteDatabase(t.Context(), refused), service.ErrStaticSiteEnabled)
	rows, err := repo.NewDatabaseRepo(db).ListByDomain(t.Context(), domain.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1, "the refused database is not stored")

	require.NoError(t, checker.AddDatabase(t.Context(), row("sub/docroot")), "a subdomain install is not refused")
}
