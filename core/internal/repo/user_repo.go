package repo

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

const userColumns = `id, email, username, password_hash, role, parent_id, plan_id,
	display_name, status, last_login_at, totp_enabled, backup_codes,
	allowed_node_ids, created_at, updated_at, session_version`

type UserRepo struct {
	db DBTX
}

func NewUserRepo(db DBTX) *UserRepo {
	return &UserRepo{db: db}
}

func scanUser(row interface{ Scan(...interface{}) error }) (*models.User, error) {
	u := &models.User{}
	err := row.Scan(
		&u.ID, &u.Email, &u.Username, &u.PasswordHash, &u.Role, &u.ParentID,
		&u.PlanID, &u.DisplayName, &u.Status, &u.LastLoginAt,
		&u.TOTPEnabled, &u.BackupCodes,
		&u.AllowedNodeIDs, &u.CreatedAt, &u.UpdatedAt, &u.SessionVersion,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (r *UserRepo) FindByEmail(ctx context.Context, email string) (*models.User, error) {
	u, err := scanUser(r.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE email = $1 AND status != 'deleted'`, email,
	))
	if err != nil {
		return nil, fmt.Errorf("find user by email: %w", err)
	}
	return u, nil
}

func (r *UserRepo) FindByUsername(ctx context.Context, username string) (*models.User, error) {
	u, err := scanUser(r.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE username = $1 AND status != 'deleted'`, username,
	))
	if err != nil {
		return nil, fmt.Errorf("find user by username: %w", err)
	}
	return u, nil
}

func (r *UserRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.User, error) {
	u, err := scanUser(r.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = $1`, id,
	))
	if err != nil {
		return nil, fmt.Errorf("find user by id: %w", err)
	}
	return u, nil
}

// ListByIDs returns the users with the given ids, in no particular order.
// An id with no user is left out.
func (r *UserRepo) ListByIDs(ctx context.Context, ids []uuid.UUID) ([]models.User, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = ANY($1)`, pq.Array(ids),
	)
	if err != nil {
		return nil, fmt.Errorf("list users by id: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var users []models.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, *u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate users: %w", err)
	}
	return users, nil
}

func (r *UserRepo) Create(ctx context.Context, u *models.User) error {
	return r.db.QueryRowContext(ctx,
		`INSERT INTO users (email, username, password_hash, role, parent_id, plan_id, display_name, status, allowed_node_ids)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 RETURNING id, created_at, updated_at`,
		u.Email, u.Username, u.PasswordHash, u.Role, u.ParentID, u.PlanID, u.DisplayName, u.Status,
		pq.Array(u.AllowedNodeIDs),
	).Scan(&u.ID, &u.CreatedAt, &u.UpdatedAt)
}

func (r *UserRepo) Update(ctx context.Context, u *models.User) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET email=$2, username=$3, plan_id=$4, display_name=$5, status=$6,
		 allowed_node_ids=$7,
		 session_version=session_version + CASE
		   WHEN role IN ('owner','reseller') AND status='active' AND $6::user_status <> 'active' THEN 1 ELSE 0 END,
		 updated_at=NOW()
		 WHERE id=$1`,
		u.ID, u.Email, u.Username, u.PlanID, u.DisplayName, u.Status,
		pq.Array(u.AllowedNodeIDs),
	)
	return err
}

// ResellerChange contains only the fields supplied on a reseller edit.
// A nil node list keeps the allocation. An empty list clears it.
type ResellerChange struct {
	Email          string
	DisplayName    string
	Status         string
	PlanID         *uuid.UUID
	AllowedNodeIDs []string
	PasswordHash   string
}

func (r *UserRepo) UpdateReseller(ctx context.Context, id uuid.UUID, c ResellerChange) (*models.User, error) {
	return scanUser(r.db.QueryRowContext(ctx, `UPDATE users SET
		email=COALESCE(NULLIF($2, ''), email),
		display_name=COALESCE(NULLIF($3, ''), display_name),
		status=COALESCE(NULLIF($4, '')::user_status, status),
		plan_id=COALESCE($5, plan_id),
		allowed_node_ids=COALESCE($6::uuid[], allowed_node_ids),
		password_hash=COALESCE(NULLIF($7, ''), password_hash),
		session_version=session_version + CASE
		   WHEN $7 <> '' OR (status='active' AND $4 NOT IN ('','active')) THEN 1 ELSE 0 END,
		updated_at=NOW()
		WHERE id=$1 AND role='reseller' RETURNING `+userColumns,
		id, c.Email, c.DisplayName, c.Status, c.PlanID, pq.Array(c.AllowedNodeIDs), c.PasswordHash))
}

// HardDelete removes the user row outright. Used by
// AccountService.TerminateAccount to drop the account-role user that
// owned a now-deleted tenant. Tables that reference users.id with
// ON DELETE CASCADE (api_tokens, preferences, whitelabel_settings) go
// with it; the audit_logs FK is ON DELETE SET NULL so the audit trail
// keeps the role and resource_id columns intact.
//
// The default RESTRICT FK from plans.created_by and the self-reference
// users.parent_id will block the DELETE if the user authored plans or
// still has reseller children. Callers should call this only for leaf
// account-role users; reseller/owner deletion is out of scope for the
// tenant-termination flow.
func (r *UserRepo) HardDelete(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM users WHERE id=$1`, id)
	return err
}

// OwnProfileChange is a signed-in user's edit of their own profile.
// Empty DisplayName, Email, and PasswordHash leave those columns unchanged.
// ExpectPasswordHash,
// when set, is the hash the caller verified the current password against;
// the write then only lands if that hash is still the stored one.
type OwnProfileChange struct {
	DisplayName        string
	Email              string
	PasswordHash       string
	ExpectPasswordHash string
}

// UpdateOwnProfile writes only the columns a user may change about
// themselves, in one statement, so a password change and an email change
// land together or not at all. Password writes also invalidate the session
// version in the same statement. A concurrent status or role change by
// an operator is never overwritten with a stale copy. It reports false
// when no row matched: the user is gone, or ExpectPasswordHash no longer
// matches because the password changed after it was verified.
func (r *UserRepo) UpdateOwnProfile(ctx context.Context, id uuid.UUID, c OwnProfileChange) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE users SET display_name = COALESCE(NULLIF($2::text, ''), display_name),
		   email = COALESCE(NULLIF($3::text, ''), email),
		   password_hash = CASE WHEN $4::text = '' THEN password_hash ELSE $4::text END,
		   session_version = session_version + CASE WHEN $4::text = '' THEN 0 ELSE 1 END,
		   updated_at=NOW()
		 WHERE id=$1 AND ($5::text = '' OR password_hash = $5::text)`,
		id, c.DisplayName, c.Email, c.PasswordHash, c.ExpectPasswordHash,
	)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (r *UserRepo) UpdatePassword(ctx context.Context, id uuid.UUID, passwordHash string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET password_hash=$2, session_version=session_version+1, updated_at=NOW() WHERE id=$1`,
		id, passwordHash,
	)
	return err
}

func (r *UserRepo) UpdateLastLogin(ctx context.Context, id uuid.UUID) error {
	now := time.Now()
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET last_login_at=$2, updated_at=NOW() WHERE id=$1`,
		id, now,
	)
	return err
}

// EnableTOTP marks TOTP as enabled and stores hashed backup codes.
func (r *UserRepo) EnableTOTP(ctx context.Context, id uuid.UUID, hashedCodes []string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET totp_enabled=true, backup_codes=$2, updated_at=NOW() WHERE id=$1`,
		id, pq.Array(hashedCodes),
	)
	return err
}

// DisableTOTP clears the TOTP secret (sealed and any legacy plaintext copy),
// its replay record and the backup codes, and disables 2FA.
func (r *UserRepo) DisableTOTP(ctx context.Context, id uuid.UUID) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET totp_enabled=false, totp_secret=NULL, totp_secret_enc=NULL, totp_last_step=NULL, backup_codes=NULL, updated_at=NOW() WHERE id=$1`,
		id,
	)
	return err
}

// DisableTOTPWithBackupCode consumes a recovery code and removes its enrolment
// in one write, so it cannot disable a replacement enrolled by another request.
func (r *UserRepo) DisableTOTPWithBackupCode(ctx context.Context, id uuid.UUID, codeHash string) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE users SET totp_enabled=false, totp_secret=NULL, totp_secret_enc=NULL, totp_last_step=NULL, backup_codes=NULL, updated_at=NOW()
		 WHERE id=$1 AND totp_enabled AND $2 = ANY(backup_codes)`, id, codeHash)
	if err != nil {
		return false, fmt.Errorf("disable totp with backup code for user %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("disable totp with backup code for user %s: %w", id, err)
	}
	return n == 1, nil
}

// ConsumeBackupCode removes the backup code with the given hash and reports
// whether it was stored. It is one conditional UPDATE: of any number of
// concurrent calls with the same code, the row lock lets exactly one see the
// code and remove it, so a backup code opens at most one session.
func (r *UserRepo) ConsumeBackupCode(ctx context.Context, id uuid.UUID, codeHash string) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE users SET backup_codes=array_remove(backup_codes, $2), updated_at=NOW()
		 WHERE id=$1 AND totp_enabled AND $2 = ANY(backup_codes)`,
		id, codeHash,
	)
	if err != nil {
		return false, fmt.Errorf("consume backup code for user %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("consume backup code for user %s: %w", id, err)
	}
	return n == 1, nil
}

// SetBackupCodes replaces the stored backup codes.
func (r *UserRepo) SetBackupCodes(ctx context.Context, id uuid.UUID, hashedCodes []string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE users SET backup_codes=$2, updated_at=NOW() WHERE id=$1`,
		id, pq.Array(hashedCodes),
	)
	return err
}

func (r *UserRepo) ListAll(ctx context.Context, limit, offset int) ([]models.User, int, error) {
	var total int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE status!='deleted'`,
	).Scan(&total)
	if err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE status!='deleted'
		 ORDER BY created_at DESC LIMIT $1 OFFSET $2`,
		limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var users []models.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, 0, err
		}
		users = append(users, *u)
	}
	return users, total, rows.Err()
}

func (r *UserRepo) ListByRole(ctx context.Context, role string, limit, offset int) ([]models.User, int, error) {
	var total int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE role=$1 AND status!='deleted'`, role,
	).Scan(&total)
	if err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE role=$1 AND status!='deleted'
		 ORDER BY created_at DESC LIMIT $2 OFFSET $3`,
		role, limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var users []models.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, 0, err
		}
		users = append(users, *u)
	}
	return users, total, rows.Err()
}

func (r *UserRepo) ListByParent(ctx context.Context, parentID uuid.UUID, limit, offset int) ([]models.User, int, error) {
	var total int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM users WHERE parent_id=$1 AND status!='deleted'`, parentID,
	).Scan(&total)
	if err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx,
		`SELECT `+userColumns+` FROM users WHERE parent_id=$1 AND status!='deleted'
		 ORDER BY created_at DESC LIMIT $2 OFFSET $3`,
		parentID, limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck

	var users []models.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, 0, err
		}
		users = append(users, *u)
	}
	return users, total, rows.Err()
}
