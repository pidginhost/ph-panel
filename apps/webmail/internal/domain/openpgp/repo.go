package openpgp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type openpgpDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Repo persists webmail_user_openpgp_key + webmail_user_openpgp_pubkey_ring rows.
type Repo struct{ db openpgpDB }

// NewRepo binds a Repo to a pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{db: pool} }

// --- Key rows ------------------------------------------------------------

// KeyCreate inserts one private-key row.
func (r *Repo) KeyCreate(ctx context.Context, in Key) (Key, error) {
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now().UTC()
	}
	params, err := json.Marshal(in.KDFParams)
	if err != nil {
		return Key{}, fmt.Errorf("openpgp: encode kdf_params: %w", err)
	}
	var (
		gotID     uuid.UUID
		createdAt time.Time
	)
	err = r.db.QueryRow(ctx, `
INSERT INTO webmail_user_openpgp_key (
    id, email_account_id, key_id, fingerprint_hex, pubkey_armored,
    privkey_ciphertext, privkey_nonce, kdf_name, kdf_params, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10)
RETURNING id, created_at`,
		in.ID, in.EmailAccountID, in.KeyID, in.FingerprintHex, in.PubkeyArmored,
		in.PrivateKeyCiphertext, in.PrivateKeyNonce, in.KDFName, string(params), in.CreatedAt,
	).Scan(&gotID, &createdAt)
	if err != nil {
		if isUniqueViolation(err) {
			return Key{}, ErrAlreadyExists
		}
		return Key{}, fmt.Errorf("openpgp: insert key: %w", err)
	}
	in.ID = gotID
	in.CreatedAt = createdAt
	return in, nil
}

// KeyList returns every key row for one mailbox, newest-created first.
func (r *Repo) KeyList(ctx context.Context, accountID uuid.UUID) ([]Key, error) {
	rows, err := r.db.Query(ctx, `
SELECT id, email_account_id, key_id, fingerprint_hex, pubkey_armored,
       privkey_ciphertext, privkey_nonce, kdf_name, kdf_params,
       created_at, revoked_at
  FROM webmail_user_openpgp_key
 WHERE email_account_id = $1
 ORDER BY created_at DESC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("openpgp: list keys: %w", err)
	}
	defer rows.Close()
	var out []Key
	for rows.Next() {
		k, scanErr := scanKey(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("openpgp: iterate keys: %w", err)
	}
	return out, nil
}

// KeyGet returns one key row by ID + mailbox.
func (r *Repo) KeyGet(ctx context.Context, accountID, id uuid.UUID) (Key, error) {
	row := r.db.QueryRow(ctx, `
SELECT id, email_account_id, key_id, fingerprint_hex, pubkey_armored,
       privkey_ciphertext, privkey_nonce, kdf_name, kdf_params,
       created_at, revoked_at
  FROM webmail_user_openpgp_key
 WHERE email_account_id = $1
   AND id = $2`, accountID, id)
	k, err := scanKey(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Key{}, ErrNotFound
		}
		return Key{}, err
	}
	return k, nil
}

// KeyRevoke sets revoked_at on a key row. Idempotent.
func (r *Repo) KeyRevoke(ctx context.Context, accountID, id uuid.UUID) error {
	ct, err := r.db.Exec(ctx, `
UPDATE webmail_user_openpgp_key
   SET revoked_at = COALESCE(revoked_at, now())
 WHERE email_account_id = $1
   AND id = $2`, accountID, id)
	if err != nil {
		return fmt.Errorf("openpgp: revoke key: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Trust-ring rows -----------------------------------------------------

// RingCreate inserts one trust-ring row.
func (r *Repo) RingCreate(ctx context.Context, in RingEntry) (RingEntry, error) {
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now().UTC()
	}
	in.RecipientEmailLower = strings.ToLower(strings.TrimSpace(in.RecipientEmailLower))
	var (
		gotID     uuid.UUID
		createdAt time.Time
	)
	err := r.db.QueryRow(ctx, `
INSERT INTO webmail_user_openpgp_pubkey_ring (
    id, email_account_id, recipient_email_lower, fingerprint_hex,
    key_id, pubkey_armored, trust_state, created_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING id, created_at`,
		in.ID, in.EmailAccountID, in.RecipientEmailLower, in.FingerprintHex,
		in.KeyID, in.PubkeyArmored, string(in.TrustState), in.CreatedAt,
	).Scan(&gotID, &createdAt)
	if err != nil {
		if isUniqueViolation(err) {
			return RingEntry{}, ErrAlreadyExists
		}
		return RingEntry{}, fmt.Errorf("openpgp: insert ring entry: %w", err)
	}
	in.ID = gotID
	in.CreatedAt = createdAt
	return in, nil
}

// RingList returns every trust-ring row for one mailbox.
func (r *Repo) RingList(ctx context.Context, accountID uuid.UUID) ([]RingEntry, error) {
	rows, err := r.db.Query(ctx, `
SELECT id, email_account_id, recipient_email_lower, fingerprint_hex,
       key_id, pubkey_armored, trust_state, created_at, revoked_at
  FROM webmail_user_openpgp_pubkey_ring
 WHERE email_account_id = $1
 ORDER BY recipient_email_lower ASC, created_at DESC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("openpgp: list ring: %w", err)
	}
	defer rows.Close()
	var out []RingEntry
	for rows.Next() {
		e, scanErr := scanRing(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("openpgp: iterate ring: %w", err)
	}
	return out, nil
}

// RingDelete marks one trust-ring row revoked while preserving history.
func (r *Repo) RingDelete(ctx context.Context, accountID, id uuid.UUID) error {
	ct, err := r.db.Exec(ctx, `
UPDATE webmail_user_openpgp_pubkey_ring
   SET revoked_at = COALESCE(revoked_at, now())
 WHERE email_account_id = $1
   AND id = $2`, accountID, id)
	if err != nil {
		return fmt.Errorf("openpgp: revoke ring entry: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Scan + util helpers -------------------------------------------------

func scanKey(row interface{ Scan(dest ...any) error }) (Key, error) {
	var (
		k       Key
		raw     []byte
		revoked *time.Time
	)
	if err := row.Scan(&k.ID, &k.EmailAccountID, &k.KeyID, &k.FingerprintHex, &k.PubkeyArmored,
		&k.PrivateKeyCiphertext, &k.PrivateKeyNonce, &k.KDFName, &raw, &k.CreatedAt, &revoked); err != nil {
		return Key{}, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &k.KDFParams); err != nil {
			return Key{}, fmt.Errorf("openpgp: decode kdf_params: %w", err)
		}
	}
	k.RevokedAt = revoked
	return k, nil
}

func scanRing(row interface{ Scan(dest ...any) error }) (RingEntry, error) {
	var (
		e       RingEntry
		state   string
		revoked *time.Time
	)
	if err := row.Scan(&e.ID, &e.EmailAccountID, &e.RecipientEmailLower, &e.FingerprintHex,
		&e.KeyID, &e.PubkeyArmored, &state, &e.CreatedAt, &revoked); err != nil {
		return RingEntry{}, err
	}
	e.TrustState = TrustState(state)
	e.RevokedAt = revoked
	return e, nil
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	type pgcoded interface{ SQLState() string }
	var coded pgcoded
	if errors.As(err, &coded) {
		return coded.SQLState() == "23505"
	}
	return false
}
