package smime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Repo is the postgres-backed store for webmail_user_smime_cert. The
// repo persists the AES-GCM ciphertext of the private key material as
// `key_material_ciphertext`; encrypting and decrypting that ciphertext
// is the Service's job (the repo never touches plaintext keys).
type Repo struct{ pool *pgxpool.Pool }

// NewRepo constructs a Repo bound to the given pgx pool.
func NewRepo(pool *pgxpool.Pool) *Repo { return &Repo{pool: pool} }

// Create inserts one cert row. Returns ErrAlreadyExists if the
// (email_account_id, fingerprint_sha256) unique constraint fires.
func (r *Repo) Create(ctx context.Context, in Cert) (Cert, error) {
	if in.ID == uuid.Nil {
		in.ID = uuid.New()
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now().UTC()
	}
	var (
		gotID      uuid.UUID
		identityNS *uuid.UUID
		notBefore  time.Time
		notAfter   time.Time
		createdAt  time.Time
	)
	err := r.pool.QueryRow(ctx, `
INSERT INTO webmail_user_smime_cert (
    id, email_account_id, identity_id, key_material_ciphertext,
    subject_dn, issuer_dn, not_before, not_after,
    fingerprint_sha256, created_at, revoked_at
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NULL)
RETURNING id, identity_id, not_before, not_after, created_at`,
		in.ID, in.EmailAccountID, in.IdentityID, in.KeyMaterialCiphertext,
		in.SubjectDN, in.IssuerDN, in.NotBefore, in.NotAfter,
		in.FingerprintSHA256, in.CreatedAt,
	).Scan(&gotID, &identityNS, &notBefore, &notAfter, &createdAt)
	if err != nil {
		if isUniqueViolation(err) {
			return Cert{}, ErrAlreadyExists
		}
		return Cert{}, fmt.Errorf("smime: insert cert: %w", err)
	}
	in.ID = gotID
	in.IdentityID = identityNS
	in.NotBefore = notBefore
	in.NotAfter = notAfter
	in.CreatedAt = createdAt
	return in, nil
}

// List returns every cert row for a mailbox, newest-created first,
// including revoked rows so the SPA can render the audit history.
func (r *Repo) List(ctx context.Context, accountID uuid.UUID) ([]Cert, error) {
	rows, err := r.pool.Query(ctx, `
SELECT id, email_account_id, identity_id, key_material_ciphertext,
       subject_dn, issuer_dn, not_before, not_after,
       fingerprint_sha256, created_at, revoked_at
  FROM webmail_user_smime_cert
 WHERE email_account_id = $1
 ORDER BY created_at DESC`, accountID)
	if err != nil {
		return nil, fmt.Errorf("smime: list certs: %w", err)
	}
	defer rows.Close()
	var out []Cert
	for rows.Next() {
		c, scanErr := scanCert(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("smime: iterate cert rows: %w", err)
	}
	return out, nil
}

// Get returns one cert by ID + mailbox. Cross-mailbox reads are
// refused with ErrNotFound so an attacker that guesses a UUID cannot
// confirm its existence in a different mailbox.
func (r *Repo) Get(ctx context.Context, accountID, id uuid.UUID) (Cert, error) {
	row := r.pool.QueryRow(ctx, `
SELECT id, email_account_id, identity_id, key_material_ciphertext,
       subject_dn, issuer_dn, not_before, not_after,
       fingerprint_sha256, created_at, revoked_at
  FROM webmail_user_smime_cert
 WHERE email_account_id = $1
   AND id = $2`, accountID, id)
	c, err := scanCert(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Cert{}, ErrNotFound
		}
		return Cert{}, err
	}
	return c, nil
}

// Revoke sets revoked_at = now() on the cert row keyed by
// (accountID, id) and returns the updated row so callers can audit the
// fingerprint. Idempotent: a second revoke is a no-op. Returns
// ErrNotFound when no row matches.
func (r *Repo) Revoke(ctx context.Context, accountID, id uuid.UUID) (Cert, error) {
	row := r.pool.QueryRow(ctx, `
UPDATE webmail_user_smime_cert
   SET revoked_at = COALESCE(revoked_at, now())
 WHERE email_account_id = $1
   AND id = $2
RETURNING id, email_account_id, identity_id, key_material_ciphertext,
       subject_dn, issuer_dn, not_before, not_after,
       fingerprint_sha256, created_at, revoked_at`, accountID, id)
	c, err := scanCert(row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Cert{}, ErrNotFound
		}
		return Cert{}, fmt.Errorf("smime: revoke cert: %w", err)
	}
	return c, nil
}

// scanCert reads one row into a Cert. Accepts both pgx.Row and
// pgx.Rows because List + Get share the column layout.
func scanCert(row interface {
	Scan(dest ...any) error
}) (Cert, error) {
	var (
		c           Cert
		identityID  *uuid.UUID
		revokedAt   *time.Time
		fingerprint []byte
		ciphertext  []byte
	)
	if err := row.Scan(
		&c.ID, &c.EmailAccountID, &identityID, &ciphertext,
		&c.SubjectDN, &c.IssuerDN, &c.NotBefore, &c.NotAfter,
		&fingerprint, &c.CreatedAt, &revokedAt,
	); err != nil {
		return Cert{}, err
	}
	c.IdentityID = identityID
	c.RevokedAt = revokedAt
	c.FingerprintSHA256 = fingerprint
	c.KeyMaterialCiphertext = ciphertext
	return c, nil
}

// isUniqueViolation reports whether err is a Postgres 23505 (unique
// constraint violation). pgx wraps the *pgconn.PgError; we only care
// about the SQLSTATE so a bare string match keeps the dependency
// shallow.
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
