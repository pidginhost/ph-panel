package panelbackup

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeExec records RunEnv invocations and dispatches to per-command
// handlers so a test can both assert on what was run and simulate the
// side effects (pg_dump writing a file, restic emitting JSON).
type fakeExec struct {
	history  []execCall
	handlers map[string]func(args []string) (CmdResult, error)
}

type execCall struct {
	ctxErr error
	env    []string
	name   string
	args   []string
}

func newFakeExec() *fakeExec {
	return &fakeExec{handlers: map[string]func([]string) (CmdResult, error){}}
}

func (f *fakeExec) on(name string, fn func(args []string) (CmdResult, error)) {
	f.handlers[name] = fn
}

func (f *fakeExec) RunEnv(ctx context.Context, env []string, name string, args ...string) (CmdResult, error) {
	f.history = append(f.history, execCall{ctxErr: ctx.Err(), env: env, name: name, args: args})
	if fn, ok := f.handlers[name]; ok {
		return fn(args)
	}
	return CmdResult{}, nil
}

func (f *fakeExec) call(name string, argContains string) (execCall, bool) {
	for _, c := range f.history {
		if c.name != name {
			continue
		}
		if argContains == "" || strings.Contains(strings.Join(c.args, " "), argContains) {
			return c, true
		}
	}
	return execCall{}, false
}

func argValue(args []string, prefix string) (string, bool) {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix), true
		}
	}
	return "", false
}

const summaryJSON = `{"message_type":"status"}
{"message_type":"summary","snapshot_id":"abc123def","total_bytes_processed":4096}`

func newTestService(t *testing.T, exec Executor) *Service {
	t.Helper()
	cfg := Config{
		DatabaseURL:    "postgres://alice:s3cr3t@db.internal:5432/paneldb?sslmode=disable",
		ResticRepo:     "/srv/repo",
		ResticPassword: "pw",
		StageRoot:      t.TempDir(),
	}
	return New(cfg, exec, nil)
}

func TestBackup_DumpsThenResticAndReturnsSummary(t *testing.T) {
	f := newFakeExec()
	// restic repo already initialised.
	f.on("restic", func(args []string) (CmdResult, error) {
		if args[0] == "cat" {
			return CmdResult{Stdout: `{"version":2}`}, nil
		}
		if args[0] == "backup" {
			return CmdResult{Stdout: summaryJSON}, nil
		}
		return CmdResult{}, nil
	})
	// pg_dump writes the dump file the service later hashes + hands to restic.
	f.on("pg_dump", func(args []string) (CmdResult, error) {
		path, ok := argValue(args, "--file=")
		require.True(t, ok, "pg_dump must receive --file=")
		require.NoError(t, os.WriteFile(path, []byte("PGDMP-fake-bytes"), 0o600))
		return CmdResult{}, nil
	})

	svc := newTestService(t, f)
	res, err := svc.Backup(context.Background())
	require.NoError(t, err)

	assert.Equal(t, "abc123def", res.SnapshotID)
	assert.Equal(t, int64(4096), res.Bytes)
	assert.NotEmpty(t, res.SHA256)

	dump, ok := f.call("pg_dump", "")
	require.True(t, ok, "pg_dump must run")
	assert.Contains(t, dump.env, "PGPASSWORD=s3cr3t")
	assert.NotContains(t, strings.Join(dump.args, " "), "s3cr3t", "password must never reach argv")

	backup, ok := f.call("restic", "backup")
	require.True(t, ok, "restic backup must run")
	assert.Contains(t, backup.args, "--tag")
	assert.Contains(t, strings.Join(backup.args, " "), "panel-db=paneldb")
	assert.Contains(t, backup.env, "RESTIC_PASSWORD=pw")
}

func TestBackup_InitsRepoWhenAbsent(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		switch args[0] {
		case "cat":
			return CmdResult{ExitCode: 1, Stderr: "repository does not exist"}, nil
		case "backup":
			return CmdResult{Stdout: summaryJSON}, nil
		default:
			return CmdResult{}, nil
		}
	})
	f.on("pg_dump", func(args []string) (CmdResult, error) {
		path, _ := argValue(args, "--file=")
		require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
		return CmdResult{}, nil
	})

	svc := newTestService(t, f)
	_, err := svc.Backup(context.Background())
	require.NoError(t, err)

	_, ok := f.call("restic", "init")
	assert.True(t, ok, "restic init must run when cat config fails")
}

func TestBackup_StagingDirRemovedAfterRun(t *testing.T) {
	root := t.TempDir()
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		if args[0] == "cat" {
			return CmdResult{Stdout: `{"version":2}`}, nil
		}
		return CmdResult{Stdout: summaryJSON}, nil
	})
	f.on("pg_dump", func(args []string) (CmdResult, error) {
		path, _ := argValue(args, "--file=")
		return CmdResult{}, os.WriteFile(path, []byte("x"), 0o600)
	})

	cfg := Config{
		DatabaseURL:    "postgres://u:p@h/paneldb",
		ResticRepo:     "/srv/repo",
		ResticPassword: "pw",
		StageRoot:      root,
	}
	_, err := New(cfg, f, nil).Backup(context.Background())
	require.NoError(t, err)

	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, entries, "staging dir must be cleaned up so dumps don't linger")
}

func TestBackup_PropagatesDumpFailure(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		return CmdResult{Stdout: `{"version":2}`}, nil
	})
	f.on("pg_dump", func(args []string) (CmdResult, error) {
		return CmdResult{ExitCode: 1, Stderr: "connection refused"}, nil
	})
	svc := newTestService(t, f)
	_, err := svc.Backup(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection refused")
}
