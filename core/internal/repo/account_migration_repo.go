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

var ErrAccountMigrationNotFound = errors.New("account migration not found")

// ErrAccountMigrationInProgress is returned when the account already has a
// migration running. A second one would suspend, snapshot, and move the
// tenant underneath the first.
var ErrAccountMigrationInProgress = errors.New("an account migration is already running for this account")

// accountMigrationsOneRunning is the unique index that allows one running
// migration per account.
const accountMigrationsOneRunning = "idx_account_migrations_one_running"

type AccountMigrationRepo struct {
	db *sql.DB
}

func NewAccountMigrationRepo(db *sql.DB) *AccountMigrationRepo {
	return &AccountMigrationRepo{db: db}
}

// InsertRunning records a new running migration unless the account already
// has a node migration, a database cluster migration, or a full restore
// running, in which case it returns that job's in-progress error. Running
// rows whose heartbeat is older than staleBefore were left by a panel
// process that died; a stale node migration is failed first so it does not
// block the retry, and stale rows of the other kinds do not count.
func (r *AccountMigrationRepo) InsertRunning(ctx context.Context, m *models.AccountMigration, staleBefore time.Time) error {
	if m == nil {
		return errors.New("repo: nil AccountMigration")
	}
	if m.AccountID == uuid.Nil || m.SourceNodeID == uuid.Nil || m.DestNodeID == uuid.Nil {
		return errors.New("repo: account, source node, and destination node are required")
	}
	m.Status = models.AccountMigrationStatusRunning
	if m.Phase == "" {
		m.Phase = models.AccountMigrationPhaseValidating
	}
	if m.StartedAt.IsZero() {
		m.StartedAt = time.Now().UTC()
	}
	var backupID any
	if m.BackupID != nil {
		backupID = *m.BackupID
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin account migration insert: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if err := claimAccountForJob(ctx, tx, m.AccountID, staleBefore, jobTableAccountMigrations); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE account_migrations
		   SET status = $3, error = $4, finished_at = NOW(), updated_at = NOW()
		 WHERE account_id = $1
		   AND status = 'running'
		   AND heartbeat_at < $2`,
		m.AccountID, staleBefore, models.AccountMigrationStatusFailed, StaleJobError); err != nil {
		return fmt.Errorf("fail stale account migration: %w", err)
	}
	err = tx.QueryRowContext(ctx, `
		INSERT INTO account_migrations
		    (account_id, source_node_id, dest_node_id, backup_id, status, phase, error, started_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id, created_at, updated_at`,
		m.AccountID, m.SourceNodeID, m.DestNodeID, backupID, m.Status, m.Phase, m.Error, m.StartedAt,
	).Scan(&m.ID, &m.CreatedAt, &m.UpdatedAt)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == accountMigrationsOneRunning {
		return ErrAccountMigrationInProgress
	}
	if err != nil {
		return fmt.Errorf("insert account migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit account migration insert: %w", err)
	}
	return nil
}

func (r *AccountMigrationRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.AccountMigration, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, account_id, source_node_id, dest_node_id, backup_id, status,
		       phase, error, started_at, finished_at, created_at, updated_at
		  FROM account_migrations
		 WHERE id = $1`, id)
	return scanAccountMigration(row)
}

func (r *AccountMigrationRepo) List(ctx context.Context, limit, offset int) ([]models.AccountMigration, int, error) {
	if limit <= 0 {
		limit = 100
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_migrations`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count account migrations: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, account_id, source_node_id, dest_node_id, backup_id, status,
		       phase, error, started_at, finished_at, created_at, updated_at
		  FROM account_migrations
		 ORDER BY started_at DESC, created_at DESC
		 LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list account migrations: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	out, err := scanAccountMigrations(rows)
	return out, total, err
}

func (r *AccountMigrationRepo) ListByAccount(ctx context.Context, accountID uuid.UUID, limit, offset int) ([]models.AccountMigration, int, error) {
	if limit <= 0 {
		limit = 100
	}
	var total int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM account_migrations WHERE account_id = $1`, accountID,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count account migrations for account: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, account_id, source_node_id, dest_node_id, backup_id, status,
		       phase, error, started_at, finished_at, created_at, updated_at
		  FROM account_migrations
		 WHERE account_id = $1
		 ORDER BY started_at DESC, created_at DESC
		 LIMIT $2 OFFSET $3`, accountID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list account migrations for account: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	out, err := scanAccountMigrations(rows)
	return out, total, err
}

func (r *AccountMigrationRepo) UpdatePhase(ctx context.Context, id uuid.UUID, phase string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE account_migrations
		   SET phase = $2, updated_at = NOW(), heartbeat_at = NOW()
		 WHERE id = $1 AND status = 'running'`, id, phase)
	if err != nil {
		return fmt.Errorf("update account migration phase: %w", err)
	}
	return jobRowTouched(res)
}

func (r *AccountMigrationRepo) AttachBackup(ctx context.Context, id, backupID uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE account_migrations
		   SET backup_id = $2, updated_at = NOW()
		 WHERE id = $1 AND status = 'running'`, id, backupID)
	if err != nil {
		return fmt.Errorf("attach migration backup: %w", err)
	}
	return jobRowTouched(res)
}

func (r *AccountMigrationRepo) MarkFailed(ctx context.Context, id uuid.UUID, phase, msg string) error {
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `
		UPDATE account_migrations
		   SET status = $2, phase = $3, error = $4, finished_at = $5, updated_at = NOW()
		 WHERE id = $1 AND status = 'running'`, id, models.AccountMigrationStatusFailed, phase, msg, now)
	if err != nil {
		return fmt.Errorf("mark account migration failed: %w", err)
	}
	return jobRowTouched(res)
}

func (r *AccountMigrationRepo) MarkSucceeded(ctx context.Context, id uuid.UUID) error {
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `
		UPDATE account_migrations
		   SET status = $2, phase = $3, error = '', finished_at = $4, updated_at = NOW()
		 WHERE id = $1 AND status = 'running'`, id, models.AccountMigrationStatusSuccess, models.AccountMigrationPhaseCompleted, now)
	if err != nil {
		return fmt.Errorf("mark account migration succeeded: %w", err)
	}
	return jobRowTouched(res)
}

// HasRunningForNode reports whether a migration onto or off nodeID is still
// running. Deleting the node under it would strand the tenant mid-move;
// finished migrations keep the node's id as history and do not block.
func (r *AccountMigrationRepo) HasRunningForNode(ctx context.Context, nodeID uuid.UUID) (bool, error) {
	var running bool
	if err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM account_migrations
			 WHERE status = 'running'
			   AND (source_node_id = $1 OR dest_node_id = $1))`, nodeID).Scan(&running); err != nil {
		return false, fmt.Errorf("check running account migrations for node: %w", err)
	}
	return running, nil
}

// Heartbeat records that the run owning a running migration is alive.
// ErrJobNotRunning means the row has finished or a sweep failed it.
func (r *AccountMigrationRepo) Heartbeat(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE account_migrations
		   SET heartbeat_at = NOW()
		 WHERE id = $1
		   AND status = 'running'`, id)
	if err != nil {
		return fmt.Errorf("account migration heartbeat: %w", err)
	}
	return jobRowTouched(res)
}

// FailStaleRunning fails running migrations whose heartbeat is older than
// staleBefore. The phase is left as it was so the operator can see where the
// dead run stopped; the tenant is not touched.
func (r *AccountMigrationRepo) FailStaleRunning(ctx context.Context, staleBefore time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE account_migrations
		   SET status = $2, error = $3, finished_at = NOW(), updated_at = NOW()
		 WHERE status = 'running'
		   AND heartbeat_at < $1`,
		staleBefore, models.AccountMigrationStatusFailed, StaleJobError)
	if err != nil {
		return 0, fmt.Errorf("fail stale account migrations: %w", err)
	}
	return res.RowsAffected()
}

func scanAccountMigrations(rows *sql.Rows) ([]models.AccountMigration, error) {
	var out []models.AccountMigration
	for rows.Next() {
		row, err := scanAccountMigration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func scanAccountMigration(row interface{ Scan(dest ...any) error }) (*models.AccountMigration, error) {
	var (
		m        models.AccountMigration
		backupID uuid.NullUUID
	)
	err := row.Scan(&m.ID, &m.AccountID, &m.SourceNodeID, &m.DestNodeID, &backupID,
		&m.Status, &m.Phase, &m.Error, &m.StartedAt, &m.FinishedAt, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrAccountMigrationNotFound
		}
		return nil, fmt.Errorf("scan account migration: %w", err)
	}
	if backupID.Valid {
		m.BackupID = &backupID.UUID
	}
	return &m, nil
}
