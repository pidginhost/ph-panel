package panelbackup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	verifyDBPrefix    = "phpanel_verify_"
	verifyDropTimeout = 2 * time.Minute
)

// VerifyResult reports a successful verification.
type VerifyResult struct {
	// SnapshotID is the panel-db snapshot that was test-restored.
	SnapshotID string
	// DumpName is the dump file found inside that snapshot.
	DumpName string
	// Tables is the number of public tables the dump restored into the
	// throwaway database, a coarse "the dump is not empty" signal.
	Tables int
}

// Verify proves the panel-db backup chain is restorable end to end. It
// checks restic repository integrity, restores the latest panel-db
// snapshot into a throwaway directory, and replays the dump into a
// temporary database that is always dropped afterwards. It never touches
// the live panel database, so it is safe to run on a schedule against a
// running panel. The configured panel user must be allowed to CREATE
// DATABASE.
func (s *Service) Verify(ctx context.Context) (res *VerifyResult, err error) {
	conn, err := parsePGConn(s.cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}

	// 1. restic repository integrity. A corrupt repo is caught here
	// before we waste time restoring from it.
	if _, err := s.runRestic(ctx, "check"); err != nil {
		return nil, err
	}

	// 2. Restore the latest snapshot into a throwaway staging directory.
	resolvedID, err := s.resolveRestoreSnapshot(ctx, "latest")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.stageRoot(), 0o700); err != nil {
		return nil, fmt.Errorf("panelbackup: create stage root: %w", err)
	}
	verifyDir, err := os.MkdirTemp(s.stageRoot(), "panel-verify-")
	if err != nil {
		return nil, fmt.Errorf("panelbackup: create verify dir: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(verifyDir); rmErr != nil && err == nil {
			err = fmt.Errorf("panelbackup: clean verify dir: %w", rmErr)
		}
	}()

	if _, err := s.runRestic(ctx, "restore", resolvedID, "--target", verifyDir); err != nil {
		return nil, err
	}
	dumpPath, err := findDump(verifyDir)
	if err != nil {
		return nil, err
	}

	// 3. Replay the dump into a throwaway database.
	tmpDB, err := randomVerifyDBName()
	if err != nil {
		return nil, err
	}
	defer func() {
		// Always drop the throwaway database, even if ctx was cancelled
		// during create/restore, so verification never leaves debris behind.
		dropCtx, dropCancel := context.WithTimeout(context.WithoutCancel(ctx), verifyDropTimeout)
		defer dropCancel()
		if dropErr := s.dropDatabase(dropCtx, conn, tmpDB); dropErr != nil {
			s.logger.Error("panel db verify: drop temp database failed",
				"database", tmpDB, "error", dropErr)
			res = nil
			err = errors.Join(err, dropErr)
		}
	}()
	if err := s.createDatabase(ctx, conn, tmpDB); err != nil {
		return nil, err
	}

	if err := s.restoreInto(ctx, conn, tmpDB, dumpPath); err != nil {
		return nil, err
	}
	tables, err := s.countPublicTables(ctx, conn, tmpDB)
	if err != nil {
		return nil, err
	}
	if tables == 0 {
		return nil, fmt.Errorf("panelbackup: verified restore produced no tables; the backup may be empty")
	}

	s.logger.Info("panel db backup verified",
		"snapshot_id", resolvedID, "tables", tables, "database", conn.Database)
	return &VerifyResult{
		SnapshotID: resolvedID,
		DumpName:   filepath.Base(dumpPath),
		Tables:     tables,
	}, nil
}

// createDatabase creates the throwaway verification database. It
// connects to the maintenance database "postgres" (via --dbname, which
// overrides PGDATABASE) since a database cannot be created from within
// itself.
func (s *Service) createDatabase(ctx context.Context, conn PGConn, name string) error {
	if err := validateVerifyDBName(name); err != nil {
		return err
	}
	res, err := s.exec.RunEnv(ctx, conn.Env(), "psql",
		"--dbname=postgres", "--no-psqlrc", "--set=ON_ERROR_STOP=1",
		"-c", `CREATE DATABASE "`+name+`"`,
	)
	if err != nil {
		return fmt.Errorf("panelbackup: create verify db: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("panelbackup: create verify db exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// dropDatabase removes the throwaway verification database. DROP ... IF
// EXISTS keeps cleanup idempotent if the create half-failed; FORCE
// handles the short backend-cleanup race after a cancelled pg_restore.
func (s *Service) dropDatabase(ctx context.Context, conn PGConn, name string) error {
	if err := validateVerifyDBName(name); err != nil {
		return err
	}
	res, err := s.exec.RunEnv(ctx, conn.Env(), "psql",
		"--dbname=postgres", "--no-psqlrc", "--set=ON_ERROR_STOP=1",
		"-c", `DROP DATABASE IF EXISTS "`+name+`" WITH (FORCE)`,
	)
	if err != nil {
		return fmt.Errorf("panelbackup: drop verify db: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("panelbackup: drop verify db exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// restoreInto replays the dump into the throwaway database. No --clean:
// the target is freshly created and empty.
func (s *Service) restoreInto(ctx context.Context, conn PGConn, name, dumpPath string) error {
	if err := validateVerifyDBName(name); err != nil {
		return err
	}
	res, err := s.exec.RunEnv(ctx, conn.Env(), "pg_restore",
		"--no-owner",
		"--no-acl",
		"--dbname="+name,
		dumpPath,
	)
	if err != nil {
		return fmt.Errorf("panelbackup: verify pg_restore: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("panelbackup: verify pg_restore exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// countPublicTables confirms the restored database actually holds
// objects, a stronger signal than pg_restore's exit code alone.
func (s *Service) countPublicTables(ctx context.Context, conn PGConn, name string) (int, error) {
	if err := validateVerifyDBName(name); err != nil {
		return 0, err
	}
	res, err := s.exec.RunEnv(ctx, conn.Env(), "psql",
		"--dbname="+name, "--no-psqlrc", "--set=ON_ERROR_STOP=1", "-tAc",
		"SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'",
	)
	if err != nil {
		return 0, fmt.Errorf("panelbackup: verify table count: %w", err)
	}
	if res.ExitCode != 0 {
		return 0, fmt.Errorf("panelbackup: verify table count exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	n, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if err != nil {
		return 0, fmt.Errorf("panelbackup: parse verify table count %q: %w", strings.TrimSpace(res.Stdout), err)
	}
	return n, nil
}

// randomVerifyDBName builds a unique, hex-suffixed database name so
// concurrent or crash-orphaned verifications never collide on a fixed
// name. The charset is intentionally [a-z0-9_] so the identifier is
// always safe to quote.
func randomVerifyDBName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("panelbackup: generate verify db name: %w", err)
	}
	return verifyDBPrefix + hex.EncodeToString(b[:]), nil
}

// validateVerifyDBName is defence-in-depth: the name is always generated
// by randomVerifyDBName, but this guarantees nothing but our own
// [a-z0-9_]-prefixed identifier is ever interpolated into SQL.
func validateVerifyDBName(name string) error {
	if !strings.HasPrefix(name, verifyDBPrefix) || len(name) <= len(verifyDBPrefix) || len(name) > 63 {
		return fmt.Errorf("panelbackup: refusing unexpected verify db name %q", name)
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			continue
		}
		return fmt.Errorf("panelbackup: refusing unexpected verify db name %q", name)
	}
	return nil
}
