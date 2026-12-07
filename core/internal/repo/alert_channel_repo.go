package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// AlertChannelRepo wraps `alert_channels`. The repo is the only place the
// channel config is encrypted/decrypted, so callers always work with
// plaintext JSON via models.AlertChannel.Config.
type AlertChannelRepo struct {
	db      *sql.DB
	keyring *crypto.Keyring
}

func NewAlertChannelRepo(db *sql.DB, keyring *crypto.Keyring) *AlertChannelRepo {
	return &AlertChannelRepo{db: db, keyring: keyring}
}

const alertChannelColumns = `id, name, kind, config_enc, enabled, min_severity, created_at, updated_at`

func (r *AlertChannelRepo) decrypt(row interface {
	Scan(...interface{}) error
}) (*models.AlertChannel, error) {
	var (
		c   models.AlertChannel
		enc []byte
	)
	if err := row.Scan(&c.ID, &c.Name, &c.Kind, &enc, &c.Enabled, &c.MinSeverity,
		&c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	plain, err := r.keyring.Decrypt(enc)
	if err != nil {
		return nil, fmt.Errorf("decrypt channel %s: %w", c.ID, err)
	}
	c.Config = json.RawMessage(plain)
	return &c, nil
}

// Create inserts a new channel after encrypting its config.
func (r *AlertChannelRepo) Create(ctx context.Context, c *models.AlertChannel) error {
	if c == nil {
		return errors.New("repo: nil AlertChannel")
	}
	if c.Name == "" || c.Kind == "" {
		return errors.New("repo: name and kind required")
	}
	if c.MinSeverity == "" {
		c.MinSeverity = models.AlertSeverityWarn
	}
	if len(c.Config) == 0 {
		c.Config = json.RawMessage("{}")
	}
	enc, err := r.keyring.Encrypt(c.Config)
	if err != nil {
		return fmt.Errorf("encrypt channel: %w", err)
	}
	return r.db.QueryRowContext(ctx,
		`INSERT INTO alert_channels (name, kind, config_enc, enabled, min_severity)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING id, created_at, updated_at`,
		c.Name, c.Kind, enc, c.Enabled, c.MinSeverity,
	).Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt)
}

// Update rewrites name/enabled/min_severity and optionally config. Pass
// nil config to keep the existing encrypted blob (used by the PATCH
// handler when the operator updates the name but does not type a new
// secret).
func (r *AlertChannelRepo) Update(ctx context.Context, id uuid.UUID, name, minSeverity string, enabled bool, config json.RawMessage) error {
	if id == uuid.Nil {
		return errors.New("repo: id required")
	}
	if name == "" {
		return errors.New("repo: name required")
	}
	if config == nil {
		_, err := r.db.ExecContext(ctx,
			`UPDATE alert_channels
			 SET name = $2, enabled = $3, min_severity = $4, updated_at = NOW()
			 WHERE id = $1`,
			id, name, enabled, minSeverity)
		if err != nil {
			return fmt.Errorf("update channel: %w", err)
		}
		return nil
	}
	enc, err := r.keyring.Encrypt(config)
	if err != nil {
		return fmt.Errorf("encrypt channel: %w", err)
	}
	if _, err := r.db.ExecContext(ctx,
		`UPDATE alert_channels
		 SET name = $2, enabled = $3, min_severity = $4, config_enc = $5, updated_at = NOW()
		 WHERE id = $1`,
		id, name, enabled, minSeverity, enc); err != nil {
		return fmt.Errorf("update channel: %w", err)
	}
	return nil
}

// Delete hard-deletes the channel. alert_deliveries cascades via
// foreign-key ON DELETE CASCADE so deletes also retire the delivery
// audit trail for that channel — operators who care about preserving
// the audit log should disable rather than delete.
func (r *AlertChannelRepo) Delete(ctx context.Context, id uuid.UUID) error {
	if id == uuid.Nil {
		return errors.New("repo: id required")
	}
	_, err := r.db.ExecContext(ctx, `DELETE FROM alert_channels WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete channel: %w", err)
	}
	return nil
}

// FindByID returns one channel with its config decrypted, or nil/nil
// when absent.
func (r *AlertChannelRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.AlertChannel, error) {
	row := r.db.QueryRowContext(ctx,
		"SELECT "+alertChannelColumns+" FROM alert_channels WHERE id = $1", id)
	c, err := r.decrypt(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find channel: %w", err)
	}
	return c, nil
}

// List returns all channels ordered by name.
func (r *AlertChannelRepo) List(ctx context.Context) ([]models.AlertChannel, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+alertChannelColumns+` FROM alert_channels ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list channels: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.AlertChannel
	for rows.Next() {
		c, err := r.decrypt(rows)
		if err != nil {
			return nil, fmt.Errorf("scan channel: %w", err)
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ListEnabled returns channels with enabled=true. The notifier reads
// this on every tick; channel counts are tiny so a fresh query each
// tick is the right tradeoff (operator changes take effect on the
// next pass with no cache invalidation).
func (r *AlertChannelRepo) ListEnabled(ctx context.Context) ([]models.AlertChannel, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+alertChannelColumns+` FROM alert_channels WHERE enabled = TRUE ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list enabled channels: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.AlertChannel
	for rows.Next() {
		c, err := r.decrypt(rows)
		if err != nil {
			return nil, fmt.Errorf("scan channel: %w", err)
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}
