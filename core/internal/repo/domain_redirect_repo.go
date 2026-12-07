package repo

import (
	"context"
	"database/sql"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type DomainRedirectRepo struct {
	db *sql.DB
}

func NewDomainRedirectRepo(db *sql.DB) *DomainRedirectRepo {
	return &DomainRedirectRepo{db: db}
}

func scanDomainRedirect(row interface {
	Scan(dest ...interface{}) error
}) (*models.DomainRedirect, error) {
	r := &models.DomainRedirect{}
	err := row.Scan(&r.ID, &r.AccountID, &r.DomainID, &r.SourcePath, &r.TargetURL,
		&r.StatusCode, &r.PreservePath, &r.CreatedAt, &r.UpdatedAt)
	return r, err
}

func (r *DomainRedirectRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.DomainRedirect, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, source_path, target_url, status_code, preserve_path, created_at, updated_at
		 FROM domain_redirects
		 WHERE domain_id=$1
		 ORDER BY source_path`,
		domainID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var redirects []models.DomainRedirect
	for rows.Next() {
		redirect, err := scanDomainRedirect(rows)
		if err != nil {
			return nil, err
		}
		redirects = append(redirects, *redirect)
	}
	return redirects, rows.Err()
}

func (r *DomainRedirectRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DomainRedirect, error) {
	redirect, err := scanDomainRedirect(r.db.QueryRowContext(ctx,
		`SELECT id, account_id, domain_id, source_path, target_url, status_code, preserve_path, created_at, updated_at
		 FROM domain_redirects WHERE id=$1`,
		id,
	))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return redirect, err
}

func (r *DomainRedirectRepo) Create(ctx context.Context, redirect *models.DomainRedirect) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO domain_redirects (account_id, domain_id, source_path, target_url, status_code, preserve_path)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id, created_at, updated_at`,
		redirect.AccountID, redirect.DomainID, redirect.SourcePath, redirect.TargetURL,
		redirect.StatusCode, redirect.PreservePath,
	).Scan(&redirect.ID, &redirect.CreatedAt, &redirect.UpdatedAt)
}

func (r *DomainRedirectRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM domain_redirects WHERE id=$1`, id)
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
