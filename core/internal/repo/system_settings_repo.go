package repo

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

type SystemSettingsRepo struct {
	db *sql.DB
}

func NewSystemSettingsRepo(db *sql.DB) *SystemSettingsRepo {
	return &SystemSettingsRepo{db: db}
}

// Get returns the value for a single key. Returns empty string if not found.
func (r *SystemSettingsRepo) Get(ctx context.Context, key string) (string, error) {
	var value string
	err := r.db.QueryRowContext(ctx,
		`SELECT value FROM system_settings WHERE key = $1`, key,
	).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

// Set upserts a single key/value pair.
func (r *SystemSettingsRepo) Set(ctx context.Context, key, value string) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO system_settings (key, value) VALUES ($1, $2)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
		key, value,
	)
	return err
}

// GetByPrefix returns all settings whose key starts with the given prefix.
func (r *SystemSettingsRepo) GetByPrefix(ctx context.Context, prefix string) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT key, value FROM system_settings WHERE key LIKE $1`,
		prefix+"%",
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	result := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		result[k] = v
	}
	return result, rows.Err()
}

// SetMany upserts multiple key/value pairs in a single transaction.
func (r *SystemSettingsRepo) SetMany(ctx context.Context, pairs map[string]string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO system_settings (key, value) VALUES ($1, $2)
		 ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`,
	)
	if err != nil {
		return err
	}
	defer stmt.Close() //nolint:errcheck

	for k, v := range pairs {
		if _, err := stmt.ExecContext(ctx, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CreateAll inserts every pair in one transaction only when none of the
// keys exists yet; otherwise it writes nothing. A concurrent CreateAll
// on the same keys waits for the first to commit and then loses. Reports
// whether it wrote.
func (r *SystemSettingsRepo) CreateAll(ctx context.Context, pairs map[string]string) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck

	// Fixed key order so two concurrent callers cannot deadlock.
	for _, k := range slices.Sorted(maps.Keys(pairs)) {
		res, err := tx.ExecContext(ctx,
			`INSERT INTO system_settings (key, value) VALUES ($1, $2) ON CONFLICT (key) DO NOTHING`,
			k, pairs[k],
		)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// UpdateIfJSONRevision replaces a JSON value only while its stored
// "revision" field still equals revision, so of two writers that read
// the same revision exactly one wins. Reports whether it wrote.
func (r *SystemSettingsRepo) UpdateIfJSONRevision(ctx context.Context, key string, revision int64, value string) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE system_settings SET value = $3
		 WHERE key = $1 AND (value::jsonb->>'revision')::bigint = $2`,
		key, revision, value,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// StoreJSONRevision writes a JSON value in the caller's transaction: as a
// new key when revision is 0, otherwise only while the stored "revision"
// field still equals revision. Reports whether it wrote.
func StoreJSONRevision(ctx context.Context, tx DBTX, key string, revision int64, value string) (bool, error) {
	query := `UPDATE system_settings SET value = $3
		 WHERE key = $1 AND (value::jsonb->>'revision')::bigint = $2`
	args := []any{key, revision, value}
	if revision == 0 {
		query = `INSERT INTO system_settings (key, value) VALUES ($1, $2) ON CONFLICT (key) DO NOTHING`
		args = []any{key, value}
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
