// Package repo — PKI material backing the mTLS bootstrap flow.
//
// The private key is encrypted at rest with AES-256-GCM using the global
// ENCRYPTION_KEY; this repo is the only place those two operations happen,
// so callers never see ciphertext bytes.
package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ErrPKINotFound is returned when the requested pki_material row does not
// exist. Distinguishing "not found" from "query error" lets the CA package
// treat first-run generation as a normal path instead of an error path.
var ErrPKINotFound = errors.New("pki material not found")

// pkiAdvisoryLockKey is an arbitrary, repo-wide constant passed to
// pg_advisory_xact_lock so every PKI mutation (CA generation, panel cert
// rotation) serialises on the same lock. Two concurrent LoadOrInsert
// callers therefore cannot both "generate then save" — the loser reads
// the winner's row. The value is any constant int64; changing it would
// require downtime, so don't.
const pkiAdvisoryLockKey = int64(7_425_013_961) //nolint:revive // see doc

type PKIRepo struct {
	db      *sql.DB
	keyring *crypto.Keyring
}

// NewPKIRepo binds the repo to a database and the encryption keyring used for
// private-key encryption. The keyring encrypts with the primary ENCRYPTION_KEY
// and decrypts with the primary then the previous key during a rotation.
func NewPKIRepo(db *sql.DB, keyring *crypto.Keyring) *PKIRepo {
	return &PKIRepo{db: db, keyring: keyring}
}

// LoadOrInsert atomically returns the PKI material for the given kind,
// calling generate() and persisting the result when no row exists yet.
// The transaction acquires pg_advisory_xact_lock so two panels booting
// against a fresh database cannot both generate a CA and race each other
// to save — the loser reads the winner's row. Callers that only need a
// plain read should use Load.
func (r *PKIRepo) LoadOrInsert(ctx context.Context, kind models.PKIMaterialKind, generate func() (*models.PKIMaterial, error)) (*models.PKIMaterial, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, pkiAdvisoryLockKey); err != nil {
		return nil, fmt.Errorf("pki lock: %w", err)
	}

	var (
		certPEM []byte
		keyEnc  []byte
		pki     = &models.PKIMaterial{Kind: kind}
	)
	err = tx.QueryRowContext(ctx,
		`SELECT cert_pem, private_key_encrypted, not_before, not_after, created_at
		 FROM pki_material WHERE kind = $1`, string(kind),
	).Scan(&certPEM, &keyEnc, &pki.NotBefore, &pki.NotAfter, &pki.CreatedAt)

	switch {
	case err == nil:
		plain, derr := r.keyring.Decrypt(keyEnc)
		if derr != nil {
			return nil, fmt.Errorf("decrypt pki %s: %w", kind, derr)
		}
		pki.CertPEM = certPEM
		pki.PrivateKey = plain
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		return pki, nil
	case !errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("load pki %s: %w", kind, err)
	}

	// Row missing under the lock — safe to generate.
	fresh, err := generate()
	if err != nil {
		return nil, err
	}
	enc, err := r.keyring.Encrypt(fresh.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("encrypt pki %s: %w", kind, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO pki_material (kind, cert_pem, private_key_encrypted, not_before, not_after)
		 VALUES ($1, $2, $3, $4, $5)`,
		string(fresh.Kind), fresh.CertPEM, enc, fresh.NotBefore, fresh.NotAfter,
	); err != nil {
		return nil, fmt.Errorf("insert pki %s: %w", kind, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return fresh, nil
}

// Load returns the PKI material for the given kind, decrypting the private
// key in-process. Returns ErrPKINotFound when the row is missing.
func (r *PKIRepo) Load(ctx context.Context, kind models.PKIMaterialKind) (*models.PKIMaterial, error) {
	var (
		certPEM []byte
		keyEnc  []byte
		pki     = &models.PKIMaterial{Kind: kind}
	)
	err := r.db.QueryRowContext(ctx,
		`SELECT cert_pem, private_key_encrypted, not_before, not_after, created_at
		 FROM pki_material WHERE kind = $1`, string(kind),
	).Scan(&certPEM, &keyEnc, &pki.NotBefore, &pki.NotAfter, &pki.CreatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrPKINotFound
		}
		return nil, fmt.Errorf("load pki %s: %w", kind, err)
	}
	pki.CertPEM = certPEM

	keyPlain, err := r.keyring.Decrypt(keyEnc)
	if err != nil {
		return nil, fmt.Errorf("decrypt pki %s: %w", kind, err)
	}
	pki.PrivateKey = keyPlain
	return pki, nil
}

// Save upserts the PKI material, encrypting the private key before write.
// Save is called exactly twice in the lifetime of a panel deployment (once
// for the root CA, once for the panel cert) unless a key is rotated.
func (r *PKIRepo) Save(ctx context.Context, pki *models.PKIMaterial) error {
	keyEnc, err := r.keyring.Encrypt(pki.PrivateKey)
	if err != nil {
		return fmt.Errorf("encrypt pki %s: %w", pki.Kind, err)
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO pki_material (kind, cert_pem, private_key_encrypted, not_before, not_after)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (kind) DO UPDATE SET
		   cert_pem              = EXCLUDED.cert_pem,
		   private_key_encrypted = EXCLUDED.private_key_encrypted,
		   not_before            = EXCLUDED.not_before,
		   not_after             = EXCLUDED.not_after,
		   created_at            = NOW()`,
		string(pki.Kind), pki.CertPEM, keyEnc, pki.NotBefore, pki.NotAfter,
	)
	if err != nil {
		return fmt.Errorf("save pki %s: %w", pki.Kind, err)
	}
	return nil
}
