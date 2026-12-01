package panelbackup

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ApplyRetention forgets panel-db snapshots beyond the KeepDaily policy
// and prunes the data they alone referenced. A zero KeepDaily keeps
// every snapshot and never calls restic.
//
// Only this host's snapshots of the configured database are considered;
// other panels and tenant snapshots in a shared repository are untouched.
// Snapshots are grouped by host and tags rather than restic's default
// host and paths: every dump is staged under a fresh temp dir, so path
// grouping would put each snapshot in its own group and keep all of them.
func (s *Service) ApplyRetention(ctx context.Context) error {
	if s.cfg.KeepDaily <= 0 {
		return nil
	}
	conn, err := parsePGConn(s.cfg.DatabaseURL)
	if err != nil {
		return err
	}
	// Restic splits tag arguments at commas. Refuse an ambiguous database
	// tag rather than applying retention to a different snapshot set.
	if strings.Contains(conn.Database, ",") {
		return fmt.Errorf("panelbackup: retention requires a database name without commas")
	}
	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("panelbackup: retention hostname: %w", err)
	}
	if host == "" {
		return fmt.Errorf("panelbackup: retention requires a non-empty hostname")
	}
	if _, err := s.runRestic(ctx,
		"forget",
		"--host", host,
		"--tag", snapshotScopeTag+",panel-db="+conn.Database,
		"--group-by", "host,tags",
		"--keep-daily", strconv.Itoa(s.cfg.KeepDaily),
		"--prune",
	); err != nil {
		return err
	}
	s.logger.Info("panel db retention applied", "keep_daily", s.cfg.KeepDaily)
	return nil
}
