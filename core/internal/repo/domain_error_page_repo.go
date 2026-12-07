package repo

import (
	"context"
	"database/sql"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type DomainErrorPageRepo struct {
	db *sql.DB
}

func NewDomainErrorPageRepo(db *sql.DB) *DomainErrorPageRepo {
	return &DomainErrorPageRepo{db: db}
}

func scanDomainErrorPage(row interface {
	Scan(dest ...interface{}) error
}) (*models.DomainErrorPage, error) {
	p := &models.DomainErrorPage{}
	err := row.Scan(&p.ID, &p.AccountID, &p.DomainID, &p.StatusCode, &p.ContentHTML,
		&p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func (r *DomainErrorPageRepo) ListByDomain(ctx context.Context, domainID uuid.UUID) ([]models.DomainErrorPage, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, domain_id, status_code, content_html, created_at, updated_at
		 FROM domain_error_pages
		 WHERE domain_id=$1
		 ORDER BY status_code`,
		domainID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var pages []models.DomainErrorPage
	for rows.Next() {
		page, err := scanDomainErrorPage(rows)
		if err != nil {
			return nil, err
		}
		pages = append(pages, *page)
	}
	return pages, rows.Err()
}

// Upsert creates or replaces the error page for a (domain, status_code)
// pair. The unique constraint on (domain_id, status_code) makes this an
// idempotent overwrite of the stored HTML.
func (r *DomainErrorPageRepo) Upsert(ctx context.Context, page *models.DomainErrorPage) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO domain_error_pages (account_id, domain_id, status_code, content_html)
		 VALUES ($1, $2, $3, $4)
		 ON CONFLICT (domain_id, status_code)
		 DO UPDATE SET content_html=EXCLUDED.content_html, updated_at=NOW()
		 RETURNING id, created_at, updated_at`,
		page.AccountID, page.DomainID, page.StatusCode, page.ContentHTML,
	).Scan(&page.ID, &page.CreatedAt, &page.UpdatedAt)
}

func (r *DomainErrorPageRepo) DeleteByDomainAndCode(ctx context.Context, domainID uuid.UUID, statusCode int) error {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM domain_error_pages WHERE domain_id=$1 AND status_code=$2`,
		domainID, statusCode,
	)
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
