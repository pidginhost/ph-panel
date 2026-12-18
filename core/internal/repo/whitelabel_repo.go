package repo

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

const whitelabelColumns = `id, user_id, brand_name, logo_url, primary_color,
	contact_email, contact_phone, contact_url, client_url_path, client_hostname,
	created_at, updated_at`

// ErrWhitelabelHostnameTaken means another user's whitelabel settings
// already claim the client hostname, in any letter case.
var ErrWhitelabelHostnameTaken = errors.New("repo: whitelabel client hostname already claimed")

// whitelabelHostnameIndex is the unique index on lower(client_hostname).
const whitelabelHostnameIndex = "idx_whitelabel_client_hostname_lower"

type WhitelabelRepo struct {
	db *sql.DB
}

func NewWhitelabelRepo(db *sql.DB) *WhitelabelRepo {
	return &WhitelabelRepo{db: db}
}

func scanWhitelabel(row interface{ Scan(...interface{}) error }) (*models.WhitelabelSettings, error) {
	s := &models.WhitelabelSettings{}
	err := row.Scan(
		&s.ID, &s.UserID, &s.BrandName, &s.LogoURL, &s.PrimaryColor,
		&s.ContactEmail, &s.ContactPhone, &s.ContactURL, &s.ClientURLPath, &s.ClientHostname,
		&s.CreatedAt, &s.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s, nil
}

// GetByID finds the current branding for a saved logo preview.
func (r *WhitelabelRepo) GetByID(ctx context.Context, id uuid.UUID) (*models.WhitelabelSettings, error) {
	return scanWhitelabel(r.db.QueryRowContext(ctx,
		`SELECT `+whitelabelColumns+` FROM whitelabel_settings WHERE id = $1`, id,
	))
}

// GetByUserID returns the whitelabel settings for a specific owner/reseller.
func (r *WhitelabelRepo) GetByUserID(ctx context.Context, userID uuid.UUID) (*models.WhitelabelSettings, error) {
	return scanWhitelabel(r.db.QueryRowContext(ctx,
		`SELECT `+whitelabelColumns+` FROM whitelabel_settings WHERE user_id = $1`, userID,
	))
}

// FindByHostname returns the whitelabel settings that claim hostname,
// compared without regard to case.
func (r *WhitelabelRepo) FindByHostname(ctx context.Context, hostname string) (*models.WhitelabelSettings, error) {
	if hostname == "" {
		return nil, nil
	}
	return scanWhitelabel(r.db.QueryRowContext(ctx,
		`SELECT `+whitelabelColumns+` FROM whitelabel_settings
		 WHERE lower(client_hostname) = lower($1) AND client_hostname <> ''`, hostname,
	))
}

// ClientHostnameIn reports whether any reseller's branded panel hostname
// is one of names (lower-case, no trailing dot), compared
// case-insensitively.
func (r *WhitelabelRepo) ClientHostnameIn(ctx context.Context, names []string) (bool, error) {
	return canonicalHostnameIn(ctx, r.db, `SELECT client_hostname FROM whitelabel_settings WHERE client_hostname != ''`, names)
}

// ClientHostnameCoveredBy reports whether a branded panel hostname equals
// name or sits under it.
func (r *WhitelabelRepo) ClientHostnameCoveredBy(ctx context.Context, name string) (bool, error) {
	return canonicalHostnameCoveredBy(ctx, r.db, `SELECT client_hostname FROM whitelabel_settings WHERE client_hostname != ''`, name)
}

// Upsert creates or updates whitelabel settings for a user. It returns
// ErrWhitelabelHostnameTaken when another user already claims the client
// hostname.
func (r *WhitelabelRepo) Upsert(ctx context.Context, s *models.WhitelabelSettings) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO whitelabel_settings
		   (user_id, brand_name, logo_url, primary_color, contact_email, contact_phone, contact_url, client_url_path, client_hostname)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (user_id) DO UPDATE SET
		   brand_name = EXCLUDED.brand_name,
		   logo_url = EXCLUDED.logo_url,
		   primary_color = EXCLUDED.primary_color,
		   contact_email = EXCLUDED.contact_email,
		   contact_phone = EXCLUDED.contact_phone,
		   contact_url = EXCLUDED.contact_url,
		   client_url_path = EXCLUDED.client_url_path,
		   client_hostname = EXCLUDED.client_hostname,
		   updated_at = NOW()`,
		s.UserID, s.BrandName, s.LogoURL, s.PrimaryColor,
		s.ContactEmail, s.ContactPhone, s.ContactURL, s.ClientURLPath, s.ClientHostname,
	)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" && pqErr.Constraint == whitelabelHostnameIndex {
		return ErrWhitelabelHostnameTaken
	}
	return err
}

// GetEffective returns the whitelabel settings that apply to a given user.
// Cascade: own settings → parent (reseller) → owner.
func (r *WhitelabelRepo) GetEffective(ctx context.Context, userID uuid.UUID, role string, parentID *uuid.UUID) (*models.WhitelabelSettings, error) {
	if role == models.RoleOwner || role == models.RoleReseller {
		s, err := r.GetByUserID(ctx, userID)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
	}

	if parentID != nil {
		s, err := r.GetByUserID(ctx, *parentID)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
	}

	var ownerID uuid.UUID
	err := r.db.QueryRowContext(ctx,
		`SELECT id FROM users WHERE role = 'owner' LIMIT 1`,
	).Scan(&ownerID)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	return r.GetByUserID(ctx, ownerID)
}
