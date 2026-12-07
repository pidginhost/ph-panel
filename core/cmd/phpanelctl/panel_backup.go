package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/panelbackup"
)

// newPanelBackupService builds a panel-db backup service from the panel
// config plus the restic/AWS environment. Shared by the panel-db
// commands so the env contract is read in exactly one place.
func newPanelBackupService() (*panelbackup.Service, error) {
	cfg := config.Load()
	pbCfg, err := panelbackup.LoadConfig(cfg.DatabaseURL, os.Getenv)
	if err != nil {
		return nil, err
	}
	return panelbackup.New(pbCfg, panelbackup.RealExecutor{}, slog.Default()), nil
}

func runBackupPanelDB(args []string) error {
	fs := flag.NewFlagSet("backup-panel-db", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("backup-panel-db takes no positional arguments")
	}

	svc, err := newPanelBackupService()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	res, err := svc.Backup(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("panel db backup complete\n  snapshot : %s\n  bytes    : %d\n  sha256   : %s\n  dump     : %s\n",
		res.SnapshotID, res.Bytes, res.SHA256, res.DumpName)
	// Retention runs only after a stored backup, so a failed dump never
	// thins out the snapshots a restore would need.
	if err := svc.ApplyRetention(ctx); err != nil {
		return fmt.Errorf("backup stored, retention failed: %w", err)
	}
	return nil
}

func runRestorePanelDB(args []string) error {
	fs := flag.NewFlagSet("restore-panel-db", flag.ContinueOnError)
	snapshot := fs.String("snapshot", "", "restic snapshot id to restore (use 'latest' for the most recent)")
	yes := fs.Bool("yes", false, "skip the interactive confirmation prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("restore-panel-db takes no positional arguments")
	}
	snapshotID := strings.TrimSpace(*snapshot)
	if snapshotID == "" {
		return fmt.Errorf("--snapshot <id> is required (run list-panel-db-backups to choose one)")
	}

	if !*yes {
		fmt.Fprintln(os.Stderr, "About to DROP and reload every object in the panel database from snapshot "+snapshotID+".")
		fmt.Fprintln(os.Stderr, "The panel binary MUST be stopped right now. Continue? [y/N]")
		var resp string
		_, _ = fmt.Scanln(&resp)
		if resp != "y" && resp != "Y" {
			return fmt.Errorf("aborted")
		}
	}

	svc, err := newPanelBackupService()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	if err := svc.Restore(ctx, snapshotID); err != nil {
		return err
	}
	fmt.Printf("panel db restore complete from snapshot %s\n", snapshotID)
	return nil
}

func runVerifyPanelDB(args []string) error {
	fs := flag.NewFlagSet("verify-panel-db-backup", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("verify-panel-db-backup takes no positional arguments")
	}

	svc, err := newPanelBackupService()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()

	res, err := svc.Verify(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("panel db backup verified\n  snapshot : %s\n  dump     : %s\n  tables   : %d\n",
		res.SnapshotID, res.DumpName, res.Tables)
	return nil
}

func runListPanelDBBackups(args []string) error {
	fs := flag.NewFlagSet("list-panel-db-backups", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("list-panel-db-backups takes no positional arguments")
	}

	svc, err := newPanelBackupService()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	snaps, err := svc.ListSnapshots(ctx)
	if err != nil {
		return err
	}
	if len(snaps) == 0 {
		fmt.Println("no panel db snapshots in repository")
		return nil
	}
	fmt.Printf("%-12s  %s\n", "SNAPSHOT", "TIME")
	for _, s := range snaps {
		id := s.ShortID
		if id == "" {
			id = s.ID
		}
		fmt.Printf("%-12s  %s\n", id, s.Time)
	}
	return nil
}
