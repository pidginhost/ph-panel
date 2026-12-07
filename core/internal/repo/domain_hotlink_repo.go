package repo

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type DomainHotlinkRepo struct {
	db *sql.DB
}

func NewDomainHotlinkRepo(db *sql.DB) *DomainHotlinkRepo {
	return &DomainHotlinkRepo{db: db}
}

// GetByDomain returns the domain's hotlink protection, or (nil, nil)
// when none is configured.
func (r *DomainHotlinkRepo) GetByDomain(ctx context.Context, domainID uuid.UUID) (*models.DomainHotlinkProtection, error) {
	hp := &models.DomainHotlinkProtection{}
	var hosts, exts pq.StringArray
	err := r.db.QueryRowContext(ctx,
		`SELECT id, account_id, domain_id, enabled, allowed_hosts, protected_extensions,
		        allow_empty_referer, redirect_url, created_at, updated_at
		 FROM domain_hotlink_protection WHERE domain_id=$1`,
		domainID,
	).Scan(&hp.ID, &hp.AccountID, &hp.DomainID, &hp.Enabled, &hosts, &exts,
		&hp.AllowEmptyReferer, &hp.RedirectURL, &hp.CreatedAt, &hp.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	hp.AllowedHosts = []string(hosts)
	hp.ProtectedExtensions = []string(exts)
	return hp, nil
}

// Upsert creates or replaces the hotlink protection for a domain. The
// unique constraint on domain_id makes this an idempotent overwrite.
func (r *DomainHotlinkRepo) Upsert(ctx context.Context, hp *models.DomainHotlinkProtection) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO domain_hotlink_protection
		   (account_id, domain_id, enabled, allowed_hosts, protected_extensions, allow_empty_referer, redirect_url)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (domain_id) DO UPDATE SET
		   enabled=EXCLUDED.enabled,
		   allowed_hosts=EXCLUDED.allowed_hosts,
		   protected_extensions=EXCLUDED.protected_extensions,
		   allow_empty_referer=EXCLUDED.allow_empty_referer,
		   redirect_url=EXCLUDED.redirect_url,
		   updated_at=NOW()
		 RETURNING id, created_at, updated_at`,
		hp.AccountID, hp.DomainID, hp.Enabled, pq.StringArray(hp.AllowedHosts),
		pq.StringArray(hp.ProtectedExtensions), hp.AllowEmptyReferer, hp.RedirectURL,
	).Scan(&hp.ID, &hp.CreatedAt, &hp.UpdatedAt)
}

func (r *DomainHotlinkRepo) DeleteByDomain(ctx context.Context, domainID uuid.UUID) error {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM domain_hotlink_protection WHERE domain_id=$1`, domainID)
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
