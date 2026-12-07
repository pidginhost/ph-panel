package service

import (
	"context"
	"database/sql"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// WhitelabelResolver computes the whitelabel branding that effectively
// applies to a user or account, gated by the reseller/owner's plan
// capability (models.PlanFeatureWhitelabel).
//
// A reseller's own branding is only used if their plan grants the
// feature:whitelabel capability. When it doesn't (or the reseller/plan
// can't be resolved), resolution "looks upper": parent reseller (subject
// to the same gate) → owner/system default. Owners are never gated - their
// branding always applies if set.
type WhitelabelResolver struct {
	db         *sql.DB
	users      *repo.UserRepo
	plans      *repo.PlanRepo
	accounts   *repo.AccountRepo
	whitelabel *repo.WhitelabelRepo
}

// NewWhitelabelResolver builds a WhitelabelResolver backed by the given DB.
func NewWhitelabelResolver(db *sql.DB) *WhitelabelResolver {
	return &WhitelabelResolver{
		db:         db,
		users:      repo.NewUserRepo(db),
		plans:      repo.NewPlanRepo(db),
		accounts:   repo.NewAccountRepo(db),
		whitelabel: repo.NewWhitelabelRepo(db),
	}
}

// resellerCanWhitelabel reports whether resellerUserID is allowed to apply
// its own whitelabel branding. Owners always can. Resellers can only if
// their assigned plan has the feature:whitelabel capability. Any lookup
// failure (missing user, no plan assigned, missing plan) fails closed
// (false) so that resolution looks upper instead of leaking branding.
func (s *WhitelabelResolver) resellerCanWhitelabel(ctx context.Context, resellerUserID uuid.UUID) bool {
	u, err := s.users.FindByID(ctx, resellerUserID)
	if err != nil || u == nil {
		return false
	}
	if u.Role == models.RoleOwner {
		return true
	}
	if u.PlanID == nil {
		return false
	}
	plan, err := s.plans.FindByID(ctx, *u.PlanID)
	if err != nil || plan == nil {
		return false
	}
	return models.PlanHasFeature(plan, models.PlanFeatureWhitelabel)
}

// ownerSettings returns the system owner's whitelabel settings (or nil if
// there is no owner, or the owner has none configured).
func (s *WhitelabelResolver) ownerSettings(ctx context.Context) (*models.WhitelabelSettings, error) {
	var ownerID uuid.UUID
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM users WHERE role = 'owner' LIMIT 1`,
	).Scan(&ownerID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return s.whitelabel.GetByUserID(ctx, ownerID)
}

// EffectiveForUser returns the whitelabel settings that apply to userID.
// Cascade: own settings (capability-gated for resellers) → parent's
// settings (capability-gated) → owner/system default.
func (s *WhitelabelResolver) EffectiveForUser(ctx context.Context, userID uuid.UUID, role string, parentID *uuid.UUID) (*models.WhitelabelSettings, error) {
	switch role {
	case models.RoleOwner:
		own, err := s.whitelabel.GetByUserID(ctx, userID)
		if err != nil {
			return nil, err
		}
		if own != nil {
			return own, nil
		}
	case models.RoleReseller:
		if s.resellerCanWhitelabel(ctx, userID) {
			own, err := s.whitelabel.GetByUserID(ctx, userID)
			if err != nil {
				return nil, err
			}
			if own != nil {
				return own, nil
			}
		}
	}

	if parentID != nil && s.resellerCanWhitelabel(ctx, *parentID) {
		parent, err := s.whitelabel.GetByUserID(ctx, *parentID)
		if err != nil {
			return nil, err
		}
		if parent != nil {
			return parent, nil
		}
	}

	return s.ownerSettings(ctx)
}

// EffectiveForAccount returns the whitelabel settings that apply to the
// given account, for use in tenant-facing surfaces (e.g. the suspended-page
// branding lookup). Cascade: the account's reseller (capability-gated) →
// owner/system default.
func (s *WhitelabelResolver) EffectiveForAccount(ctx context.Context, accountID uuid.UUID) (*models.WhitelabelSettings, error) {
	account, err := s.accounts.FindByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return s.ownerSettings(ctx)
	}

	if account.ResellerID != uuid.Nil && s.resellerCanWhitelabel(ctx, account.ResellerID) {
		reseller, err := s.whitelabel.GetByUserID(ctx, account.ResellerID)
		if err != nil {
			return nil, err
		}
		if reseller != nil {
			return reseller, nil
		}
	}

	return s.ownerSettings(ctx)
}
