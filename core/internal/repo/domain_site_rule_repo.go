package repo

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type DomainSiteRuleRepo struct {
	db *sql.DB
}

func NewDomainSiteRuleRepo(db *sql.DB) *DomainSiteRuleRepo {
	return &DomainSiteRuleRepo{db: db}
}

const domainSiteRuleColumns = `id, account_id, domain_id, kind, path, name, value, created_at`

func scanDomainSiteRule(row interface {
	Scan(dest ...interface{}) error
}) (*models.DomainSiteRule, error) {
	r := &models.DomainSiteRule{}
	err := row.Scan(&r.ID, &r.AccountID, &r.DomainID, &r.Kind, &r.Path, &r.Name, &r.Value, &r.CreatedAt)
	return r, err
}

// ListByDomain returns the domain's rules in the order they were added,
// which is the order the node applies header rules in.
func (r *DomainSiteRuleRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.DomainSiteRule, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+domainSiteRuleColumns+` FROM domain_site_rules WHERE domain_id=$1 ORDER BY created_at, id`,
		domainID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	rules := []models.DomainSiteRule{}
	for rows.Next() {
		rule, err := scanDomainSiteRule(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, *rule)
	}
	return rules, rows.Err()
}

func (r *DomainSiteRuleRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DomainSiteRule, error) {
	rule, err := scanDomainSiteRule(r.db.QueryRowContext(ctx,
		`SELECT `+domainSiteRuleColumns+` FROM domain_site_rules WHERE id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return rule, err
}

func (r *DomainSiteRuleRepo) Create(ctx context.Context, rule *models.DomainSiteRule) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO domain_site_rules (account_id, domain_id, kind, path, name, value)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id, created_at`,
		rule.AccountID, rule.DomainID, rule.Kind, rule.Path, rule.Name, rule.Value,
	).Scan(&rule.ID, &rule.CreatedAt)
}

func (r *DomainSiteRuleRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM domain_site_rules WHERE id=$1`, id)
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

// SetSetting stores a one-per-domain setting row (asset_cache,
// canonical_name). An empty value removes it.
func (r *DomainSiteRuleRepo) SetSetting(ctx context.Context, accountID, domainID uuid.UUID, kind, value string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx, `DELETE FROM domain_site_rules WHERE domain_id=$1 AND kind=$2`, domainID, kind); err != nil {
		return err
	}
	if value != "" {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO domain_site_rules (account_id, domain_id, kind, value) VALUES ($1, $2, $3, $4)`,
			accountID, domainID, kind, value); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CanonicalNameTaken reports whether name is the www name of a domain with
// a preferred name, which serves it.
func (r *DomainSiteRuleRepo) CanonicalNameTaken(ctx context.Context, name string) (bool, error) {
	var taken bool
	err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM domain_site_rules s JOIN domains d ON d.id = s.domain_id
		   WHERE s.kind = 'canonical_name' AND d.status <> 'deleted'
		     AND lower('www.' || d.name) = lower($1))`, name).Scan(&taken)
	return taken, err
}
