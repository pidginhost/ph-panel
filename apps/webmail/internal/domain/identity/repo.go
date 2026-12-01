package identity

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned when no identity row matches the lookup.
var ErrNotFound = errors.New("identity: not found")

// Repo is the Postgres-backed store for webmail_identity rows.
//
// The webmail_identity table carries a composite UNIQUE on
// (id, email_account_id) so downstream tables (webmail_draft) can use a
// composite FK that enforces cross-table tenant alignment. Repo writes go
// through the primary key; the composite key is reserved for the FK contract
// of other tables and is not exercised directly here.
type Repo struct{ pool *pgxpool.Pool }

// NewRepo constructs a Repo bound to the given pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool} }

// List returns the identities for one mailbox, default-first then oldest-first.
func (r *Repo) List(ctx context.Context, accountID uuid.UUID) ([]Identity, error) {
	return r.ListForAccount(ctx, accountID)
}

// ListForAccount returns the identities for one mailbox, default-first then
// oldest-first.
func (r *Repo) ListForAccount(ctx context.Context, accountID uuid.UUID) ([]Identity, error) {
	if err := validateScopedAccountID(accountID); err != nil {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, `
		SELECT id, email_account_id, owner_email, display_name, from_email,
		       reply_to, signature_html, signature_text, is_default,
		       created_at, updated_at
		FROM webmail_identity
		WHERE email_account_id=$1
		ORDER BY is_default DESC, created_at ASC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("identity: list rows: %w", err)
	}
	defer rows.Close()
	out := []Identity{}
	for rows.Next() {
		i, err := scanIdentity(rows)
		if err != nil {
			return nil, fmt.Errorf("identity: scan list row: %w", err)
		}
		out = append(out, i)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("identity: iterate list rows: %w", err)
	}
	return out, nil
}

// Get returns a single identity by id. This unscoped lookup is admin-only and
// must not be used from tenant-callable code. Returns ErrNotFound when the row
// is missing so callers can distinguish absence from transport errors.
func (r *Repo) Get(ctx context.Context, id uuid.UUID) (Identity, error) {
	row := r.pool.QueryRow(ctx, `
		SELECT id, email_account_id, owner_email, display_name, from_email,
		       reply_to, signature_html, signature_text, is_default,
		       created_at, updated_at
		FROM webmail_identity WHERE id=$1`, id)
	i, err := scanIdentity(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	if err != nil {
		return Identity{}, fmt.Errorf("identity: get row: %w", err)
	}
	return i, nil
}

// GetForAccount returns a single identity only when it belongs to accountID.
func (r *Repo) GetForAccount(ctx context.Context, accountID uuid.UUID, id uuid.UUID) (Identity, error) {
	if err := validateScopedAccountID(accountID); err != nil {
		return Identity{}, err
	}
	row := r.pool.QueryRow(ctx, `
		SELECT id, email_account_id, owner_email, display_name, from_email,
		       reply_to, signature_html, signature_text, is_default,
		       created_at, updated_at
		FROM webmail_identity WHERE id=$1 AND email_account_id=$2`, id, accountID)
	i, err := scanIdentity(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrNotFound
	}
	if err != nil {
		return Identity{}, fmt.Errorf("identity: get account row: %w", err)
	}
	return i, nil
}

// Create inserts a new identity. The caller is expected to have already
// validated FromEmail via Service.Create; Repo does not re-check.
func (r *Repo) Create(ctx context.Context, i Identity) (Identity, error) {
	if i.IsDefault {
		return r.createDefault(ctx, i)
	}
	return r.insert(ctx, i)
}

func (r *Repo) insert(ctx context.Context, i Identity) (Identity, error) {
	i.ID = uuid.New()
	row := r.pool.QueryRow(ctx, `
		INSERT INTO webmail_identity (id, email_account_id, owner_email, display_name,
		    from_email, reply_to, signature_html, signature_text, is_default)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
		RETURNING created_at, updated_at`,
		i.ID, i.EmailAccountID, i.OwnerEmail, i.DisplayName, i.FromEmail,
		nullableString(i.ReplyTo), i.SignatureHTML, i.SignatureText, i.IsDefault)
	if err := row.Scan(&i.CreatedAt, &i.UpdatedAt); err != nil {
		return Identity{}, fmt.Errorf("identity: create row: %w", err)
	}
	return i, nil
}

// Update applies a sparse Patch. This unscoped write path is admin-only and
// must not be used from tenant-callable code. When no fields are set it returns
// the current row unchanged. Returns ErrNotFound when the id is unknown.
func (r *Repo) Update(ctx context.Context, id uuid.UUID, p Patch) (Identity, error) {
	if p.IsDefault != nil && *p.IsDefault {
		return r.updateAndPromote(ctx, uuid.Nil, id, p)
	}
	return r.updatePlain(ctx, uuid.Nil, id, p)
}

// UpdateForAccount applies a sparse Patch only when id belongs to accountID.
func (r *Repo) UpdateForAccount(ctx context.Context, accountID uuid.UUID, id uuid.UUID, p Patch) (Identity, error) {
	if err := validateScopedAccountID(accountID); err != nil {
		return Identity{}, err
	}
	if p.IsDefault != nil && *p.IsDefault {
		return r.updateAndPromote(ctx, accountID, id, p)
	}
	return r.updatePlain(ctx, accountID, id, p)
}

func (r *Repo) updatePlain(ctx context.Context, accountID uuid.UUID, id uuid.UUID, p Patch) (Identity, error) {
	set := []string{}
	args := []any{id}
	if p.DisplayName != nil {
		set = append(set, "display_name=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.DisplayName)
	}
	if p.FromEmail != nil {
		set = append(set, "from_email=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.FromEmail)
	}
	if p.ReplyTo != nil {
		set = append(set, "reply_to=$"+strconv.Itoa(len(args)+1))
		args = append(args, nullableString(*p.ReplyTo))
	}
	if p.SignatureHTML != nil {
		set = append(set, "signature_html=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.SignatureHTML)
	}
	if p.SignatureText != nil {
		set = append(set, "signature_text=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.SignatureText)
	}
	if p.IsDefault != nil {
		set = append(set, "is_default=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.IsDefault)
	}
	if len(set) == 0 {
		if accountID != uuid.Nil {
			return r.GetForAccount(ctx, accountID, id)
		}
		return r.Get(ctx, id)
	}
	q := "UPDATE webmail_identity SET " + strings.Join(set, ", ") + ", updated_at=now() WHERE id=$1"
	if accountID != uuid.Nil {
		q += " AND email_account_id=$" + strconv.Itoa(len(args)+1)
		args = append(args, accountID)
	}
	tag, err := r.pool.Exec(ctx, q, args...)
	if err != nil {
		return Identity{}, fmt.Errorf("identity: update row: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return Identity{}, ErrNotFound
	}
	if accountID != uuid.Nil {
		return r.GetForAccount(ctx, accountID, id)
	}
	return r.Get(ctx, id)
}

// Delete removes the identity. This unscoped write path is admin-only and must
// not be used from tenant-callable code. Missing rows return nil (idempotent).
func (r *Repo) Delete(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM webmail_identity WHERE id=$1`, id)
	if err != nil {
		return fmt.Errorf("identity: delete row: %w", err)
	}
	return nil
}

// DeleteForAccount removes id only when it belongs to accountID. Missing rows
// are still treated as success.
func (r *Repo) DeleteForAccount(ctx context.Context, accountID uuid.UUID, id uuid.UUID) error {
	if err := validateScopedAccountID(accountID); err != nil {
		return err
	}
	_, err := r.pool.Exec(ctx, `DELETE FROM webmail_identity WHERE id=$1 AND email_account_id=$2`, id, accountID)
	if err != nil {
		return fmt.Errorf("identity: delete account row: %w", err)
	}
	return nil
}

func validateScopedAccountID(accountID uuid.UUID) error {
	if accountID == uuid.Nil {
		return ErrNotFound
	}
	return nil
}

// nullableString collapses Go's empty string into SQL NULL so the
// reply_to column stores NULL instead of the empty string. scanIdentity
// is the symmetric counterpart on the read path.
func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func scanIdentity(row pgx.Row) (Identity, error) {
	var i Identity
	var reply *string
	if err := row.Scan(&i.ID, &i.EmailAccountID, &i.OwnerEmail, &i.DisplayName, &i.FromEmail,
		&reply, &i.SignatureHTML, &i.SignatureText, &i.IsDefault, &i.CreatedAt, &i.UpdatedAt); err != nil {
		return Identity{}, err
	}
	if reply != nil {
		i.ReplyTo = *reply
	}
	return i, nil
}

func (r *Repo) createDefault(ctx context.Context, i Identity) (Identity, error) {
	var out Identity
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockDefaultIdentity(ctx, tx, i.EmailAccountID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE webmail_identity SET is_default=false, updated_at=now()
			 WHERE email_account_id=$1 AND is_default=true`,
			i.EmailAccountID); err != nil {
			return fmt.Errorf("clear existing default: %w", err)
		}
		i.ID = uuid.New()
		row := tx.QueryRow(ctx, `
			INSERT INTO webmail_identity (id, email_account_id, owner_email, display_name,
			    from_email, reply_to, signature_html, signature_text, is_default)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			RETURNING created_at, updated_at`,
			i.ID, i.EmailAccountID, i.OwnerEmail, i.DisplayName, i.FromEmail,
			nullableString(i.ReplyTo), i.SignatureHTML, i.SignatureText, true)
		if err := row.Scan(&i.CreatedAt, &i.UpdatedAt); err != nil {
			return fmt.Errorf("insert default row: %w", err)
		}
		i.IsDefault = true
		out = i
		return nil
	})
	if err != nil {
		return Identity{}, fmt.Errorf("identity: create default: %w", err)
	}
	return out, nil
}

func (r *Repo) updateAndPromote(ctx context.Context, accountID uuid.UUID, id uuid.UUID, p Patch) (Identity, error) {
	var out Identity
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		targetAccountID := accountID
		var err error
		if targetAccountID == uuid.Nil {
			targetAccountID, err = accountIDForLookup(ctx, tx, id)
			if err != nil {
				return err
			}
		}
		if err := lockDefaultIdentity(ctx, tx, targetAccountID); err != nil {
			return err
		}
		if _, err := accountIDForUpdate(ctx, tx, targetAccountID, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE webmail_identity SET is_default=false, updated_at=now()
			 WHERE email_account_id=$1 AND is_default=true AND id<>$2`,
			targetAccountID, id); err != nil {
			return fmt.Errorf("clear other defaults: %w", err)
		}
		set, args := buildUpdateSet(id, p)
		q := "UPDATE webmail_identity SET " + strings.Join(set, ", ") + ", updated_at=now() WHERE id=$1"
		if accountID != uuid.Nil {
			q += " AND email_account_id=$" + strconv.Itoa(len(args)+1)
			args = append(args, accountID)
		}
		tag, err := tx.Exec(ctx, q, args...)
		if err != nil {
			return fmt.Errorf("promote row: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		row := tx.QueryRow(ctx, `
			SELECT id, email_account_id, owner_email, display_name, from_email,
			       reply_to, signature_html, signature_text, is_default,
			       created_at, updated_at
			FROM webmail_identity WHERE id=$1`, id)
		fresh, err := scanIdentity(row)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("scan promoted row: %w", err)
		}
		out = fresh
		return nil
	})
	if err != nil {
		return Identity{}, fmt.Errorf("identity: promote default: %w", err)
	}
	return out, nil
}

func accountIDForLookup(ctx context.Context, tx pgx.Tx, id uuid.UUID) (uuid.UUID, error) {
	var target uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT email_account_id FROM webmail_identity WHERE id=$1`, id).Scan(&target); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrNotFound
		}
		return uuid.Nil, fmt.Errorf("lookup identity account: %w", err)
	}
	return target, nil
}

func accountIDForUpdate(ctx context.Context, tx pgx.Tx, accountID uuid.UUID, id uuid.UUID) (uuid.UUID, error) {
	var target uuid.UUID
	row := tx.QueryRow(ctx, `SELECT email_account_id FROM webmail_identity WHERE id=$1 AND email_account_id=$2 FOR UPDATE`, id, accountID)
	if err := row.Scan(&target); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrNotFound
		}
		return uuid.Nil, fmt.Errorf("lock identity row: %w", err)
	}
	return target, nil
}

func lockDefaultIdentity(ctx context.Context, tx pgx.Tx, accountID uuid.UUID) error {
	if _, err := tx.Exec(ctx,
		`SELECT pg_advisory_xact_lock($1)`,
		defaultIdentityLockKey(accountID)); err != nil {
		return fmt.Errorf("lock default identity: %w", err)
	}
	return nil
}

func defaultIdentityLockKey(accountID uuid.UUID) int64 {
	sum := sha256.Sum256(append([]byte("webmail_identity_default:"), accountID[:]...))
	// #nosec G115 -- intentional uint64 reinterpret for postgres advisory lock key.
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

func buildUpdateSet(id uuid.UUID, p Patch) ([]string, []any) {
	set := []string{}
	args := []any{id}
	if p.DisplayName != nil {
		set = append(set, "display_name=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.DisplayName)
	}
	if p.FromEmail != nil {
		set = append(set, "from_email=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.FromEmail)
	}
	if p.ReplyTo != nil {
		set = append(set, "reply_to=$"+strconv.Itoa(len(args)+1))
		args = append(args, nullableString(*p.ReplyTo))
	}
	if p.SignatureHTML != nil {
		set = append(set, "signature_html=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.SignatureHTML)
	}
	if p.SignatureText != nil {
		set = append(set, "signature_text=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.SignatureText)
	}
	if p.IsDefault != nil {
		set = append(set, "is_default=$"+strconv.Itoa(len(args)+1))
		args = append(args, *p.IsDefault)
	}
	return set, args
}
