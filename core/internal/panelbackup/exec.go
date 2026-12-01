package panelbackup

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

// CmdResult holds the captured output of an external command. A
// non-zero ExitCode is returned in the struct, not as a Go error; a Go
// error means the binary could not be launched at all.
type CmdResult struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// Executor runs external commands with an explicit environment. The
// env slice fully replaces the child environment so secrets (the
// restic passphrase, PGPASSWORD) are the only sensitive values the
// child sees and never appear on a shared command line.
//
// Core cannot import the agent's internal platform.Executor (Go's
// internal-package rule), so this is a deliberately minimal mirror of
// that contract.
type Executor interface {
	RunEnv(ctx context.Context, env []string, name string, args ...string) (CmdResult, error)
}

// RealExecutor runs commands via os/exec.
type RealExecutor struct{}

// RunEnv launches name with args and the given environment.
func (RealExecutor) RunEnv(ctx context.Context, env []string, name string, args ...string) (CmdResult, error) {
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G204 -- name is a fixed binary (pg_dump, pg_restore, restic); args are config-derived, never raw user input
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout //nolint:govet // strings.Builder implements io.Writer
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := CmdResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}
