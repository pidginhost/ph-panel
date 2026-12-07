package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

type WebhookEndpointRepo struct {
	db      *sql.DB
	keyring *crypto.Keyring
}

func NewWebhookEndpointRepo(db *sql.DB, keyring *crypto.Keyring) *WebhookEndpointRepo {
	return &WebhookEndpointRepo{db: db, keyring: keyring}
}

const webhookEndpointColumns = `id, account_id, created_by, name, url, secret_enc, event_types, enabled, created_at, updated_at`

func (r *WebhookEndpointRepo) scan(row interface {
	Scan(dest ...interface{}) error
}) (*models.WebhookEndpoint, error) {
	var (
		w      models.WebhookEndpoint
		enc    []byte
		events pq.StringArray
	)
	if err := row.Scan(&w.ID, &w.AccountID, &w.CreatedBy, &w.Name, &w.URL, &enc, &events, &w.Enabled, &w.CreatedAt, &w.UpdatedAt); err != nil {
		return nil, err
	}
	w.EventTypes = []string(events)
	w.SecretSet = len(enc) > 0
	if len(enc) > 0 {
		plain, err := r.keyring.Decrypt(enc)
		if err != nil {
			return nil, fmt.Errorf("decrypt webhook %s: %w", w.ID, err)
		}
		w.Secret = string(plain)
	}
	return &w, nil
}

// ErrWebhookEndpointLimit reports that the endpoint's scope already holds
// the maximum number of endpoints.
var ErrWebhookEndpointLimit = errors.New("repo: webhook endpoint limit reached")

// Create inserts w unless its scope (the account, or the panel-wide set when
// AccountID is nil) already holds limit endpoints. The count and the insert
// run under a per-scope transaction lock: a count-then-insert without it lets
// every create that is in flight at once see the same count and pass.
func (r *WebhookEndpointRepo) Create(ctx context.Context, w *models.WebhookEndpoint, limit int) error {
	if w == nil {
		return errors.New("repo: nil WebhookEndpoint")
	}
	enc, err := r.encryptSecret(w.Secret)
	if err != nil {
		return err
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin webhook endpoint create: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit

	scope := "panel"
	countQuery := `SELECT count(*) FROM webhook_endpoints WHERE account_id IS NULL`
	var countArgs []any
	if w.AccountID != nil {
		scope = w.AccountID.String()
		countQuery = `SELECT count(*) FROM webhook_endpoints WHERE account_id=$1`
		countArgs = append(countArgs, *w.AccountID)
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`,
		"webhook_endpoints:"+scope); err != nil {
		return fmt.Errorf("lock webhook endpoint scope: %w", err)
	}
	var count int
	if err := tx.QueryRowContext(ctx, countQuery, countArgs...).Scan(&count); err != nil {
		return fmt.Errorf("count webhook endpoints: %w", err)
	}
	if count >= limit {
		return ErrWebhookEndpointLimit
	}
	if err := tx.QueryRowContext(ctx,
		`INSERT INTO webhook_endpoints (account_id, created_by, name, url, secret_enc, event_types, enabled)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 RETURNING id, created_at, updated_at`,
		w.AccountID, w.CreatedBy, w.Name, w.URL, enc, pq.Array(w.EventTypes), w.Enabled,
	).Scan(&w.ID, &w.CreatedAt, &w.UpdatedAt); err != nil {
		return fmt.Errorf("insert webhook endpoint: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit webhook endpoint create: %w", err)
	}
	return nil
}

func (r *WebhookEndpointRepo) Update(ctx context.Context, w *models.WebhookEndpoint, secret *string) error {
	if w == nil || w.ID == uuid.Nil {
		return errors.New("repo: webhook id required")
	}
	if secret == nil {
		_, err := r.db.ExecContext(ctx,
			`UPDATE webhook_endpoints
			 SET name=$2, url=$3, event_types=$4, enabled=$5, updated_at=NOW()
			 WHERE id=$1`,
			w.ID, w.Name, w.URL, pq.Array(w.EventTypes), w.Enabled)
		return err
	}
	enc, err := r.encryptSecret(*secret)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`UPDATE webhook_endpoints
		 SET name=$2, url=$3, secret_enc=$4, event_types=$5, enabled=$6, updated_at=NOW()
		 WHERE id=$1`,
		w.ID, w.Name, w.URL, enc, pq.Array(w.EventTypes), w.Enabled)
	return err
}

func (r *WebhookEndpointRepo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM webhook_endpoints WHERE id=$1`, id)
	return err
}

func (r *WebhookEndpointRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.WebhookEndpoint, error) {
	w, err := r.scan(r.db.QueryRowContext(ctx, `SELECT `+webhookEndpointColumns+` FROM webhook_endpoints WHERE id=$1`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return w, err
}

func (r *WebhookEndpointRepo) ListByScope(ctx context.Context, accountID *uuid.UUID) ([]models.WebhookEndpoint, error) {
	query := `SELECT ` + webhookEndpointColumns + ` FROM webhook_endpoints WHERE `
	var args []any
	if accountID == nil {
		query += `account_id IS NULL`
	} else {
		query += `account_id=$1`
		args = append(args, *accountID)
	}
	query += ` ORDER BY name`
	return r.list(ctx, query, args...)
}

func (r *WebhookEndpointRepo) ListEnabledForEvent(ctx context.Context, eventType string, accountID uuid.UUID) ([]models.WebhookEndpoint, error) {
	return r.list(ctx,
		`SELECT `+webhookEndpointColumns+`
		 FROM webhook_endpoints
		 WHERE enabled=TRUE
		   AND ($1 = ANY(event_types) OR '*' = ANY(event_types))
		   AND (account_id IS NULL OR account_id=$2)
		 ORDER BY name`,
		eventType, accountID)
}

func (r *WebhookEndpointRepo) list(ctx context.Context, query string, args ...any) ([]models.WebhookEndpoint, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var out []models.WebhookEndpoint
	for rows.Next() {
		w, err := r.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *w)
	}
	return out, rows.Err()
}

func (r *WebhookEndpointRepo) encryptSecret(secret string) ([]byte, error) {
	if secret == "" {
		return nil, nil
	}
	enc, err := r.keyring.Encrypt([]byte(secret))
	if err != nil {
		return nil, fmt.Errorf("encrypt webhook secret: %w", err)
	}
	return enc, nil
}

type WebhookDeliveryRepo struct {
	db *sql.DB
}

func NewWebhookDeliveryRepo(db *sql.DB) *WebhookDeliveryRepo {
	return &WebhookDeliveryRepo{db: db}
}

const webhookDeliveryColumns = `id, endpoint_id, event_type, scope_account_id, payload, status, attempts, http_status, error, delivered_at, created_at, updated_at`

func scanWebhookDelivery(row interface {
	Scan(dest ...interface{}) error
}) (*models.WebhookDelivery, error) {
	var d models.WebhookDelivery
	err := row.Scan(&d.ID, &d.EndpointID, &d.EventType, &d.ScopeAccountID, &d.Payload, &d.Status, &d.Attempts, &d.HTTPStatus, &d.Error, &d.DeliveredAt, &d.CreatedAt, &d.UpdatedAt)
	return &d, err
}

// Insert writes d with the status, attempt count, and error it carries: a
// pending row before the first attempt, or a final one for a delivery that
// was refused before any attempt was made.
func (r *WebhookDeliveryRepo) Insert(ctx context.Context, d *models.WebhookDelivery) error {
	if len(d.Payload) == 0 {
		d.Payload = json.RawMessage("{}")
	}
	return r.db.QueryRowContext(ctx,
		`INSERT INTO webhook_deliveries (endpoint_id, event_type, scope_account_id, payload, status, attempts, error)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 RETURNING id, created_at, updated_at`,
		d.EndpointID, d.EventType, d.ScopeAccountID, d.Payload, d.Status, d.Attempts, d.Error,
	).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
}

func (r *WebhookDeliveryRepo) MarkResult(ctx context.Context, id uuid.UUID, status string, attempts int, httpStatus *int, errText string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE webhook_deliveries
		 SET status=$2, attempts=$3, http_status=$4, error=$5,
		     delivered_at=CASE WHEN $2='sent' THEN NOW() ELSE delivered_at END,
		     updated_at=NOW()
		 WHERE id=$1`,
		id, status, attempts, httpStatus, errText)
	return err
}

func (r *WebhookDeliveryRepo) ListByEndpoint(ctx context.Context, endpointID uuid.UUID, limit int) ([]models.WebhookDelivery, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+webhookDeliveryColumns+`
		 FROM webhook_deliveries
		 WHERE endpoint_id=$1
		 ORDER BY created_at DESC
		 LIMIT $2`,
		endpointID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	var out []models.WebhookDelivery
	for rows.Next() {
		d, err := scanWebhookDelivery(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}
