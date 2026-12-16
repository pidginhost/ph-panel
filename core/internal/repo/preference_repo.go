package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"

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

// ErrTooManyPreferences means adding keys would exceed the user's limit.
var ErrTooManyPreferences = errors.New("too_many_preferences")

// ErrInvalidPreferenceValue means PostgreSQL cannot represent the JSON value.
var ErrInvalidPreferenceValue = errors.New("invalid_preference_value")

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
	// The count needs a fresh snapshot after waiting for the user lock.
	// A repeatable-read default would keep the snapshot from before the wait.
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	// The user row lock makes concurrent edits of one user count in turn,
	// so they cannot pass the cap together.
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID); err != nil {
		return err
	}
	var stored, added int
	if err := tx.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM preferences WHERE user_id=$1),
		        (SELECT COUNT(*) FROM jsonb_object_keys($3::jsonb) k
		          WHERE NOT EXISTS (SELECT 1 FROM preferences
		                            WHERE user_id=$1 AND app=$2 AND key=k))`,
		userID, app, data,
	).Scan(&stored, &added); err != nil {
		// JSONB rejects some valid JSON, including escaped NUL and
		// numbers outside PostgreSQL's numeric range.
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && (pgErr.Code == "22P05" || pgErr.Code == "22P02" || pgErr.Code == "22003") {
			return fmt.Errorf("%w: %w", ErrInvalidPreferenceValue, err)
		}
		return err
	}
	// Users already above the limit can still change their existing settings.
	if added > 0 && stored+added > MaxPreferencesPerUser {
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
