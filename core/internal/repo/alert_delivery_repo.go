package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// AlertDeliveryRepo wraps `alert_deliveries`. Append-only: rows are
// inserted by the notifier and listed by the admin UI for the per-alert
// delivery history view.
type AlertDeliveryRepo struct {
	db *sql.DB
}

func NewAlertDeliveryRepo(db *sql.DB) *AlertDeliveryRepo {
	return &AlertDeliveryRepo{db: db}
}

const alertDeliveryColumns = `id, alert_id, channel_id, state, delivered_at, status, http_status, error`

func (r *AlertDeliveryRepo) Insert(ctx context.Context, d *models.AlertDelivery) error {
	if d == nil {
		return errors.New("repo: nil AlertDelivery")
	}
	if d.AlertID == uuid.Nil || d.ChannelID == uuid.Nil {
		return errors.New("repo: AlertID and ChannelID required")
	}
	return r.db.QueryRowContext(ctx,
		`INSERT INTO alert_deliveries (alert_id, channel_id, state, status, http_status, error)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id, delivered_at`,
		d.AlertID, d.ChannelID, d.State, d.Status, d.HTTPStatus, d.Error,
	).Scan(&d.ID, &d.DeliveredAt)
}

// ListByAlert returns the delivery history for one alert, newest first.
// Capped at 200 — a single alert with more deliveries than that is
// usually a sign the operator should look at why nothing is acting on
// the notifications.
func (r *AlertDeliveryRepo) ListByAlert(ctx context.Context, alertID uuid.UUID) ([]models.AlertDelivery, error) {
	if alertID == uuid.Nil {
		return nil, errors.New("repo: alertID required")
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+alertDeliveryColumns+`
		 FROM alert_deliveries
		 WHERE alert_id = $1
		 ORDER BY delivered_at DESC
		 LIMIT 200`, alertID)
	if err != nil {
		return nil, fmt.Errorf("list deliveries: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.AlertDelivery
	for rows.Next() {
		var d models.AlertDelivery
		if err := rows.Scan(&d.ID, &d.AlertID, &d.ChannelID, &d.State,
			&d.DeliveredAt, &d.Status, &d.HTTPStatus, &d.Error); err != nil {
			return nil, fmt.Errorf("scan delivery: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CountFailedSince returns the number of failed deliveries for channelID
// since `since`. The notifier uses this to log a warn line when a
// channel fails repeatedly — the operator can act before the next 24h
// re-notify burns out their HTTP target.
func (r *AlertDeliveryRepo) CountFailedSince(ctx context.Context, channelID uuid.UUID, since interface{}) (int, error) {
	if channelID == uuid.Nil {
		return 0, errors.New("repo: channelID required")
	}
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM alert_deliveries
		 WHERE channel_id = $1 AND status = 'failed' AND delivered_at >= $2`,
		channelID, since,
	).Scan(&n)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("count failed deliveries: %w", err)
	}
	return n, nil
}
