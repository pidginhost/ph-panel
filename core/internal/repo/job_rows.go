package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ErrAccountNotFound is returned when a job is started for an account that
// does not exist.
var ErrAccountNotFound = errors.New("account not found")

// ErrJobNotRunning is returned by a heartbeat on a row that is no longer
// running: it finished, or a sweep failed it after its run went quiet.
var ErrJobNotRunning = errors.New("job row is no longer running")

// StaleJobError is the error recorded on a running row whose run stopped
// heartbeating, which happens when the panel process driving it dies.
const StaleJobError = "interrupted: the panel process running this job stopped before it finished"

func jobRowTouched(res sql.Result) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("job heartbeat rows affected: %w", err)
	}
	if n == 0 {
		return ErrJobNotRunning
	}
	return nil
}

// Tables whose running rows claim an account. A full restore, a node
// migration, and a database cluster migration all suspend the tenant and
// rewrite its data, so at most one of them may run per account.
const (
	jobTableRestores          = "backup_restores"
	jobTableAccountMigrations = "account_migrations"
	jobTableDbClusterMigrate  = "db_cluster_migrations"
)

var accountJobChecks = []struct {
	table  string
	expire string
	query  string
	busy   error
}{
	{jobTableRestores, `
		UPDATE backup_restores AS br
		   SET status = 'failed', error = $3, finished_at = NOW(), updated_at = NOW(),
		       left_suspended = EXISTS (
		           SELECT 1 FROM accounts a WHERE a.id = br.tenant_id AND a.status = 'suspended')
		 WHERE tenant_id = $1 AND status = 'running' AND heartbeat_at < $2`, `
		SELECT EXISTS (
			SELECT 1 FROM backup_restores
			 WHERE tenant_id = $1 AND status = 'running' AND heartbeat_at >= $2)`, ErrBackupRestoreInProgress},
	{jobTableAccountMigrations, `
		UPDATE account_migrations
		   SET status = 'failed', error = $3, finished_at = NOW(), updated_at = NOW()
		 WHERE account_id = $1 AND status = 'running' AND heartbeat_at < $2`, `
		SELECT EXISTS (
			SELECT 1 FROM account_migrations
			 WHERE account_id = $1 AND status = 'running' AND heartbeat_at >= $2)`, ErrAccountMigrationInProgress},
	{jobTableDbClusterMigrate, `
		UPDATE db_cluster_migrations
		   SET status = 'failed', error = $3, finished_at = NOW(), updated_at = NOW()
		 WHERE account_id = $1 AND status = 'running' AND heartbeat_at < $2`, `
		SELECT EXISTS (
			SELECT 1 FROM db_cluster_migrations
			 WHERE account_id = $1 AND status = 'running' AND heartbeat_at >= $2)`, ErrDbClusterMigrationInProgress},
}

// claimAccountForJob locks the account row and checks that no other kind of
// job holds it. own is the caller's table, whose unique index enforces one
// running row of its own kind. Rows whose heartbeat is older than
// staleBefore are failed in the same transaction, so a replaced worker cannot
// renew its claim. The lock serialises concurrent starts, so each sees the
// other's row before inserting its own.
func claimAccountForJob(ctx context.Context, tx *sql.Tx, accountID uuid.UUID, staleBefore time.Time, own string) error {
	var id uuid.UUID
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 FOR UPDATE`, accountID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAccountNotFound
	}
	if err != nil {
		return fmt.Errorf("lock account %s: %w", accountID, err)
	}
	for _, check := range accountJobChecks {
		if check.table == own {
			continue
		}
		// Retire before checking: a concurrent heartbeat either refreshes the
		// row before this update, or sees a failed row after we commit.
		if _, err := tx.ExecContext(ctx, check.expire, accountID, staleBefore, StaleJobError); err != nil {
			return fmt.Errorf("retire stale %s: %w", check.table, err)
		}
		var busy bool
		if err := tx.QueryRowContext(ctx, check.query, accountID, staleBefore).Scan(&busy); err != nil {
			return fmt.Errorf("check running %s: %w", check.table, err)
		}
		if busy {
			return check.busy
		}
	}
	return nil
}
