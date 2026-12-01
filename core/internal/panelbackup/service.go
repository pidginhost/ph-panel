package panelbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const defaultStageRoot = "/var/lib/phpanel/panel-backup-stage"

// snapshotTag tags every panel-db snapshot so operators and retention
// sweeps can distinguish them from per-tenant snapshots in the same
// repository.
const snapshotScopeTag = "scope=panel-node"

// BackupResult is what a successful Backup reports back to the caller.
type BackupResult struct {
	SnapshotID string
	Bytes      int64
	SHA256     string
	DumpName   string
}

// Service backs up and restores the panel's own Postgres database via
// pg_dump/pg_restore and restic.
type Service struct {
	cfg    Config
	exec   Executor
	logger *slog.Logger
}

// New builds a Service. A nil logger falls back to slog.Default.
func New(cfg Config, exec Executor, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{cfg: cfg, exec: exec, logger: logger}
}

func (s *Service) stageRoot() string {
	if s.cfg.StageRoot != "" {
		return s.cfg.StageRoot
	}
	return defaultStageRoot
}

// Backup dumps the panel database and stores it in restic. The restic
// repository is initialised on first use. The staging directory (which
// holds the plaintext dump) is always removed before returning, even on
// failure, so dumps never linger on disk.
func (s *Service) Backup(ctx context.Context) (res *BackupResult, err error) {
	conn, err := parsePGConn(s.cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	if err := s.ensureRepo(ctx); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(s.stageRoot(), 0o700); err != nil {
		return nil, fmt.Errorf("panelbackup: create stage root: %w", err)
	}
	stageDir, err := os.MkdirTemp(s.stageRoot(), "panel-db-")
	if err != nil {
		return nil, fmt.Errorf("panelbackup: create stage dir: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(stageDir); rmErr != nil && err == nil {
			err = fmt.Errorf("panelbackup: clean stage dir: %w", rmErr)
		}
	}()

	dumpPath := filepath.Join(stageDir, "panel-db-"+sanitizeName(conn.Database)+".dump")
	if err := s.dump(ctx, conn, dumpPath); err != nil {
		return nil, err
	}
	sum, err := fileSHA256(dumpPath)
	if err != nil {
		return nil, err
	}

	out, err := s.runRestic(ctx,
		"backup", "--json",
		"--tag", "panel-db="+conn.Database,
		"--tag", snapshotScopeTag,
		dumpPath,
	)
	if err != nil {
		return nil, err
	}
	summary, err := parseBackupSummary(out)
	if err != nil {
		return nil, err
	}
	s.logger.Info("panel db backup completed",
		"snapshot_id", summary.SnapshotID, "bytes", summary.TotalBytes, "sha256", sum)
	return &BackupResult{
		SnapshotID: summary.SnapshotID,
		Bytes:      summary.TotalBytes,
		SHA256:     sum,
		DumpName:   filepath.Base(dumpPath),
	}, nil
}

// dump runs pg_dump in restic's custom archive format. The connection
// secrets travel via the environment; only the (non-secret) database
// name is passed as an argument.
func (s *Service) dump(ctx context.Context, conn PGConn, dumpPath string) error {
	res, err := s.exec.RunEnv(ctx, conn.Env(), "pg_dump",
		"--format=custom",
		"--no-owner",
		"--no-acl",
		"--dbname="+conn.Database,
		"--file="+dumpPath,
	)
	if err != nil {
		return fmt.Errorf("panelbackup: pg_dump: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("panelbackup: pg_dump exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// ensureRepo makes restic init idempotent: `cat config` exits 0 with a
// version header when the repo already exists, so we only init when it
// does not.
func (s *Service) ensureRepo(ctx context.Context) error {
	out, err := s.runRestic(ctx, "cat", "config")
	if err == nil && strings.Contains(out, "\"version\"") {
		return nil
	}
	if _, err := s.runRestic(ctx, "init"); err != nil {
		return err
	}
	return nil
}

// runRestic shells out to restic with the config-derived environment.
// stderr is folded into the error so the caller can surface "wrong
// passphrase" / "bucket missing" without scraping logs.
func (s *Service) runRestic(ctx context.Context, args ...string) (string, error) {
	res, err := s.exec.RunEnv(ctx, s.cfg.resticEnv(), "restic", args...)
	if err != nil {
		return res.Stdout, fmt.Errorf("panelbackup: restic %s: %w (stderr: %s)", args[0], err, strings.TrimSpace(res.Stderr))
	}
	if res.ExitCode != 0 {
		return res.Stdout, fmt.Errorf("panelbackup: restic %s exit %d: %s", args[0], res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return res.Stdout, nil
}

// resticBackupSummary is the final --json record restic prints for a
// backup run.
type resticBackupSummary struct {
	MessageType string `json:"message_type"`
	SnapshotID  string `json:"snapshot_id"`
	TotalBytes  int64  `json:"total_bytes_processed"`
}

func parseBackupSummary(stdout string) (*resticBackupSummary, error) {
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var msg resticBackupSummary
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if msg.MessageType == "summary" {
			return &msg, nil
		}
	}
	return nil, errors.New("panelbackup: no summary record in restic --json output")
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- path is a service-controlled staging file, not user input
	if err != nil {
		return "", fmt.Errorf("panelbackup: open dump: %w", err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("panelbackup: hash dump: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sanitizeName strips path separators from a database name before it
// becomes part of a staging filename. Database names are operator
// configuration, not request input, but guarding against traversal is
// cheap insurance.
func sanitizeName(name string) string {
	clean := strings.NewReplacer("/", "_", "..", "_", string(os.PathSeparator), "_").Replace(name)
	if clean == "" {
		return "panel"
	}
	return clean
}
