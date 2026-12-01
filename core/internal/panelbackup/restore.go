package panelbackup

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Restore rolls the panel database back to a restic snapshot. The
// panel binary MUST be stopped first: pg_restore --clean drops and
// recreates objects, and a live panel writing during the restore would
// corrupt the result. The caller (phpanelctl) enforces the operator
// confirmation; this method enforces nothing about panel liveness.
//
// The restored dump is staged under StageRoot and removed before
// returning, even on failure.
func (s *Service) Restore(ctx context.Context, snapshotID string) (err error) {
	if strings.TrimSpace(snapshotID) == "" {
		return fmt.Errorf("panelbackup: snapshot id is required")
	}
	conn, err := parsePGConn(s.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	resolvedSnapshotID, err := s.resolveRestoreSnapshot(ctx, strings.TrimSpace(snapshotID))
	if err != nil {
		return err
	}

	if err := os.MkdirAll(s.stageRoot(), 0o700); err != nil {
		return fmt.Errorf("panelbackup: create stage root: %w", err)
	}
	restoreDir, err := os.MkdirTemp(s.stageRoot(), "panel-restore-")
	if err != nil {
		return fmt.Errorf("panelbackup: create restore dir: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(restoreDir); rmErr != nil && err == nil {
			err = fmt.Errorf("panelbackup: clean restore dir: %w", rmErr)
		}
	}()

	if _, err := s.runRestic(ctx, "restore", resolvedSnapshotID, "--target", restoreDir); err != nil {
		return err
	}
	dumpPath, err := findDump(restoreDir)
	if err != nil {
		return err
	}

	res, err := s.exec.RunEnv(ctx, conn.Env(), "pg_restore",
		"--clean",
		"--if-exists",
		"--no-owner",
		"--no-acl",
		"--dbname="+conn.Database,
		dumpPath,
	)
	if err != nil {
		return fmt.Errorf("panelbackup: pg_restore: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("panelbackup: pg_restore exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	s.logger.Info("panel db restore completed", "snapshot_id", resolvedSnapshotID, "database", conn.Database)
	return nil
}

func (s *Service) resolveRestoreSnapshot(ctx context.Context, snapshotID string) (string, error) {
	if err := validateRestoreSnapshotID(snapshotID); err != nil {
		return "", err
	}
	if snapshotID == "latest" {
		snaps, err := s.listSnapshots(ctx)
		if err != nil {
			return "", err
		}
		if len(snaps) == 0 {
			return "", fmt.Errorf("panelbackup: no panel-db snapshots found")
		}
		id := snapshotRestoreID(latestSnapshot(snaps))
		if id == "" {
			return "", fmt.Errorf("panelbackup: latest panel-db snapshot has no id")
		}
		return id, nil
	}

	snaps, err := s.listSnapshots(ctx, snapshotID)
	if err != nil {
		return "", err
	}
	if len(snaps) == 0 {
		return "", fmt.Errorf("panelbackup: snapshot %q is not a panel-db backup", snapshotID)
	}
	if len(snaps) > 1 {
		return "", fmt.Errorf("panelbackup: snapshot id %q is ambiguous", snapshotID)
	}
	id := snapshotRestoreID(snaps[0])
	if id == "" {
		return "", fmt.Errorf("panelbackup: snapshot %q has no id", snapshotID)
	}
	return id, nil
}

func validateRestoreSnapshotID(snapshotID string) error {
	if snapshotID == "latest" {
		return nil
	}
	if len(snapshotID) < 4 || len(snapshotID) > 64 {
		return fmt.Errorf("panelbackup: snapshot id must be 'latest' or a hex restic snapshot id")
	}
	for _, r := range snapshotID {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			continue
		}
		return fmt.Errorf("panelbackup: snapshot id must be 'latest' or a hex restic snapshot id")
	}
	return nil
}

func latestSnapshot(snaps []Snapshot) Snapshot {
	best := snaps[0]
	bestTime, bestParsed := parseSnapshotTime(best.Time)
	for _, snap := range snaps[1:] {
		t, ok := parseSnapshotTime(snap.Time)
		switch {
		case ok && (!bestParsed || t.After(bestTime)):
			best = snap
			bestTime = t
			bestParsed = true
		case !ok && !bestParsed:
			best = snap
		}
	}
	return best
}

func parseSnapshotTime(value string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func snapshotRestoreID(s Snapshot) string {
	if s.ID != "" {
		return s.ID
	}
	return s.ShortID
}

// findDump walks the restored tree for the single panel-db dump. restic
// reconstructs the dump's original absolute path under --target, so its
// exact location is not known ahead of time; the staging filename
// prefix is stable enough to locate it.
func findDump(root string) (string, error) {
	var found string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, "panel-db-") && strings.HasSuffix(name, ".dump") {
			found = path
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("panelbackup: locate restored dump: %w", err)
	}
	if found == "" {
		return "", fmt.Errorf("panelbackup: no panel-db dump found in snapshot")
	}
	return found, nil
}
