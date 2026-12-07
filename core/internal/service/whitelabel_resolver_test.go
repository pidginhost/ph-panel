package service_test

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func setupWhitelabelResolverDB(t *testing.T) *sql.DB {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}
	// Registered first so it runs last (t.Cleanup is LIFO): every seed
	// helper below registers its own DELETE cleanup, which needs a live
	// connection. A plain `defer db.Close()` in the test body would close
	// the connection before those Cleanup callbacks run, making the
	// deletes fail silently and leak rows across test runs.
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

// seedWhitelabelUser inserts a minimal user row with the given role and
// plan, returning the created user. Cleanup deletes it (whitelabel_settings
// and accounts referencing it must be cleaned up by the caller first, since
// FKs don't cascade for accounts.reseller_id).
func seedWhitelabelUser(t *testing.T, db *sql.DB, role string, planID *uuid.UUID) *models.User {
	t.Helper()
	suffix := uuid.NewString()[:8]
	u := &models.User{
		Email:        "wl-" + suffix + "@example.test",
		Username:     "wl-" + suffix,
		PasswordHash: "x",
		Role:         role,
		PlanID:       planID,
		DisplayName:  "WL Test " + suffix,
		Status:       models.StatusActive,
	}
	if err := repo.NewUserRepo(db).Create(t.Context(), u); err != nil {
		t.Fatalf("seed %s user: %v", role, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, u.ID)
	})
	return u
}

func seedWhitelabelPlan(t *testing.T, db *sql.DB, hasFeature bool) *models.Plan {
	t.Helper()
	var apps pq.StringArray
	if hasFeature {
		apps = pq.StringArray{models.PlanFeatureWhitelabel}
	}
	p := &models.Plan{
		Name:        "WL Plan " + uuid.NewString()[:8],
		AppsEnabled: apps,
	}
	if err := repo.NewPlanRepo(db).Create(t.Context(), p); err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM plans WHERE id = $1`, p.ID)
	})
	return p
}

func seedWhitelabelAccount(t *testing.T, db *sql.DB, resellerID uuid.UUID) uuid.UUID {
	t.Helper()
	suffix := uuid.NewString()[:8]
	accountUserID := uuid.New()
	if _, err := db.Exec(
		`INSERT INTO users (id, username, email, password_hash, role, status)
		 VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		accountUserID, "wla-"+suffix, "wla-"+suffix+"@example.test",
	); err != nil {
		t.Fatalf("seed account user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, accountUserID)
	})

	accountID := uuid.New()
	if _, err := db.Exec(
		`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain)
		 VALUES ($1, $2, $3, 'active', $4)`,
		accountID, accountUserID, resellerID, "wla-"+suffix+".test",
	); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
	})
	return accountID
}

func setWhitelabelBrand(t *testing.T, db *sql.DB, userID uuid.UUID, brand string) {
	t.Helper()
	wl := repo.NewWhitelabelRepo(db)
	if err := wl.Upsert(t.Context(), &models.WhitelabelSettings{UserID: userID, BrandName: brand}); err != nil {
		t.Fatalf("seed whitelabel settings for %s: %v", userID, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM whitelabel_settings WHERE user_id = $1`, userID)
	})
}

// TestWhitelabelResolver_CapabilityGating verifies that a reseller's own
// whitelabel branding only applies when their plan grants
// feature:whitelabel; otherwise resolution looks upper to the system owner.
// This applies both when resolving for the reseller's own user (panel UI)
// and for accounts owned by that reseller (e.g. a future suspended-page
// branding lookup).
func TestWhitelabelResolver_CapabilityGating(t *testing.T) {
	db := setupWhitelabelResolverDB(t)

	ctx := context.Background()
	resolver := service.NewWhitelabelResolver(db)

	// The resolver falls back to "the" system owner via
	// `SELECT id FROM users WHERE role = 'owner' LIMIT 1`, same as the
	// pre-existing repo.WhitelabelRepo.GetEffective. In this shared test DB
	// there may already be several owner rows left over from other tests,
	// so pin known branding on whichever one the resolver will actually
	// pick, rather than assuming a freshly-created owner wins.
	var ownerID uuid.UUID
	if err := db.QueryRowContext(ctx, `SELECT id FROM users WHERE role = 'owner' LIMIT 1`).Scan(&ownerID); err != nil {
		t.Fatalf("no owner user in test DB: %v", err)
	}
	ownerBrand := "Owner Brand " + uuid.NewString()[:8]
	setWhitelabelBrand(t, db, ownerID, ownerBrand)

	capablePlan := seedWhitelabelPlan(t, db, true)
	incapablePlan := seedWhitelabelPlan(t, db, false)

	capableReseller := seedWhitelabelUser(t, db, models.RoleReseller, &capablePlan.ID)
	incapableReseller := seedWhitelabelUser(t, db, models.RoleReseller, &incapablePlan.ID)

	capableBrand := "Capable Reseller Brand " + uuid.NewString()[:8]
	incapableBrand := "Incapable Reseller Brand " + uuid.NewString()[:8]
	setWhitelabelBrand(t, db, capableReseller.ID, capableBrand)
	setWhitelabelBrand(t, db, incapableReseller.ID, incapableBrand)

	capableAccountID := seedWhitelabelAccount(t, db, capableReseller.ID)
	incapableAccountID := seedWhitelabelAccount(t, db, incapableReseller.ID)

	t.Run("capable reseller EffectiveForUser returns own brand", func(t *testing.T) {
		s, err := resolver.EffectiveForUser(ctx, capableReseller.ID, models.RoleReseller, nil)
		if err != nil {
			t.Fatalf("EffectiveForUser: %v", err)
		}
		if s == nil || s.BrandName != capableBrand {
			t.Fatalf("EffectiveForUser(capable reseller) brand = %+v, want %q", s, capableBrand)
		}
	})

	t.Run("capable reseller EffectiveForAccount returns reseller brand", func(t *testing.T) {
		s, err := resolver.EffectiveForAccount(ctx, capableAccountID)
		if err != nil {
			t.Fatalf("EffectiveForAccount: %v", err)
		}
		if s == nil || s.BrandName != capableBrand {
			t.Fatalf("EffectiveForAccount(capable reseller's account) brand = %+v, want %q", s, capableBrand)
		}
	})

	t.Run("incapable reseller EffectiveForUser looks upper to owner", func(t *testing.T) {
		s, err := resolver.EffectiveForUser(ctx, incapableReseller.ID, models.RoleReseller, nil)
		if err != nil {
			t.Fatalf("EffectiveForUser: %v", err)
		}
		if s == nil || s.BrandName != ownerBrand {
			t.Fatalf("EffectiveForUser(incapable reseller) brand = %+v, want owner brand %q (not %q)", s, ownerBrand, incapableBrand)
		}
	})

	t.Run("incapable reseller EffectiveForAccount looks upper to owner", func(t *testing.T) {
		s, err := resolver.EffectiveForAccount(ctx, incapableAccountID)
		if err != nil {
			t.Fatalf("EffectiveForAccount: %v", err)
		}
		if s == nil || s.BrandName != ownerBrand {
			t.Fatalf("EffectiveForAccount(incapable reseller's account) brand = %+v, want owner brand %q (not %q)", s, ownerBrand, incapableBrand)
		}
	})
}

// TestWhitelabelResolver_OwnerNeverGated verifies the capability gate only
// applies to resellers: an owner's own branding always applies when set,
// regardless of plan.
func TestWhitelabelResolver_OwnerNeverGated(t *testing.T) {
	db := setupWhitelabelResolverDB(t)

	ctx := context.Background()
	resolver := service.NewWhitelabelResolver(db)

	owner := seedWhitelabelUser(t, db, models.RoleOwner, nil)
	brand := "Solo Owner Brand " + uuid.NewString()[:8]
	setWhitelabelBrand(t, db, owner.ID, brand)

	s, err := resolver.EffectiveForUser(ctx, owner.ID, models.RoleOwner, nil)
	if err != nil {
		t.Fatalf("EffectiveForUser: %v", err)
	}
	if s == nil || s.BrandName != brand {
		t.Fatalf("EffectiveForUser(owner) brand = %+v, want %q", s, brand)
	}
}

// TestWhitelabelResolver_ParentCascadeGated verifies EffectiveForUser also
// gates the parent-reseller hop: a sub-user under an incapable parent
// reseller looks all the way up to the owner, not to the incapable parent.
func TestWhitelabelResolver_ParentCascadeGated(t *testing.T) {
	db := setupWhitelabelResolverDB(t)

	ctx := context.Background()
	resolver := service.NewWhitelabelResolver(db)

	var ownerID uuid.UUID
	if err := db.QueryRowContext(ctx, `SELECT id FROM users WHERE role = 'owner' LIMIT 1`).Scan(&ownerID); err != nil {
		t.Fatalf("no owner user in test DB: %v", err)
	}
	ownerBrand := "Owner Brand " + uuid.NewString()[:8]
	setWhitelabelBrand(t, db, ownerID, ownerBrand)

	incapablePlan := seedWhitelabelPlan(t, db, false)
	parentReseller := seedWhitelabelUser(t, db, models.RoleReseller, &incapablePlan.ID)
	setWhitelabelBrand(t, db, parentReseller.ID, "Parent Brand "+uuid.NewString()[:8])

	// A tenant account user has no whitelabel row of its own; resolution
	// depends entirely on the parentID cascade.
	tenant := seedWhitelabelUser(t, db, models.RoleAccount, nil)

	s, err := resolver.EffectiveForUser(ctx, tenant.ID, models.RoleAccount, &parentReseller.ID)
	if err != nil {
		t.Fatalf("EffectiveForUser: %v", err)
	}
	if s == nil || s.BrandName != ownerBrand {
		t.Fatalf("EffectiveForUser(tenant of incapable parent) brand = %+v, want owner brand %q", s, ownerBrand)
	}
}
