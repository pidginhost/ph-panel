package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type PreferenceRepo struct {
	db *sql.DB
}

func NewPreferenceRepo(db *sql.DB) *PreferenceRepo {
	return &PreferenceRepo{db: db}
}

func (r *PreferenceRepo) Get(ctx context.Context, userID uuid.UUID, app, key string) (*models.Preference, error) {
	p := &models.Preference{}
	var value []byte
	err := r.db.QueryRowContext(ctx,
		`SELECT user_id, app, key, value, created_at, updated_at FROM preferences
		 WHERE user_id=$1 AND app=$2 AND key=$3`,
		userID, app, key,
	).Scan(&p.UserID, &p.App, &p.Key, &value, &p.CreatedAt, &p.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.Value = json.RawMessage(value)
	return p, nil
}

func (r *PreferenceRepo) ListByUserAndApp(ctx context.Context, userID uuid.UUID, app string) ([]models.Preference, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT user_id, app, key, value, created_at, updated_at FROM preferences
		 WHERE user_id=$1 AND app=$2 ORDER BY key`,
		userID, app,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var prefs []models.Preference
	for rows.Next() {
		var p models.Preference
		var value []byte
		if err := rows.Scan(&p.UserID, &p.App, &p.Key, &value, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.Value = json.RawMessage(value)
		prefs = append(prefs, p)
	}
	return prefs, rows.Err()
}

// MaxPreferencesPerUser caps the keys one user can store across all apps,
// so a signed-in user cannot grow the panel database without bound.
const MaxPreferencesPerUser = 64

// ErrTooManyPreferences means an edit would store more than
// MaxPreferencesPerUser keys for the user.
var ErrTooManyPreferences = errors.New("too_many_preferences")

// SetAll applies one preference edit atomically. Ordering keys keeps
// concurrent edits that overlap from locking the same rows in reverse order.
func (r *PreferenceRepo) SetAll(ctx context.Context, userID uuid.UUID, app string, values map[string]json.RawMessage) error {
	if len(values) == 0 {
		return nil
	}
	data, err := json.Marshal(values)
	if err != nil {
		return fmt.Errorf("encode preferences: %w", err)
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	// The user row lock makes concurrent edits of one user count in turn,
	// so they cannot pass the cap together.
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID); err != nil {
		return err
	}
	var total int
	if err := tx.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM preferences WHERE user_id=$1)
		      + (SELECT COUNT(*) FROM jsonb_object_keys($3::jsonb) k
		          WHERE NOT EXISTS (SELECT 1 FROM preferences
		                            WHERE user_id=$1 AND app=$2 AND key=k))`,
		userID, app, data,
	).Scan(&total); err != nil {
		return err
	}
	if total > MaxPreferencesPerUser {
		return ErrTooManyPreferences
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO preferences (user_id, app, key, value)
		 SELECT $1, $2, key, value FROM jsonb_each($3::jsonb) ORDER BY key
		 ON CONFLICT (user_id, app, key) DO UPDATE SET value=EXCLUDED.value, updated_at=NOW()`,
		userID, app, data,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *PreferenceRepo) Delete(ctx context.Context, userID uuid.UUID, app, key string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM preferences WHERE user_id=$1 AND app=$2 AND key=$3`,
		userID, app, key,
	)
	return err
}
