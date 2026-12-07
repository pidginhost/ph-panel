package repo

import (
	"context"
	"database/sql"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type OnboardingRepo struct {
	db *sql.DB
}

func NewOnboardingRepo(db *sql.DB) *OnboardingRepo {
	return &OnboardingRepo{db: db}
}

func (r *OnboardingRepo) Find(ctx context.Context, accountID uuid.UUID) (*models.AccountOnboardingState, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT account_id, skipped_at, completed_at, created_at, updated_at
		 FROM account_onboarding_states WHERE account_id=$1`, accountID)
	var s models.AccountOnboardingState
	err := row.Scan(&s.AccountID, &s.SkippedAt, &s.CompletedAt, &s.CreatedAt, &s.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &s, err
}

func (r *OnboardingRepo) Skip(ctx context.Context, accountID uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO account_onboarding_states (account_id, skipped_at, updated_at)
		 VALUES ($1, NOW(), NOW())
		 ON CONFLICT (account_id) DO UPDATE
		 SET skipped_at=NOW(), updated_at=NOW()`,
		accountID)
	return err
}

func (r *OnboardingRepo) Complete(ctx context.Context, accountID uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO account_onboarding_states (account_id, completed_at, updated_at)
		 VALUES ($1, NOW(), NOW())
		 ON CONFLICT (account_id) DO UPDATE
		 SET completed_at=NOW(), updated_at=NOW()`,
		accountID)
	return err
}

func (r *OnboardingRepo) Resume(ctx context.Context, accountID uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO account_onboarding_states (account_id, skipped_at, completed_at, updated_at)
		 VALUES ($1, NULL, NULL, NOW())
		 ON CONFLICT (account_id) DO UPDATE
		 SET skipped_at=NULL, completed_at=NULL, updated_at=NOW()`,
		accountID)
	return err
}
