package template

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type templateDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Repo is the postgres-backed store for webmail_template.
type Repo struct{ db templateDB }

// NewRepo constructs a Repo bound to the given pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{db: pool} }

func newRepoWithDB(db templateDB) *Repo { return &Repo{db: db} }

// Create inserts one template row.
func (r *Repo) Create(ctx context.Context, in Template) (Template, error) {
	if err := validateAccountID(in.EmailAccountID); err != nil {
		return Template{}, err
	}
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	now := time.Now().UTC()
	if in.CreatedAt.IsZero() {
		in.CreatedAt = now
	}
	in.UpdatedAt = now
	hashes, err := marshalHashes(in.AttachmentHashes)
	if err != nil {
		return Template{}, err
	}
	var (
		gotID     uuid.UUID
		createdAt time.Time
		updatedAt time.Time
	)
	err = r.db.QueryRow(ctx, `
INSERT INTO webmail_template (
    id, email_account_id, name, subject, body_text, body_html,
    attachment_hashes, created_at, updated_at
) VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9)
RETURNING id, created_at, updated_at`,
		in.ID, in.EmailAccountID, in.Name, in.Subject, in.BodyText, nullableBodyHTML(in.BodyHTML),
		hashes, in.CreatedAt, in.UpdatedAt,
	).Scan(&gotID, &createdAt, &updatedAt)
	if err != nil {
		return Template{}, fmt.Errorf("template: insert: %w", err)
	}
	in.ID = gotID
	in.CreatedAt = createdAt
	in.UpdatedAt = updatedAt
	return in, nil
}

// Update mutates an existing template row in place.
func (r *Repo) Update(ctx context.Context, in Template) (Template, error) {
	if err := validateAccountID(in.EmailAccountID); err != nil {
		return Template{}, err
	}
	if err := validateTemplateID(in.ID); err != nil {
		return Template{}, err
	}
	hashes, err := marshalHashes(in.AttachmentHashes)
	if err != nil {
		return Template{}, err
	}
	row := r.db.QueryRow(ctx, `
UPDATE webmail_template
   SET name = $3, subject = $4, body_text = $5, body_html = $6,
       attachment_hashes = $7::jsonb, updated_at = $8
 WHERE email_account_id = $1
   AND id = $2
 RETURNING id, email_account_id, name, subject, body_text,
           COALESCE(body_html, ''), attachment_hashes, created_at, updated_at`,
		in.EmailAccountID, in.ID, in.Name, in.Subject, in.BodyText, nullableBodyHTML(in.BodyHTML),
		hashes, time.Now().UTC(),
	)
	out, err := scanTemplate(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Template{}, ErrNotFound
		}
		return Template{}, fmt.Errorf("template: update: %w", err)
	}
	return out, nil
}

// List returns every template row for one mailbox, lower(name)-
// sorted ASC so the SPA renders a stable alphabetised library.
func (r *Repo) List(ctx context.Context, accountID uuid.UUID) ([]Template, error) {
	if err := validateAccountID(accountID); err != nil {
		return nil, err
	}
	rows, err := r.db.Query(ctx, `
SELECT id, email_account_id, name, subject, body_text,
       COALESCE(body_html, ''), attachment_hashes, created_at, updated_at
  FROM webmail_template
 WHERE email_account_id = $1
 ORDER BY lower(name) ASC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("template: list: %w", err)
	}
	defer rows.Close()
	out := []Template{}
	for rows.Next() {
		t, err := scanTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("template: iterate rows: %w", err)
	}
	return out, nil
}

// Get returns one template by ID + mailbox.
func (r *Repo) Get(ctx context.Context, accountID, id uuid.UUID) (Template, error) {
	if err := validateAccountID(accountID); err != nil {
		return Template{}, err
	}
	if err := validateTemplateID(id); err != nil {
		return Template{}, err
	}
	row := r.db.QueryRow(ctx, `
SELECT id, email_account_id, name, subject, body_text,
       COALESCE(body_html, ''), attachment_hashes, created_at, updated_at
  FROM webmail_template
 WHERE email_account_id = $1
   AND id = $2`, accountID, id)
	t, err := scanTemplate(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Template{}, ErrNotFound
		}
		return Template{}, fmt.Errorf("template: get: %w", err)
	}
	return t, nil
}

// Delete removes one template. Returns ErrNotFound when no row
// matches; subsequent rows that referenced source_template_id keep
// the (now-dangling) audit pointer because the column has no FK.
func (r *Repo) Delete(ctx context.Context, accountID, id uuid.UUID) error {
	if err := validateAccountID(accountID); err != nil {
		return err
	}
	if err := validateTemplateID(id); err != nil {
		return err
	}
	ct, err := r.db.Exec(ctx, `
DELETE FROM webmail_template
 WHERE email_account_id = $1
   AND id = $2`, accountID, id)
	if err != nil {
		return fmt.Errorf("template: delete: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func scanTemplate(row interface{ Scan(dest ...any) error }) (Template, error) {
	var (
		t       Template
		rawJSON []byte
	)
	if err := row.Scan(&t.ID, &t.EmailAccountID, &t.Name, &t.Subject, &t.BodyText, &t.BodyHTML, &rawJSON, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return Template{}, err
	}
	if len(rawJSON) > 0 {
		if err := json.Unmarshal(rawJSON, &t.AttachmentHashes); err != nil {
			return Template{}, fmt.Errorf("template: decode attachment_hashes: %w", err)
		}
	}
	return t, nil
}

func marshalHashes(in []string) (string, error) {
	if len(in) == 0 {
		return "[]", nil
	}
	out, err := json.Marshal(in)
	if err != nil {
		return "", fmt.Errorf("template: encode attachment_hashes: %w", err)
	}
	return string(out), nil
}

func nullableBodyHTML(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func validateAccountID(accountID uuid.UUID) error {
	if accountID == uuid.Nil {
		return ErrInvalidAccountID
	}
	return nil
}

func validateTemplateID(id uuid.UUID) error {
	if id == uuid.Nil {
		return ErrInvalidTemplateID
	}
	return nil
}
