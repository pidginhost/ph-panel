package repo

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type APITokenRepo struct {
	db *sql.DB
}

func NewAPITokenRepo(db *sql.DB) *APITokenRepo {
	return &APITokenRepo{db: db}
}

// tokenColumns is the SQL column list for api_tokens; gosec's G101
// flags it because the name contains "token" but the value is a
// column list, not a credential.
const tokenColumns = `id, user_id, name, token_hash, scopes, allowed_ips, last_used_at, expires_at, rotated_at, created_at` // #nosec G101 -- column list, not a credential

func scanToken(row interface {
	Scan(dest ...interface{}) error
}) (*models.APIToken, error) {
	t := &models.APIToken{}
	err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.TokenHash, &t.Scopes, &t.AllowedIPs,
		&t.LastUsedAt, &t.ExpiresAt, &t.RotatedAt, &t.CreatedAt)
	return t, err
}

// FindByHash looks up a token by its SHA-256 hash.
func (r *APITokenRepo) FindByHash(ctx context.Context, tokenHash string) (*models.APIToken, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+tokenColumns+` FROM api_tokens WHERE token_hash=$1 AND NOT EXISTS
 (SELECT 1 FROM accounts WHERE accounts.user_id=api_tokens.user_id AND accounts.billing_hold)`, tokenHash)
	t, err := scanToken(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return t, err
}

// ListByUser returns all tokens for a user (token_hash is excluded by json:"-" on the model).
func (r *APITokenRepo) ListByUser(ctx context.Context, userID uuid.UUID) ([]models.APIToken, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+tokenColumns+` FROM api_tokens WHERE user_id=$1 ORDER BY created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var tokens []models.APIToken
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, *t)
	}
	return tokens, rows.Err()
}

// FindByID returns a token by its primary key.
func (r *APITokenRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.APIToken, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+tokenColumns+` FROM api_tokens WHERE id=$1`, id)
	t, err := scanToken(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return t, err
}

// Create inserts a new API token. AllowedIPs may be empty — a
// zero-length CIDR[] persists as PostgreSQL's '{}' and the
// middleware treats it as "any origin", preserving backwards
// compatibility with tokens minted before the allowlist feature.
func (r *APITokenRepo) Create(ctx context.Context, t *models.APIToken) error {
	allowed := t.AllowedIPs
	if allowed == nil {
		allowed = pq.StringArray{}
	}
	return r.db.QueryRowContext(ctx,
		`INSERT INTO api_tokens (user_id, name, token_hash, scopes, allowed_ips, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id, created_at`,
		t.UserID, t.Name, t.TokenHash, t.Scopes, allowed, t.ExpiresAt,
	).Scan(&t.ID, &t.CreatedAt)
}

// Rotate swaps the token_hash for an existing row while preserving
// its id, name, scopes, allowed_ips, and expires_at. Clears
// last_used_at so the UI shows "never" again — the old plaintext no
// longer works and a new "first use" is imminent. Sets rotated_at
// to NOW().
//
// Returns the same "no such row" error shape the Revoke path uses
// so the HTTP layer can translate both to 404.
func (r *APITokenRepo) Rotate(ctx context.Context, id uuid.UUID, newHash string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE api_tokens
		 SET token_hash   = $2,
		     rotated_at   = NOW(),
		     last_used_at = NULL
		 WHERE id = $1`,
		id, newHash,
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

// Delete removes a token by ID.
func (r *APITokenRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE id=$1`, id)
	return err
}

// UpdateLastUsed sets the last_used_at timestamp to now.
func (r *APITokenRepo) UpdateLastUsed(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE api_tokens SET last_used_at=NOW() WHERE id=$1`, id)
	return err
}

// DeleteExpired removes all tokens past their expiry.
func (r *APITokenRepo) DeleteExpired(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx,
		`DELETE FROM api_tokens WHERE expires_at IS NOT NULL AND expires_at < NOW()`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
