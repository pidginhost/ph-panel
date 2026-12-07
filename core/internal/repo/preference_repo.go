package repo

import (
	"context"
	"database/sql"
	"encoding/json"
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
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO preferences (user_id, app, key, value)
		 SELECT $1, $2, key, value FROM jsonb_each($3::jsonb) ORDER BY key
		 ON CONFLICT (user_id, app, key) DO UPDATE SET value=EXCLUDED.value, updated_at=NOW()`,
		userID, app, data,
	)
	return err
}

func (r *PreferenceRepo) Delete(ctx context.Context, userID uuid.UUID, app, key string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM preferences WHERE user_id=$1 AND app=$2 AND key=$3`,
		userID, app, key,
	)
	return err
}
