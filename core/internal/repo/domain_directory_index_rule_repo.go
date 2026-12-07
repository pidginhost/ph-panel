package repo

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type DomainDirectoryIndexRuleRepo struct {
	db *sql.DB
}

func NewDomainDirectoryIndexRuleRepo(db *sql.DB) *DomainDirectoryIndexRuleRepo {
	return &DomainDirectoryIndexRuleRepo{db: db}
}

func scanDomainDirectoryIndexRule(row interface {
	Scan(dest ...interface{}) error
}) (*models.DomainDirectoryIndexRule, error) {
	r := &models.DomainDirectoryIndexRule{}
	err := row.Scan(&r.ID, &r.AccountID, &r.DomainID, &r.Path, &r.Mode, &r.CreatedAt)
	return r, err
}

// ListByDomain returns the domain's per-directory index rules ordered by
// path. nginx resolves precedence by longest matching prefix regardless of
// config order, so path order is purely for stable display and rendering.
func (r *DomainDirectoryIndexRuleRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.DomainDirectoryIndexRule, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, path, mode, created_at
		 FROM domain_directory_index_rules WHERE domain_id=$1
		 ORDER BY path`,
		domainID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var rules []models.DomainDirectoryIndexRule
	for rows.Next() {
		rule, err := scanDomainDirectoryIndexRule(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, *rule)
	}
	return rules, rows.Err()
}

func (r *DomainDirectoryIndexRuleRepo) CountByDomain(ctx context.Context, domainID uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM domain_directory_index_rules WHERE domain_id=$1`, domainID).Scan(&n)
	return n, err
}

func (r *DomainDirectoryIndexRuleRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DomainDirectoryIndexRule, error) {
	rule, err := scanDomainDirectoryIndexRule(r.db.QueryRowContext(ctx,
		`SELECT id, account_id, domain_id, path, mode, created_at
		 FROM domain_directory_index_rules WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rule, err
}

func (r *DomainDirectoryIndexRuleRepo) Create(ctx context.Context, rule *models.DomainDirectoryIndexRule) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO domain_directory_index_rules (account_id, domain_id, path, mode)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id, created_at`,
		rule.AccountID, rule.DomainID, rule.Path, rule.Mode,
	).Scan(&rule.ID, &rule.CreatedAt)
}

func (r *DomainDirectoryIndexRuleRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM domain_directory_index_rules WHERE id=$1`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
