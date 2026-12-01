package repo

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
)

var ErrBackupRepositoryBusy = errors.New("backup: the repository is in use by a running backup, restore, or migration")

// LockBackupRepository coordinates panel replicas before they start agent
// work. Shared users can coexist; forgetting requires exclusive access.
// Node/config locks also keep a handoff or config edit from moving the
// repository underneath a running RPC. Identical local paths conservatively
// share a lock too; S3 credentials and region do not identify stored data.
func LockBackupRepository(ctx context.Context, db *sql.DB, nodeID uuid.UUID, exclusive bool) (release func(), err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire backup repository connection: %w", err)
	}
	// Finalization outlives a cancelled caller, so release explicitly after
	// the RPC and catalog writes finish instead of on context cancellation.
	tx, err := conn.BeginTx(context.WithoutCancel(ctx), nil)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("begin backup repository lock: %w", err), conn.Close())
	}
	release = func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			slog.ErrorContext(ctx, "release backup repository lock", "error", err)
		}
		if err := conn.Close(); err != nil {
			slog.ErrorContext(ctx, "release backup repository connection", "error", err)
		}
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	var url string
	if err = tx.QueryRowContext(ctx, `SELECT c.repo_url FROM nodes n
		JOIN backup_configs c ON c.node_id = n.id WHERE n.id = $1
		FOR KEY SHARE OF n FOR SHARE OF c`, nodeID).Scan(&url); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return release, ErrBackupConfigNotFound
		}
		return release, fmt.Errorf("lock backup repository config: %w", err)
	}
	if url == "" {
		return release, errors.New("backup repository URL is empty")
	}
	if exclusive {
		var acquired bool
		if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 734921))`, url).Scan(&acquired); err != nil {
			return release, fmt.Errorf("lock backup repository exclusively: %w", err)
		}
		if !acquired {
			return release, ErrBackupRepositoryBusy
		}
	} else if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1, 734921))`, url); err != nil {
		return release, fmt.Errorf("lock backup repository for use: %w", err)
	}
	return release, nil
}
