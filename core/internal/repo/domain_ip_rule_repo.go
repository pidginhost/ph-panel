package repo

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type DomainIPRuleRepo struct {
	db *sql.DB
}

func NewDomainIPRuleRepo(db *sql.DB) *DomainIPRuleRepo {
	return &DomainIPRuleRepo{db: db}
}

func scanDomainIPRule(row interface {
	Scan(dest ...interface{}) error
}) (*models.DomainIPRule, error) {
	r := &models.DomainIPRule{}
	err := row.Scan(&r.ID, &r.AccountID, &r.DomainID, &r.CIDR, &r.Action, &r.CreatedAt)
	return r, err
}

// ListByDomain returns the domain's IP rules in insertion order, which
// is the order nginx evaluates allow/deny (first match wins).
func (r *DomainIPRuleRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.DomainIPRule, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, cidr, action, created_at
		 FROM domain_ip_rules WHERE domain_id=$1
		 ORDER BY created_at, id`,
		domainID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var rules []models.DomainIPRule
	for rows.Next() {
		rule, err := scanDomainIPRule(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, *rule)
	}
	return rules, rows.Err()
}

func (r *DomainIPRuleRepo) CountByDomain(ctx context.Context, domainID uuid.UUID) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM domain_ip_rules WHERE domain_id=$1`, domainID).Scan(&n)
	return n, err
}

func (r *DomainIPRuleRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DomainIPRule, error) {
	rule, err := scanDomainIPRule(r.db.QueryRowContext(ctx,
		`SELECT id, account_id, domain_id, cidr, action, created_at
		 FROM domain_ip_rules WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rule, err
}

func (r *DomainIPRuleRepo) Create(ctx context.Context, rule *models.DomainIPRule) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO domain_ip_rules (account_id, domain_id, cidr, action)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id, created_at`,
		rule.AccountID, rule.DomainID, rule.CIDR, rule.Action,
	).Scan(&rule.ID, &rule.CreatedAt)
}

func (r *DomainIPRuleRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM domain_ip_rules WHERE id=$1`, id)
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
