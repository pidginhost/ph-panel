package repo

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type AppConnectionRepo struct {
	db *sql.DB
}

func NewAppConnectionRepo(db *sql.DB) *AppConnectionRepo {
	return &AppConnectionRepo{db: db}
}

func (r *AppConnectionRepo) FindByAccountAndApp(ctx context.Context, accountID uuid.UUID, app string) (*models.AppConnection, error) {
	c := &models.AppConnection{}
	var extraConfig []byte
	err := r.db.QueryRowContext(ctx,
		`SELECT id, account_id, app, protocol, host, port, COALESCE(username, ''), credentials_enc, COALESCE(root_path, ''), extra_config, created_at, updated_at
		 FROM app_connections WHERE account_id = $1 AND app = $2`,
		accountID, app,
	).Scan(&c.ID, &c.AccountID, &c.App, &c.Protocol, &c.Host, &c.Port,
		&c.Username, &c.CredentialsEnc, &c.RootPath, &extraConfig, &c.CreatedAt, &c.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.ExtraConfig = json.RawMessage(extraConfig)
	return c, nil
}

func (r *AppConnectionRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.AppConnection, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, account_id, app, protocol, host, port, COALESCE(username, ''), credentials_enc, COALESCE(root_path, ''), extra_config, created_at, updated_at
		 FROM app_connections WHERE account_id = $1 ORDER BY app`,
		accountID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var conns []models.AppConnection
	for rows.Next() {
		var c models.AppConnection
		var extraConfig []byte
		if err := rows.Scan(&c.ID, &c.AccountID, &c.App, &c.Protocol, &c.Host, &c.Port,
			&c.Username, &c.CredentialsEnc, &c.RootPath, &extraConfig, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		c.ExtraConfig = json.RawMessage(extraConfig)
		conns = append(conns, c)
	}
	return conns, rows.Err()
}

func (r *AppConnectionRepo) Upsert(ctx context.Context, c *models.AppConnection) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO app_connections (account_id, app, protocol, host, port, username, credentials_enc, root_path, extra_config)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (account_id, app) DO UPDATE SET
			protocol=$3, host=$4, port=$5, username=$6, credentials_enc=$7, root_path=$8, extra_config=$9, updated_at=NOW()
		 RETURNING id, created_at, updated_at`,
		c.AccountID, c.App, c.Protocol, c.Host, c.Port, c.Username, c.CredentialsEnc, c.RootPath, c.ExtraConfig,
	).Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt)
}

func (r *AppConnectionRepo) Delete(ctx context.Context, accountID uuid.UUID, app string) error {
	_, err := r.db.ExecContext(ctx,
		`DELETE FROM app_connections WHERE account_id = $1 AND app = $2`,
		accountID, app,
	)
	return err
}

// AppRegistryRepo manages which apps are enabled per account.
type AppRegistryRepo struct {
	db *sql.DB
}

func NewAppRegistryRepo(db *sql.DB) *AppRegistryRepo {
	return &AppRegistryRepo{db: db}
}

func (r *AppRegistryRepo) ListByAccount(ctx context.Context, accountID uuid.UUID) ([]models.AppRegistry, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT account_id, app, enabled, created_at, updated_at FROM app_registry WHERE account_id = $1 ORDER BY app`,
		accountID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var entries []models.AppRegistry
	for rows.Next() {
		var e models.AppRegistry
		if err := rows.Scan(&e.AccountID, &e.App, &e.Enabled, &e.CreatedAt, &e.UpdatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

func (r *AppRegistryRepo) SetEnabled(ctx context.Context, accountID uuid.UUID, app string, enabled bool) error {
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO app_registry (account_id, app, enabled) VALUES ($1, $2, $3)
		 ON CONFLICT (account_id, app) DO UPDATE SET enabled = $3, updated_at = NOW()`,
		accountID, app, enabled,
	)
	return err
}

// Disabled reports whether app was switched off for the account. An app
// that was never switched has no row and stays available.
func (r *AppRegistryRepo) Disabled(ctx context.Context, accountID uuid.UUID, app string) (bool, error) {
	var disabled bool
	err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM app_registry WHERE account_id = $1 AND app = $2 AND NOT enabled)`,
		accountID, app).Scan(&disabled)
	return disabled, err
}
