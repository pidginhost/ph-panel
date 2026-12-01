package panelbackup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const verifySnapshotsJSON = `[{"id":"abc123def0","short_id":"abc123de","time":"2026-06-01T10:00:00Z","tags":["scope=panel-node","panel-db=paneldb"]}]`

func argAfter(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// verifyExec wires a fakeExec that drives a successful verification:
// restic check/snapshots/restore all succeed, restore drops a dump into
// the target dir, and psql/pg_restore return success. Individual tests
// override handlers to inject failures.
func verifyExec(t *testing.T) *fakeExec {
	t.Helper()
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		switch args[0] {
		case "check":
			return CmdResult{}, nil
		case "snapshots":
			return CmdResult{Stdout: verifySnapshotsJSON}, nil
		case "restore":
			target, ok := argAfter(args, "--target")
			require.True(t, ok, "restore must pass --target")
			require.NoError(t, os.WriteFile(filepath.Join(target, "panel-db-paneldb.dump"), []byte("PGDMP"), 0o600))
			return CmdResult{}, nil
		default:
			return CmdResult{}, nil
		}
	})
	f.on("psql", func(args []string) (CmdResult, error) {
		// Sanity query returns a positive table count.
		if joined := strings.Join(args, " "); strings.Contains(joined, "information_schema.tables") {
			return CmdResult{Stdout: "7\n"}, nil
		}
		return CmdResult{}, nil
	})
	f.on("pg_restore", func(args []string) (CmdResult, error) {
		return CmdResult{}, nil
	})
	return f
}

func TestVerify_HappyPath(t *testing.T) {
	f := verifyExec(t)
	svc := newTestService(t, f)

	res, err := svc.Verify(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "abc123def0", res.SnapshotID)
	assert.Equal(t, "panel-db-paneldb.dump", res.DumpName)

	// restic repo integrity is checked.
	_, ok := f.call("restic", "check")
	assert.True(t, ok, "restic check must run")

	// pg_restore targets a throwaway DB, never the live panel DB, and
	// must not use --clean (the verify DB is fresh).
	pr, ok := f.call("pg_restore", "")
	require.True(t, ok, "pg_restore must run")
	dbname, ok := argValue(pr.args, "--dbname=")
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(dbname, "phpanel_verify_"), "verify must restore into a temp db, got %q", dbname)
	assert.NotEqual(t, "paneldb", dbname, "verify must never restore into the live panel db")
	assert.NotContains(t, strings.Join(pr.args, " "), "--clean")
	assert.Contains(t, pr.env, "PGPASSWORD=s3cr3t")
	assert.NotContains(t, strings.Join(pr.args, " "), "s3cr3t", "password must never reach argv")

	create, ok := f.call("psql", "CREATE DATABASE")
	require.True(t, ok, "temp verify database must be created")
	assert.Contains(t, create.args, "--dbname=postgres")
	assert.Contains(t, create.env, "PGPASSWORD=s3cr3t")
	assert.NotContains(t, strings.Join(create.args, " "), "s3cr3t", "password must never reach argv")

	count, ok := f.call("psql", "information_schema.tables")
	require.True(t, ok, "verify must sanity-check restored tables")
	countDB, ok := argValue(count.args, "--dbname=")
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(countDB, "phpanel_verify_"), "sanity query must use temp db, got %q", countDB)
	assert.NotEqual(t, "paneldb", countDB, "sanity query must never target the live panel db")
	assert.Contains(t, count.env, "PGPASSWORD=s3cr3t")
	assert.NotContains(t, strings.Join(count.args, " "), "s3cr3t", "password must never reach argv")

	drop, ok := f.call("psql", "DROP DATABASE")
	require.True(t, ok, "temp verify database must be dropped")
	assert.Contains(t, drop.args, "--dbname=postgres")
	assert.Contains(t, strings.Join(drop.args, " "), "WITH (FORCE)")
	assert.Contains(t, drop.env, "PGPASSWORD=s3cr3t")
	assert.NotContains(t, strings.Join(drop.args, " "), "s3cr3t", "password must never reach argv")
}

func TestVerify_ResticCheckFailureAborts(t *testing.T) {
	f := verifyExec(t)
	f.on("restic", func(args []string) (CmdResult, error) {
		if args[0] == "check" {
			return CmdResult{ExitCode: 1, Stderr: "repository contains errors"}, nil
		}
		return CmdResult{}, nil
	})
	svc := newTestService(t, f)

	_, err := svc.Verify(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "repository contains errors")
	_, ok := f.call("restic", "restore")
	assert.False(t, ok, "a failed integrity check must abort before restoring")
}

func TestVerify_DropsTempDBEvenOnRestoreFailure(t *testing.T) {
	f := verifyExec(t)
	f.on("pg_restore", func(args []string) (CmdResult, error) {
		return CmdResult{ExitCode: 1, Stderr: "could not restore"}, nil
	})
	svc := newTestService(t, f)

	_, err := svc.Verify(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "could not restore")
	_, ok := f.call("psql", "DROP DATABASE")
	assert.True(t, ok, "temp database must be dropped even when pg_restore fails")
}

func TestVerify_DropsTempDBWhenCreateReportsFailure(t *testing.T) {
	f := verifyExec(t)
	f.on("psql", func(args []string) (CmdResult, error) {
		if strings.Contains(strings.Join(args, " "), "CREATE DATABASE") {
			return CmdResult{ExitCode: 1, Stderr: "connection lost after create"}, nil
		}
		return CmdResult{}, nil
	})
	svc := newTestService(t, f)

	_, err := svc.Verify(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection lost after create")
	_, ok := f.call("psql", "DROP DATABASE")
	assert.True(t, ok, "temp database must be dropped after a failed create attempt")
}

func TestVerify_ReportsDropFailureWithRestoreFailure(t *testing.T) {
	f := verifyExec(t)
	f.on("pg_restore", func(args []string) (CmdResult, error) {
		return CmdResult{ExitCode: 1, Stderr: "could not restore"}, nil
	})
	f.on("psql", func(args []string) (CmdResult, error) {
		if strings.Contains(strings.Join(args, " "), "DROP DATABASE") {
			return CmdResult{ExitCode: 1, Stderr: "database is being accessed by other users"}, nil
		}
		return CmdResult{}, nil
	})
	svc := newTestService(t, f)

	res, err := svc.Verify(context.Background())
	require.Error(t, err)
	assert.Nil(t, res)
	assert.Contains(t, err.Error(), "could not restore")
	assert.Contains(t, err.Error(), "database is being accessed by other users")
}

func TestVerify_DropUsesLiveContextAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := verifyExec(t)
	f.on("pg_restore", func(args []string) (CmdResult, error) {
		cancel()
		return CmdResult{ExitCode: 1, Stderr: "cancelled restore"}, nil
	})
	svc := newTestService(t, f)

	_, err := svc.Verify(ctx)
	require.Error(t, err)

	drop, ok := f.call("psql", "DROP DATABASE")
	require.True(t, ok, "temp database must be dropped after cancellation")
	assert.NoError(t, drop.ctxErr, "drop must not inherit the cancelled restore context")
}

func TestVerify_FailsWhenNoSnapshots(t *testing.T) {
	f := verifyExec(t)
	f.on("restic", func(args []string) (CmdResult, error) {
		switch args[0] {
		case "check":
			return CmdResult{}, nil
		case "snapshots":
			return CmdResult{Stdout: "[]"}, nil
		default:
			return CmdResult{}, nil
		}
	})
	svc := newTestService(t, f)

	_, err := svc.Verify(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no panel-db snapshots")
}

func TestVerify_FailsWhenRestoredDumpIsEmpty(t *testing.T) {
	f := verifyExec(t)
	f.on("psql", func(args []string) (CmdResult, error) {
		if strings.Contains(strings.Join(args, " "), "information_schema.tables") {
			return CmdResult{Stdout: "0\n"}, nil
		}
		return CmdResult{}, nil
	})
	svc := newTestService(t, f)

	_, err := svc.Verify(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no tables")
	_, ok := f.call("psql", "DROP DATABASE")
	assert.True(t, ok, "temp database must be dropped when sanity checks fail")
}

func TestVerify_StagingRemoved(t *testing.T) {
	root := t.TempDir()
	f := verifyExec(t)
	cfg := Config{
		DatabaseURL:    "postgres://alice:s3cr3t@db.internal:5432/paneldb?sslmode=disable",
		ResticRepo:     "/srv/repo",
		ResticPassword: "pw",
		StageRoot:      root,
	}
	_, err := New(cfg, f, nil).Verify(context.Background())
	require.NoError(t, err)

	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, entries, "verify staging dir must be cleaned up")
}

func TestValidateVerifyDBName(t *testing.T) {
	require.NoError(t, validateVerifyDBName("phpanel_verify_0123abcd"))

	tests := []string{
		"",
		"phpanel_verify_",
		"panel_verify_0123abcd",
		"phpanel_verify_ABCDEF",
		"phpanel_verify_abc-def",
		"phpanel_verify_abc\"def",
		"phpanel_verify_" + strings.Repeat("a", 49),
	}
	for _, name := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, validateVerifyDBName(name))
		})
	}
}
