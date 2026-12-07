package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
)

// ErrTOTPEncryptionNotConfigured reports that the panel has no ENCRYPTION_KEY,
// so a TOTP secret cannot be sealed. Callers refuse the operation rather than
// store the secret in clear.
var ErrTOTPEncryptionNotConfigured = errors.New("repo: ENCRYPTION_KEY is not configured, so a TOTP secret cannot be sealed")

// ErrNoTOTPSecret reports that the user has no TOTP secret stored.
var ErrNoTOTPSecret = errors.New("repo: no TOTP secret is stored for the user")

var ErrTOTPAlreadyEnabled = errors.New("repo: TOTP is already enabled")

// TOTPSecretRepo owns users.totp_secret_enc, the AES-256-GCM sealed TOTP
// seed. It is the only code that reads or writes a TOTP secret: the plaintext
// exists only while a code is enrolled or verified and never rides on
// models.User, so no user listing, log line or API response can carry it.
//
// users.totp_secret is the plaintext column secrets lived in before they were
// sealed. Nothing writes it any more; SealLegacy moves what is left into the
// sealed column, and VerifyCode still reads it for a row the sweep has not
// reached (a panel started without ENCRYPTION_KEY).
type TOTPSecretRepo struct {
	db      DBTX
	keyring *crypto.Keyring
}

func NewTOTPSecretRepo(db DBTX, keyring *crypto.Keyring) *TOTPSecretRepo {
	return &TOTPSecretRepo{db: db, keyring: keyring}
}

// Set seals secret and stores it as the user's TOTP secret, clearing any
// legacy plaintext copy and the replay record of the previous secret in the
// same statement. An enabled secret cannot be replaced by a racing setup.
func (r *TOTPSecretRepo) Set(ctx context.Context, userID uuid.UUID, secret string) error {
	if !r.keyring.Configured() {
		return ErrTOTPEncryptionNotConfigured
	}
	sealed, err := r.keyring.Encrypt([]byte(secret))
	if err != nil {
		return fmt.Errorf("seal totp secret for user %s: %w", userID, err)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE users SET totp_secret_enc=$2, totp_secret=NULL, totp_last_step=NULL, updated_at=NOW() WHERE id=$1 AND NOT totp_enabled`,
		userID, sealed,
	)
	if err != nil {
		return fmt.Errorf("store totp secret for user %s: %w", userID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store totp secret for user %s: %w", userID, err)
	}
	if n != 1 {
		return ErrTOTPAlreadyEnabled
	}
	return nil
}

// VerifyCode reports whether code is a valid TOTP code for the user's secret
// and accepts it at most once: the code's time step must be newer than the
// last step accepted for this secret (RFC 6238 section 5.2). The check and the
// record of the new step are one conditional UPDATE, so of any number of
// concurrent requests carrying one code exactly one is accepted, and a code
// validated against a secret replaced meanwhile is refused. It returns
// ErrNoTOTPSecret when the user has no secret in the expected enabled state.
func (r *TOTPSecretRepo) VerifyCode(ctx context.Context, userID uuid.UUID, code string, enabled bool) (bool, error) {
	return r.verifyCode(ctx, userID, code, enabled, "totp_last_step=$2")
}

// Enable consumes a pending secret's code and enables that exact enrolment.
func (r *TOTPSecretRepo) Enable(ctx context.Context, userID uuid.UUID, code string, hashedCodes []string) (bool, error) {
	return r.verifyCode(ctx, userID, code, false,
		"totp_last_step=$2, totp_enabled=true, backup_codes=$6, updated_at=NOW()", pq.Array(hashedCodes))
}

// Disable consumes an enabled secret's code by removing that enrolment.
func (r *TOTPSecretRepo) Disable(ctx context.Context, userID uuid.UUID, code string) (bool, error) {
	return r.verifyCode(ctx, userID, code, true,
		"totp_last_step=NULL, totp_enabled=false, totp_secret=NULL, totp_secret_enc=NULL, backup_codes=NULL, updated_at=NOW()")
}

// RegenerateBackupCodes consumes a code and replaces the same enrolment's codes.
func (r *TOTPSecretRepo) RegenerateBackupCodes(ctx context.Context, userID uuid.UUID, code string, hashedCodes []string) (bool, error) {
	return r.verifyCode(ctx, userID, code, true,
		"totp_last_step=$2, backup_codes=$6, updated_at=NOW()", pq.Array(hashedCodes))
}

func (r *TOTPSecretRepo) verifyCode(ctx context.Context, userID uuid.UUID, code string, enabled bool, assignments string, extraArgs ...any) (bool, error) {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return false, nil
	}
	var (
		legacy sql.NullString
		sealed []byte
	)
	err := r.db.QueryRowContext(ctx,
		`SELECT totp_secret, totp_secret_enc FROM users WHERE id=$1 AND totp_enabled=$2`, userID, enabled,
	).Scan(&legacy, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNoTOTPSecret
	}
	if err != nil {
		return false, fmt.Errorf("load totp secret for user %s: %w", userID, err)
	}
	secret, ok, err := r.unseal(userID, legacy, sealed)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, ErrNoTOTPSecret
	}
	step, ok := auth.MatchTOTPStep(secret, code, time.Now())
	if !ok {
		return false, nil
	}
	args := append([]any{userID, step, legacy, sealed, enabled}, extraArgs...)
	// #nosec G202 -- assignments is a fixed SQL fragment supplied only by the methods above.
	res, err := r.db.ExecContext(ctx,
		`UPDATE users SET `+assignments+`
		 WHERE id=$1
		   AND (totp_last_step IS NULL OR totp_last_step < $2)
		   AND totp_secret IS NOT DISTINCT FROM $3
		   AND totp_secret_enc IS NOT DISTINCT FROM $4
		   AND totp_enabled=$5`, args...,
	)
	if err != nil {
		return false, fmt.Errorf("record totp step for user %s: %w", userID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("record totp step for user %s: %w", userID, err)
	}
	return n == 1, nil
}

// unseal returns the secret held by a row's two columns. A plaintext value
// in the legacy column wins over the sealed one: this code never writes
// plaintext and clears it whenever it seals, so a plaintext value is either a
// row the sweep has not reached or a write newer than the sealed value.
func (r *TOTPSecretRepo) unseal(userID uuid.UUID, legacy sql.NullString, sealed []byte) (string, bool, error) {
	if legacy.Valid && legacy.String != "" {
		return legacy.String, true, nil
	}
	if len(sealed) == 0 {
		return "", false, nil
	}
	plain, err := r.keyring.Decrypt(sealed)
	if err != nil {
		return "", false, fmt.Errorf("unseal totp secret for user %s: %w", userID, err)
	}
	return string(plain), true, nil
}

// SealLegacy moves every plaintext secret left in users.totp_secret into the
// sealed column and clears the plaintext, returning how many rows it sealed.
// It is idempotent and safe to run on every start. Each row is swapped only
// while it still holds the value that was read, so a concurrent enrolment or
// disable is never overwritten with a stale secret.
func (r *TOTPSecretRepo) SealLegacy(ctx context.Context) (int, error) {
	type legacyRow struct {
		id     uuid.UUID
		secret string
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, totp_secret FROM users WHERE totp_secret IS NOT NULL`)
	if err != nil {
		return 0, fmt.Errorf("list plaintext totp secrets: %w", err)
	}
	var pending []legacyRow
	for rows.Next() {
		var row legacyRow
		if err := rows.Scan(&row.id, &row.secret); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan plaintext totp secret: %w", err)
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("list plaintext totp secrets: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close plaintext totp secret rows: %w", err)
	}
	if len(pending) == 0 {
		return 0, nil
	}
	if !r.keyring.Configured() {
		return 0, ErrTOTPEncryptionNotConfigured
	}

	sealedRows := 0
	for _, row := range pending {
		sealed, err := r.keyring.Encrypt([]byte(row.secret))
		if err != nil {
			return sealedRows, fmt.Errorf("seal totp secret for user %s: %w", row.id, err)
		}
		res, err := r.db.ExecContext(ctx,
			`UPDATE users SET totp_secret_enc=$2, totp_secret=NULL, updated_at=NOW()
			 WHERE id=$1 AND totp_secret=$3`,
			row.id, sealed, row.secret,
		)
		if err != nil {
			return sealedRows, fmt.Errorf("store sealed totp secret for user %s: %w", row.id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return sealedRows, fmt.Errorf("store sealed totp secret for user %s: %w", row.id, err)
		}
		sealedRows += int(n)
	}
	return sealedRows, nil
}
