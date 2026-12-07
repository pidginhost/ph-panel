package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ProviderRepo backs the panel's compute-provider registry — one
// row per (type, name) credentials set the operator has configured.
// Credentials are stored encrypted; this repo never decrypts.
type ProviderRepo struct {
	db *sql.DB
}

func NewProviderRepo(db *sql.DB) *ProviderRepo { return &ProviderRepo{db: db} }

const providerColumns = `id, type, name, credentials_enc, config, enabled, created_at, updated_at`

func scanProvider(row interface {
	Scan(dest ...interface{}) error
}) (*models.Provider, error) {
	p := &models.Provider{}
	err := row.Scan(&p.ID, &p.Type, &p.Name, &p.CredentialsEnc, &p.Config, &p.Enabled, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

func (r *ProviderRepo) List(ctx context.Context) ([]models.Provider, error) {
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM providers ORDER BY type, name`, providerColumns))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var out []models.Provider
	for rows.Next() {
		p, err := scanProvider(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (r *ProviderRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Provider, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM providers WHERE id = $1`, providerColumns), id)
	p, err := scanProvider(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// Create stores a new provider. UNIQUE(type, name) surfaces
// duplicates as SQLSTATE 23505.
func (r *ProviderRepo) Create(ctx context.Context, p *models.Provider) error {
	if len(p.Config) == 0 {
		p.Config = []byte("{}")
	}
	return r.db.QueryRowContext(ctx,
		`INSERT INTO providers (type, name, credentials_enc, config, enabled)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING id, created_at, updated_at`,
		p.Type, p.Name, p.CredentialsEnc, p.Config, p.Enabled,
	).Scan(&p.ID, &p.CreatedAt, &p.UpdatedAt)
}

// Update replaces credentials/config/enabled. Type and name are
// also writable — operators sometimes want to rename a provider
// without re-creating it.
func (r *ProviderRepo) Update(ctx context.Context, p *models.Provider) error {
	if len(p.Config) == 0 {
		p.Config = []byte("{}")
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE providers SET type=$2, name=$3, credentials_enc=$4, config=$5, enabled=$6, updated_at=NOW()
		 WHERE id=$1`,
		p.ID, p.Type, p.Name, p.CredentialsEnc, p.Config, p.Enabled,
	)
	return err
}

func (r *ProviderRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM providers WHERE id = $1`, id)
	return err
}
