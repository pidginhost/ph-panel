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

var ErrDbClusterMigrationNotFound = errors.New("db cluster migration not found")

// ErrDbClusterMigrationInProgress is returned when the account already has a
// database cluster migration whose run is still alive.
var ErrDbClusterMigrationInProgress = errors.New("a database cluster migration is already running for this account")

// dbClusterMigrationsOneRunning is the unique index that allows one running
// database cluster migration per account.
const dbClusterMigrationsOneRunning = "idx_db_cluster_migrations_one_running"

type DbClusterMigrationRepo struct {
	db *sql.DB
}

func NewDbClusterMigrationRepo(db *sql.DB) *DbClusterMigrationRepo {
	return &DbClusterMigrationRepo{db: db}
}

const dbClusterMigrationColumns = `id, account_id, target_cluster_id, source_node_id,
	status, phase, reactivate_account, error, started_at, finished_at, created_at, updated_at, run_id`

// InsertRunning records a new running migration unless the account already
// has a migration or a full restore running, in which case it returns that
// job's in-progress error. Rows of other kinds whose heartbeat is older than
// staleBefore belong to dead runs and do not count.
func (r *DbClusterMigrationRepo) InsertRunning(ctx context.Context, m *models.DbClusterMigration, staleBefore time.Time) error {
	if m == nil {
		return errors.New("repo: nil DbClusterMigration")
	}
	if m.AccountID == uuid.Nil || m.TargetClusterID == uuid.Nil {
		return errors.New("repo: account and target cluster are required")
	}
	m.Status = models.DbClusterMigrationStatusRunning
	if m.Phase == "" {
		m.Phase = models.DbClusterMigrationPhaseValidating
	}
	if m.StartedAt.IsZero() {
		m.StartedAt = time.Now().UTC()
	}
	var sourceNode any
	if m.SourceNodeID != nil {
		sourceNode = *m.SourceNodeID
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin db cluster migration insert: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	if err := claimAccountForJob(ctx, tx, m.AccountID, staleBefore, jobTableDbClusterMigrate); err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `
			INSERT INTO db_cluster_migrations
			    (account_id, target_cluster_id, source_node_id, status, phase, reactivate_account, error, started_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			RETURNING id, created_at, updated_at, run_id`,
		m.AccountID, m.TargetClusterID, sourceNode, m.Status, m.Phase, m.ReactivateAccount, m.Error, m.StartedAt,
	).Scan(&m.ID, &m.CreatedAt, &m.UpdatedAt, &m.RunID)
	if isDbClusterMigrationRunningConflict(err) {
		return ErrDbClusterMigrationInProgress
	}
	if err != nil {
		return fmt.Errorf("insert db cluster migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit db cluster migration insert: %w", err)
	}
	return nil
}

func (r *DbClusterMigrationRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.DbClusterMigration, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_cluster_migrations WHERE id = $1`, dbClusterMigrationColumns), id)
	m, err := scanDbClusterMigration(row)
	if err != nil {
		return nil, err
	}
	dbs, err := r.ListDatabases(ctx, id)
	if err != nil {
		return nil, err
	}
	m.Databases = dbs
	return m, nil
}

func (r *DbClusterMigrationRepo) FindLatestIncompleteForAccount(ctx context.Context, accountID, targetClusterID uuid.UUID) (*models.DbClusterMigration, error) {
	row := r.db.QueryRowContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_cluster_migrations
		  WHERE account_id = $1
		    AND target_cluster_id = $2
		    AND status != $3
		  ORDER BY started_at DESC, created_at DESC
		  LIMIT 1`, dbClusterMigrationColumns),
		accountID, targetClusterID, models.DbClusterMigrationStatusSuccess)
	m, err := scanDbClusterMigration(row)
	if err != nil {
		return nil, err
	}
	dbs, err := r.ListDatabases(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	m.Databases = dbs
	return m, nil
}

func (r *DbClusterMigrationRepo) List(ctx context.Context, limit, offset int) ([]models.DbClusterMigration, int, error) {
	if limit <= 0 {
		limit = 100
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM db_cluster_migrations`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count db cluster migrations: %w", err)
	}
	rows, err := r.db.QueryContext(ctx,
		fmt.Sprintf(`SELECT %s FROM db_cluster_migrations
		 ORDER BY started_at DESC, created_at DESC LIMIT $1 OFFSET $2`, dbClusterMigrationColumns), limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list db cluster migrations: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	out, err := scanDbClusterMigrations(rows)
	return out, total, err
}

// MarkRunning claims an incomplete migration so a new run can resume it. A
// row still running under a live heartbeat belongs to another run and is
// refused with ErrDbClusterMigrationInProgress; one whose heartbeat is older
// than staleBefore was left by a dead run and is taken over. Another kind of
// job holding the account refuses the claim with its own in-progress error.
// A successful claim refreshes m, including the run identity used for writes.
func (r *DbClusterMigrationRepo) MarkRunning(ctx context.Context, m *models.DbClusterMigration, staleBefore time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin db cluster migration claim: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var accountID uuid.UUID
	err = tx.QueryRowContext(ctx, `SELECT account_id FROM db_cluster_migrations WHERE id = $1`, m.ID).Scan(&accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDbClusterMigrationNotFound
	}
	if err != nil {
		return fmt.Errorf("load db cluster migration: %w", err)
	}
	if err := claimAccountForJob(ctx, tx, accountID, staleBefore, jobTableDbClusterMigrate); err != nil {
		return err
	}
	claimed, err := scanDbClusterMigration(tx.QueryRowContext(ctx, fmt.Sprintf(`
		UPDATE db_cluster_migrations
		   SET status = $2, error = '', finished_at = NULL, heartbeat_at = NOW(), updated_at = NOW(),
		       run_id = gen_random_uuid()
		 WHERE id = $1
		   AND (status = 'failed' OR (status = $2 AND heartbeat_at < $3))
		 RETURNING %s`, dbClusterMigrationColumns), m.ID, models.DbClusterMigrationStatusRunning, staleBefore))
	if isDbClusterMigrationRunningConflict(err) || errors.Is(err, ErrDbClusterMigrationNotFound) {
		return ErrDbClusterMigrationInProgress
	}
	if err != nil {
		return fmt.Errorf("mark db cluster migration running: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit db cluster migration claim: %w", err)
	}
	*m = *claimed
	return nil
}

// Heartbeat records that the run owning a running migration is alive.
// ErrJobNotRunning means the row finished, a sweep failed it, or another run
// replaced this worker.
func (r *DbClusterMigrationRepo) Heartbeat(ctx context.Context, id, runID uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE db_cluster_migrations
		   SET heartbeat_at = NOW()
		 WHERE id = $1
		   AND status = 'running' AND run_id = $2`, id, runID)
	if err != nil {
		return fmt.Errorf("db cluster migration heartbeat: %w", err)
	}
	return jobRowTouched(res)
}

// FailStaleRunning fails running migrations whose heartbeat is older than
// staleBefore. The phase and per-database progress are kept, so the next
// run for the account resumes where the dead one stopped.
func (r *DbClusterMigrationRepo) FailStaleRunning(ctx context.Context, staleBefore time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE db_cluster_migrations
		   SET status = $2, error = $3, finished_at = NOW(), updated_at = NOW()
		 WHERE status = 'running'
		   AND heartbeat_at < $1`,
		staleBefore, models.DbClusterMigrationStatusFailed, StaleJobError)
	if err != nil {
		return 0, fmt.Errorf("fail stale db cluster migrations: %w", err)
	}
	return res.RowsAffected()
}

func isDbClusterMigrationRunningConflict(err error) bool {
	var pgErr *pq.Error
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.Constraint == dbClusterMigrationsOneRunning
}

func (r *DbClusterMigrationRepo) UpdatePhase(ctx context.Context, id, runID uuid.UUID, phase string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE db_cluster_migrations SET phase = $2, updated_at = NOW(), heartbeat_at = NOW()
		 WHERE id = $1 AND run_id = $3 AND status = 'running'`, id, phase, runID)
	if err != nil {
		return fmt.Errorf("update db cluster migration phase: %w", err)
	}
	return jobRowTouched(res)
}

// MoveAccountToCluster checks ownership in the same transaction as the pointer
// change. The account lock comes first, matching claimAccountForJob, so a
// paused worker cannot move the account underneath its replacement.
func (r *DbClusterMigrationRepo) MoveAccountToCluster(ctx context.Context, m *models.DbClusterMigration) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin db cluster pointer move: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	var accountID uuid.UUID
	if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND status != 'deleted' FOR UPDATE`, m.AccountID).Scan(&accountID); err != nil {
		return fmt.Errorf("lock db cluster migration account: %w", err)
	}
	res, err := tx.ExecContext(ctx, `UPDATE db_cluster_migrations SET heartbeat_at = NOW()
		WHERE id = $1 AND run_id = $2 AND status = 'running'`, m.ID, m.RunID)
	if err != nil {
		return fmt.Errorf("check db cluster pointer claim: %w", err)
	}
	if err := jobRowTouched(res); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE accounts SET db_cluster_id = $2, updated_at = NOW() WHERE id = $1`, accountID, m.TargetClusterID); err != nil {
		return fmt.Errorf("move db cluster pointer: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit db cluster pointer move: %w", err)
	}
	return nil
}

func (r *DbClusterMigrationRepo) MarkFailed(ctx context.Context, id, runID uuid.UUID, phase, msg string) error {
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `
		UPDATE db_cluster_migrations
		   SET status = $2, phase = $3, error = $4, finished_at = $5, updated_at = NOW()
		 WHERE id = $1 AND run_id = $6 AND status = 'running'`, id, models.DbClusterMigrationStatusFailed, phase, msg, now, runID)
	if err != nil {
		return fmt.Errorf("mark db cluster migration failed: %w", err)
	}
	return jobRowTouched(res)
}

func (r *DbClusterMigrationRepo) MarkSucceeded(ctx context.Context, id, runID uuid.UUID) error {
	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx, `
		UPDATE db_cluster_migrations
		   SET status = $2, phase = $3, error = '', finished_at = $4, updated_at = NOW()
		 WHERE id = $1 AND run_id = $5 AND status = 'running'`, id, models.DbClusterMigrationStatusSuccess, models.DbClusterMigrationPhaseCompleted, now, runID)
	if err != nil {
		return fmt.Errorf("mark db cluster migration succeeded: %w", err)
	}
	return jobRowTouched(res)
}

// UpsertDatabase records or updates one database's per-migration progress.
func (r *DbClusterMigrationRepo) UpsertDatabase(ctx context.Context, runID uuid.UUID, d *models.DbClusterMigrationDatabase) error {
	if d == nil || d.MigrationID == uuid.Nil || d.DatabaseID == uuid.Nil {
		return errors.New("repo: migration and database are required")
	}
	if d.Phase == "" {
		d.Phase = models.DbClusterMigrationDBPhasePending
	}
	res, err := r.db.ExecContext(ctx, `
		WITH claim AS (
			SELECT id FROM db_cluster_migrations
			 WHERE id = $1 AND run_id = $6 AND status = 'running' FOR UPDATE
		)
		INSERT INTO db_cluster_migration_databases (migration_id, database_id, phase, bytes, error)
		SELECT id, $2, $3, $4, $5 FROM claim
		ON CONFLICT (migration_id, database_id) DO UPDATE
		   SET phase = EXCLUDED.phase, bytes = EXCLUDED.bytes, error = EXCLUDED.error, updated_at = NOW()`,
		d.MigrationID, d.DatabaseID, d.Phase, d.Bytes, d.Error, runID)
	if err != nil {
		return fmt.Errorf("upsert db cluster migration database: %w", err)
	}
	return jobRowTouched(res)
}

func (r *DbClusterMigrationRepo) ListDatabases(ctx context.Context, migrationID uuid.UUID) ([]models.DbClusterMigrationDatabase, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT migration_id, database_id, phase, bytes, error, created_at, updated_at
		  FROM db_cluster_migration_databases
		 WHERE migration_id = $1
		 ORDER BY created_at`, migrationID)
	if err != nil {
		return nil, fmt.Errorf("list db cluster migration databases: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []models.DbClusterMigrationDatabase
	for rows.Next() {
		var d models.DbClusterMigrationDatabase
		if err := rows.Scan(&d.MigrationID, &d.DatabaseID, &d.Phase, &d.Bytes, &d.Error, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan db cluster migration database: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func scanDbClusterMigrations(rows *sql.Rows) ([]models.DbClusterMigration, error) {
	var out []models.DbClusterMigration
	for rows.Next() {
		m, err := scanDbClusterMigration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func scanDbClusterMigration(row interface{ Scan(dest ...any) error }) (*models.DbClusterMigration, error) {
	var (
		m          models.DbClusterMigration
		sourceNode uuid.NullUUID
	)
	err := row.Scan(&m.ID, &m.AccountID, &m.TargetClusterID, &sourceNode,
		&m.Status, &m.Phase, &m.ReactivateAccount, &m.Error, &m.StartedAt, &m.FinishedAt, &m.CreatedAt, &m.UpdatedAt, &m.RunID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDbClusterMigrationNotFound
		}
		return nil, fmt.Errorf("scan db cluster migration: %w", err)
	}
	if sourceNode.Valid {
		m.SourceNodeID = &sourceNode.UUID
	}
	return &m, nil
}
