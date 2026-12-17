package repo

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type DomainSiteRuleRepo struct {
	db DBTX
}

func NewDomainSiteRuleRepo(db DBTX) *DomainSiteRuleRepo {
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
		`INSERT INTO domain_site_rules (account_id, domain_id, kind, path, name, value, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp())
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
	return inTx(ctx, r.db, func(tx DBTX) error {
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
		return nil
	})
}

// LockSiteDomain serializes a site's limit and location checks with the
// write. Preferred names share the domain and subdomain admission lock.
func LockSiteDomain(ctx context.Context, tx *sql.Tx, accountID, domainID uuid.UUID, claimName bool) (*models.Domain, error) {
	if _, err := NewAccountRepo(tx).FindByIDForUpdate(ctx, accountID); err != nil {
		return nil, err
	}
	if claimName {
		if err := lockDomainNames(ctx, tx); err != nil {
			return nil, err
		}
	}
	d, err := NewDomainRepo(tx).FindByIDForUpdate(ctx, domainID)
	if err != nil {
		return nil, err
	}
	if d == nil || d.AccountID != accountID || d.Status == models.DomainStatusDeleted {
		return nil, sql.ErrNoRows
	}
	return d, nil
}

// FrontControllerConflict checks all locations the agent renders with
// the same prefix, including redirects that preserve the request path.
func (r *DomainSiteRuleRepo) FrontControllerConflict(ctx context.Context, d *models.Domain, path string) (string, error) {
	if path == "/" {
		return "", nil
	}
	dirs, err := NewProtectedDirectoryRepo(r.db).ListPathsByDomain(ctx, d.AccountID, d.ID)
	if err != nil {
		return "", err
	}
	if models.FrontControllerInsideProtected(path, dirs) {
		return "site_rule_overlaps_protected_directory", nil
	}
	var listing, redirect bool
	err = r.db.QueryRowContext(ctx, `SELECT
      EXISTS(SELECT 1 FROM domain_directory_index_rules WHERE domain_id=$1 AND path=$2),
      EXISTS(SELECT 1 FROM domain_redirects WHERE domain_id=$1 AND preserve_path AND source_path=$2||'/')`, d.ID, path).Scan(&listing, &redirect)
	if err != nil {
		return "", err
	}
	if listing {
		return "site_rule_overlaps_directory_index_rule", nil
	}
	if redirect {
		return "site_rule_overlaps_redirect", nil
	}
	return "", nil
}
