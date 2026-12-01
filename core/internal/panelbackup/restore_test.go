package panelbackup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func panelSnapshotJSON(id string) string {
	return fmt.Sprintf(`[{"id":%q,"short_id":%q,"time":"2026-06-03T01:00:00Z","tags":["%s"]}]`, id, id, snapshotScopeTag)
}

func restoreTarget(args []string) string {
	if target, ok := argValue(args, "--target="); ok {
		return target
	}
	for i, a := range args {
		if a == "--target" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func TestRestore_RestoresThenPgRestoresIntoPanelDB(t *testing.T) {
	f := newFakeExec()
	// restic restore reconstructs the dump under --target.
	f.on("restic", func(args []string) (CmdResult, error) {
		if args[0] == "snapshots" {
			return CmdResult{Stdout: panelSnapshotJSON("abc123def")}, nil
		}
		if args[0] == "restore" {
			target := restoreTarget(args)
			dst := filepath.Join(target, "var", "lib", "phpanel", "panel-db-paneldb.dump")
			require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
			require.NoError(t, os.WriteFile(dst, []byte("PGDMP"), 0o600))
		}
		return CmdResult{}, nil
	})
	pgRestored := false
	f.on("pg_restore", func(args []string) (CmdResult, error) {
		pgRestored = true
		return CmdResult{}, nil
	})

	svc := newTestService(t, f)
	require.NoError(t, svc.Restore(context.Background(), "abc123def"))

	assert.True(t, pgRestored, "pg_restore must run")
	restore, ok := f.call("restic", "restore")
	require.True(t, ok)
	assert.Contains(t, strings.Join(restore.args, " "), "abc123def")

	pr, ok := f.call("pg_restore", "")
	require.True(t, ok)
	assert.Contains(t, pr.env, "PGPASSWORD=s3cr3t")
	assert.Contains(t, strings.Join(pr.args, " "), "--clean")
	assert.Contains(t, strings.Join(pr.args, " "), "--if-exists")
	assert.Contains(t, strings.Join(pr.args, " "), "paneldb")
	assert.NotContains(t, strings.Join(pr.args, " "), "s3cr3t", "password must never reach argv")
}

func TestRestore_RejectsEmptySnapshot(t *testing.T) {
	svc := newTestService(t, newFakeExec())
	assert.Error(t, svc.Restore(context.Background(), ""))
}

func TestRestore_RejectsFlagLikeSnapshotBeforeRestic(t *testing.T) {
	f := newFakeExec()
	svc := newTestService(t, f)

	err := svc.Restore(context.Background(), "--target")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "hex restic snapshot id")
	assert.Empty(t, f.history, "invalid snapshot ids must not reach restic")
}

func TestRestore_RejectsSnapshotOutsidePanelScope(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		if args[0] == "snapshots" {
			return CmdResult{Stdout: "[]"}, nil
		}
		return CmdResult{}, nil
	})
	svc := newTestService(t, f)

	err := svc.Restore(context.Background(), "abc123def")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a panel-db backup")
	_, restored := f.call("restic", "restore")
	assert.False(t, restored, "non-panel snapshots must not be restored")
}

func TestRestore_LatestResolvesWithinPanelSnapshots(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		switch args[0] {
		case "snapshots":
			return CmdResult{Stdout: `[
  {"id":"aaa11111","short_id":"aaa11111","time":"2026-06-02T01:00:00Z","tags":["scope=panel-node"]},
  {"id":"bbb22222","short_id":"bbb22222","time":"2026-06-03T01:00:00Z","tags":["scope=panel-node"]}
]`}, nil
		case "restore":
			target := restoreTarget(args)
			require.NoError(t, os.WriteFile(filepath.Join(target, "panel-db-paneldb.dump"), []byte("PGDMP"), 0o600))
		}
		return CmdResult{}, nil
	})
	f.on("pg_restore", func(args []string) (CmdResult, error) {
		return CmdResult{}, nil
	})
	svc := newTestService(t, f)

	require.NoError(t, svc.Restore(context.Background(), "latest"))

	restore, ok := f.call("restic", "restore")
	require.True(t, ok)
	joined := strings.Join(restore.args, " ")
	assert.Contains(t, joined, "bbb22222")
	assert.NotContains(t, joined, "latest", "latest must be resolved inside the panel snapshot scope")
}

func TestRestore_ErrorsWhenNoDumpInSnapshot(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		if args[0] == "snapshots" {
			return CmdResult{Stdout: panelSnapshotJSON("abc123def")}, nil
		}
		return CmdResult{}, nil // restore produces no dump file
	})
	svc := newTestService(t, f)
	err := svc.Restore(context.Background(), "abc123def")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no panel-db dump")
}

func TestRestore_PropagatesPgRestoreFailure(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		if args[0] == "snapshots" {
			return CmdResult{Stdout: panelSnapshotJSON("abc123def")}, nil
		}
		if args[0] == "restore" {
			target := restoreTarget(args)
			dst := filepath.Join(target, "panel-db-paneldb.dump")
			require.NoError(t, os.WriteFile(dst, []byte("PGDMP"), 0o600))
		}
		return CmdResult{}, nil
	})
	f.on("pg_restore", func(args []string) (CmdResult, error) {
		return CmdResult{ExitCode: 1, Stderr: "role does not exist"}, nil
	})
	svc := newTestService(t, f)
	err := svc.Restore(context.Background(), "abc123def")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "role does not exist")
}

func TestRestore_StagingDirRemovedAfterRun(t *testing.T) {
	root := t.TempDir()
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		if args[0] == "snapshots" {
			return CmdResult{Stdout: panelSnapshotJSON("abcd1234")}, nil
		}
		if args[0] == "restore" {
			target := restoreTarget(args)
			require.NoError(t, os.WriteFile(filepath.Join(target, "panel-db-paneldb.dump"), []byte("x"), 0o600))
		}
		return CmdResult{}, nil
	})
	f.on("pg_restore", func(args []string) (CmdResult, error) { return CmdResult{}, nil })

	cfg := Config{
		DatabaseURL:    "postgres://u:p@h/paneldb",
		ResticRepo:     "/srv/repo",
		ResticPassword: "pw",
		StageRoot:      root,
	}
	require.NoError(t, New(cfg, f, nil).Restore(context.Background(), "abcd1234"))

	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, entries)
}
