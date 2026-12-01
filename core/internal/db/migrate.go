package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
)

// migrationSerializeLockKey is a fixed key for a session-level Postgres
// advisory lock that serializes RunMigrations callers sharing one
// database. golang-migrate's own lock acquisition has a timeout, so two
// processes racing to migrate the same database (parallel test packages
// against a shared postgres service, or two panel instances starting at
// once) can fail with "timeout: can't acquire database lock". Holding
// this blocking lock first makes callers queue: the first applies the
// pending migrations, the rest then see ErrNoChange immediately. The
// lock is released when we unlock it or the session ends, so a crash
// mid-migration cannot strand it.
const migrationSerializeLockKey int64 = 0x70686D6967726174 // "phmigrat"

type migrationLockConn interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	Close() error
}

// RunMigrations applies all pending database migrations using a
// dedicated connection that the migrator owns and closes. The caller's
// connection pool is never touched.
//
// We open a fresh *sql.DB inside this function rather than reusing the
// caller's pool because the postgres driver's Close releases the
// advisory lock golang-migrate holds, and Close on a WithInstance
// driver also closes the underlying *sql.DB. Reusing the caller's pool
// would force a hard choice between leaking the lock (breaks
// multi-package test runs sharing a postgres service) and closing the
// caller's pool (breaks production after migrate finishes).
//
// migrationsFS contains SQL files at its root (e.g.
// 000001_create_plans.up.sql).
func RunMigrations(dsn string, migrationsFS fs.FS) error {
	migrateDB, err := sql.Open("postgres", dsn)
	if err != nil {
		return fmt.Errorf("open migrate db: %w", err)
	}
	defer migrateDB.Close() //nolint:errcheck

	// Serialize concurrent migrators against this database before
	// golang-migrate takes its own (timeout-bounded) lock. We hold the
	// advisory lock on a single dedicated connection for the lifetime of
	// the migration; pg_advisory_lock blocks rather than erroring, so
	// other callers queue here instead of racing migrate's lock.
	ctx := context.Background()
	releaseLock, err := acquireMigrationSerializeLock(ctx, func(ctx context.Context) (migrationLockConn, error) {
		return migrateDB.Conn(ctx)
	})
	if err != nil {
		return err
	}
	defer releaseLock()

	source, err := iofs.New(migrationsFS, ".")
	if err != nil {
		return fmt.Errorf("create migration source: %w", err)
	}

	driver, err := postgres.WithInstance(migrateDB, &postgres.Config{})
	if err != nil {
		return fmt.Errorf("create migration driver: %w", err)
	}

	m, err := migrate.NewWithInstance("iofs", source, "postgres", driver)
	if err != nil {
		return fmt.Errorf("create migrator: %w", err)
	}
	defer func() {
		if srcErr, dbErr := m.Close(); srcErr != nil || dbErr != nil {
			slog.Warn("migrate close failed", "source_err", srcErr, "db_err", dbErr)
		}
	}()

	if err := m.Up(); err != nil && err != migrate.ErrNoChange {
		return fmt.Errorf("run migrations: %w", err)
	}

	version, dirty, _ := m.Version()
	slog.Info("migrations complete", "version", version, "dirty", dirty)

	return nil
}

func acquireMigrationSerializeLock(
	ctx context.Context,
	connFunc func(context.Context) (migrationLockConn, error),
) (func(), error) {
	lockConn, err := connFunc(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire migrate lock conn: %w", err)
	}
	if _, err := lockConn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", migrationSerializeLockKey); err != nil {
		if closeErr := lockConn.Close(); closeErr != nil {
			slog.Warn("close migration advisory lock conn failed", "err", closeErr)
		}
		return nil, fmt.Errorf("acquire migration advisory lock: %w", err)
	}

	return func() {
		if _, err := lockConn.ExecContext(ctx, "SELECT pg_advisory_unlock($1)", migrationSerializeLockKey); err != nil {
			slog.Warn("release migration advisory lock failed", "err", err)
		}
		if err := lockConn.Close(); err != nil {
			slog.Warn("close migration advisory lock conn failed", "err", err)
		}
	}, nil
}
