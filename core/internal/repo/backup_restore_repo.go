package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

var (
	ErrBackupRestoreNotFound = errors.New("backup restore not found")
	// ErrBackupRestoreInProgress is returned when the tenant already has a
	// full restore running, or a migration finds one.
	ErrBackupRestoreInProgress = errors.New("a restore is already running for this account")
)

// backupRestoresOneRunning is the unique index that allows one running
// restore per tenant.
const backupRestoresOneRunning = "idx_backup_restores_one_running"

const backupRestoreColumns = `id, tenant_id, backup_id, snapshot_id, status, phase, error,
	left_suspended, started_at, finished_at, updated_at`

// BackupRestoreRepo owns backup_restores rows: one per full tenant restore.
type BackupRestoreRepo struct {
	db *sql.DB
}

func NewBackupRestoreRepo(db *sql.DB) *BackupRestoreRepo {
	return &BackupRestoreRepo{db: db}
}

// InsertRunning records a new running restore unless the tenant already has
// a restore or a migration running, in which case it returns that job's
// in-progress error. Running rows whose heartbeat is older than staleBefore
// were left by a panel process that died; a stale restore is failed first so
// it does not block the retry, and a stale migration does not count.
func (r *BackupRestoreRepo) InsertRunning(ctx context.Context, b *models.BackupRestore, staleBefore time.Time) error {
	if b == nil {
		return errors.New("repo: nil BackupRestore")
	}
	if b.TenantID == uuid.Nil {
		return errors.New("repo: BackupRestore.TenantID is required")
	}
	b.Status = models.BackupRestoreStatusRunning
	if b.Phase == "" {
		b.Phase = models.BackupRestorePhaseQueued
	}
	var backupID any
	if b.BackupID != nil {
		backupID = *b.BackupID
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin backup restore insert: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	// Domain deletion records tombstones under the fleet lock. Admit
	// restores under that same lock so the preflight cannot race it.
	if err := LockDNSFleetActivation(ctx, tx); err != nil {
		return err
	}
	if err := claimAccountForJob(ctx, tx, b.TenantID, staleBefore, jobTableRestores); err != nil {
		return err
	}
	pending, err := AccountPrimaryDeletionPending(ctx, tx, b.TenantID)
	if err != nil {
		return err
	}
	if pending {
		return ErrZoneDeletionPending
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE backup_restores AS br
		   SET status = $3, error = $4, finished_at = NOW(), updated_at = NOW(),
		       left_suspended = EXISTS (
		           SELECT 1 FROM accounts a WHERE a.id = br.tenant_id AND a.status = 'suspended')
		 WHERE br.tenant_id = $1
		   AND status = 'running'
		   AND heartbeat_at < $2`,
		b.TenantID, staleBefore, models.BackupRestoreStatusFailed, StaleJobError); err != nil {
		return fmt.Errorf("fail stale backup restore: %w", err)
	}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO backup_restores (tenant_id, backup_id, snapshot_id, status, phase)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, started_at, updated_at`,
		b.TenantID, backupID, b.SnapshotID, b.Status, b.Phase,
	).Scan(&b.ID, &b.StartedAt, &b.UpdatedAt)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == backupRestoresOneRunning {
		return ErrBackupRestoreInProgress
	}
	if err != nil {
		return fmt.Errorf("insert backup restore: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit backup restore insert: %w", err)
	}
	return nil
}

// SetPhase records how far a running restore has got.
func (r *BackupRestoreRepo) SetPhase(ctx context.Context, id uuid.UUID, phase string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE backup_restores
		   SET phase = $2, updated_at = NOW(), heartbeat_at = NOW()
		 WHERE id = $1 AND status = 'running'`, id, phase)
	if err != nil {
		return fmt.Errorf("update backup restore phase: %w", err)
	}
	return jobRowTouched(res)
}

// Finish records a restore's outcome.
func (r *BackupRestoreRepo) Finish(ctx context.Context, id uuid.UUID, status, phase, errMsg string, leftSuspended bool) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE backup_restores
		   SET status = $2, phase = $3, error = $4, left_suspended = $5,
		       finished_at = NOW(), updated_at = NOW()
		 WHERE id = $1 AND status = 'running'`, id, status, phase, errMsg, leftSuspended)
	if err != nil {
		return fmt.Errorf("finish backup restore: %w", err)
	}
	return jobRowTouched(res)
}

// Heartbeat records that the run owning a running restore is alive.
// ErrJobNotRunning means the row has finished or a sweep failed it.
func (r *BackupRestoreRepo) Heartbeat(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE backup_restores
		   SET heartbeat_at = NOW()
		 WHERE id = $1
		   AND status = 'running'`, id)
	if err != nil {
		return fmt.Errorf("backup restore heartbeat: %w", err)
	}
	return jobRowTouched(res)
}

// FailStaleRunning fails running restores whose heartbeat is older than
// staleBefore. The tenant is not touched: the dead run may have been
// replacing live files, so whatever state it left is recorded as is.
func (r *BackupRestoreRepo) FailStaleRunning(ctx context.Context, staleBefore time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE backup_restores AS br
		   SET status = $2, error = $3, finished_at = NOW(), updated_at = NOW(),
		       left_suspended = EXISTS (
		           SELECT 1 FROM accounts a WHERE a.id = br.tenant_id AND a.status = 'suspended')
		 WHERE br.status = 'running'
		   AND br.heartbeat_at < $1`,
		staleBefore, models.BackupRestoreStatusFailed, StaleJobError)
	if err != nil {
		return 0, fmt.Errorf("fail stale backup restores: %w", err)
	}
	return res.RowsAffected()
}

func (r *BackupRestoreRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.BackupRestore, error) {
	return scanBackupRestore(r.db.QueryRowContext(ctx,
		`SELECT `+backupRestoreColumns+` FROM backup_restores WHERE id = $1`, id))
}

// LatestForTenant returns the tenant's most recent restore, or nil when it
// has never had one.
func (r *BackupRestoreRepo) LatestForTenant(ctx context.Context, tenantID uuid.UUID) (*models.BackupRestore, error) {
	row, err := scanBackupRestore(r.db.QueryRowContext(ctx,
		`SELECT `+backupRestoreColumns+`
		   FROM backup_restores
		  WHERE tenant_id = $1
		  ORDER BY started_at DESC, id DESC
		  LIMIT 1`, tenantID))
	if errors.Is(err, ErrBackupRestoreNotFound) {
		return nil, nil
	}
	return row, err
}

// LatestForBackups supplies lifecycle outcomes for the visible catalog rows.
// Agent progress events do not cover suspension, resumption, or stale jobs.
func (r *BackupRestoreRepo) LatestForBackups(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]*models.BackupRestore, error) {
	out := make(map[uuid.UUID]*models.BackupRestore)
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT ON (backup_id) `+backupRestoreColumns+`
		FROM backup_restores WHERE backup_id = ANY($1)
		ORDER BY backup_id, started_at DESC, id DESC`, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("list latest backup restores: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	for rows.Next() {
		row, err := scanBackupRestore(rows)
		if err != nil {
			return nil, err
		}
		out[*row.BackupID] = row
	}
	return out, rows.Err()
}

func scanBackupRestore(row interface{ Scan(dest ...any) error }) (*models.BackupRestore, error) {
	var (
		b        models.BackupRestore
		backupID uuid.NullUUID
	)
	err := row.Scan(&b.ID, &b.TenantID, &backupID, &b.SnapshotID, &b.Status, &b.Phase, &b.Error,
		&b.LeftSuspended, &b.StartedAt, &b.FinishedAt, &b.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrBackupRestoreNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan backup restore: %w", err)
	}
	if backupID.Valid {
		b.BackupID = &backupID.UUID
	}
	return &b, nil
}
