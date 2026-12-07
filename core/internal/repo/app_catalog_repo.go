package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// AppCatalogRepo is the CRUD surface for the operator-authored app
// manifest catalog. Backs the admin /api/admin/apps endpoint set and
// the tenant app installer.
type AppCatalogRepo struct {
	db *sql.DB
}

func NewAppCatalogRepo(db *sql.DB) *AppCatalogRepo {
	return &AppCatalogRepo{db: db}
}

const appCatalogColumns = `id, slug, name, version, category, icon, description, enabled, manifest, created_at, updated_at`

// scanner is an interface satisfied by both *sql.Row and *sql.Rows,
// allowing scanAppCatalog to handle both query styles.
type scanner interface {
	Scan(...any) error
}

func scanAppCatalog(row scanner) (*models.AppCatalog, error) {
	var rec models.AppCatalog
	var manifestBytes []byte
	if err := row.Scan(
		&rec.ID, &rec.Slug, &rec.Name, &rec.Version, &rec.Category,
		&rec.Icon, &rec.Description, &rec.Enabled, &manifestBytes,
		&rec.CreatedAt, &rec.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if len(manifestBytes) > 0 {
		if err := json.Unmarshal(manifestBytes, &rec.Manifest); err != nil {
			return nil, fmt.Errorf("decode manifest: %w", err)
		}
	}
	return &rec, nil
}

// List returns every app catalog entry, sorted by name.
func (r *AppCatalogRepo) List(ctx context.Context) ([]models.AppCatalog, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+appCatalogColumns+` FROM app_catalog ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.AppCatalog
	for rows.Next() {
		rec, err := scanAppCatalog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

// ListEnabled returns only enabled entries, sorted by name.
func (r *AppCatalogRepo) ListEnabled(ctx context.Context) ([]models.AppCatalog, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+appCatalogColumns+` FROM app_catalog WHERE enabled = TRUE ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var out []models.AppCatalog
	for rows.Next() {
		rec, err := scanAppCatalog(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, rows.Err()
}

// FindByID returns the catalog entry with the given ID, or nil if not found.
func (r *AppCatalogRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.AppCatalog, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+appCatalogColumns+` FROM app_catalog WHERE id=$1`, id)
	rec, err := scanAppCatalog(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return rec, nil
}

// FindBySlug returns the catalog entry with the given slug, or nil if not found.
func (r *AppCatalogRepo) FindBySlug(ctx context.Context, slug string) (*models.AppCatalog, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+appCatalogColumns+` FROM app_catalog WHERE slug=$1`, slug)
	rec, err := scanAppCatalog(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return rec, nil
}

// Create inserts a new row. Returns the generated id + timestamps in
// the passed-in struct via RETURNING.
func (r *AppCatalogRepo) Create(ctx context.Context, rec *models.AppCatalog) error {
	manifestBytes, err := json.Marshal(rec.Manifest)
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	return r.db.QueryRowContext(ctx,
		`INSERT INTO app_catalog (slug, name, version, category, icon, description, enabled, manifest)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		 RETURNING id, created_at, updated_at`,
		rec.Slug, rec.Name, rec.Version, rec.Category, rec.Icon,
		rec.Description, rec.Enabled, manifestBytes,
	).Scan(&rec.ID, &rec.CreatedAt, &rec.UpdatedAt)
}

// Update mutates all mutable fields (everything except slug + id).
// Returns sql.ErrNoRows when no row with the given ID exists.
func (r *AppCatalogRepo) Update(ctx context.Context, rec *models.AppCatalog) error {
	manifestBytes, err := json.Marshal(rec.Manifest)
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE app_catalog
		    SET name=$2, version=$3, category=$4, icon=$5, description=$6,
		        enabled=$7, manifest=$8, updated_at=now()
		  WHERE id=$1`,
		rec.ID, rec.Name, rec.Version, rec.Category, rec.Icon,
		rec.Description, rec.Enabled, manifestBytes,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// Delete removes the catalog entry. Returns sql.ErrNoRows when no row
// with the given ID exists.
func (r *AppCatalogRepo) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM app_catalog WHERE id=$1`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}
