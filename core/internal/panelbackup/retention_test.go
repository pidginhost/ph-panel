package panelbackup

import (
	"context"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyRetention_ForgetsOnlyPanelSnapshots(t *testing.T) {
	f := newFakeExec()
	svc := newTestService(t, f)
	svc.cfg.KeepDaily = 14

	require.NoError(t, svc.ApplyRetention(context.Background()))
	host, err := os.Hostname()
	require.NoError(t, err)

	forget, ok := f.call("restic", "forget")
	require.True(t, ok, "restic forget must run")
	// The tag filter keeps tenant snapshots in a shared repository out of
	// the policy. Grouping by tags matters because every dump is staged
	// under a fresh temp dir: restic's default host,paths grouping would
	// put each snapshot in its own group and never forget any of them.
	assert.Equal(t, []string{
		"forget",
		"--host", host,
		"--tag", "scope=panel-node,panel-db=paneldb",
		"--group-by", "host,tags",
		"--keep-daily", "14",
		"--prune",
	}, forget.args)
	assert.Contains(t, forget.env, "RESTIC_PASSWORD=pw")
}

func TestApplyRetention_RejectsUnknownDatabaseScope(t *testing.T) {
	for _, dsn := range []string{"", "postgres://db.example.com", "postgres://db.example.com/panel,other"} {
		t.Run(dsn, func(t *testing.T) {
			f := newFakeExec()
			svc := newTestService(t, f)
			svc.cfg.KeepDaily = 14
			svc.cfg.DatabaseURL = dsn
			require.Error(t, svc.ApplyRetention(context.Background()))
			assert.Empty(t, f.history, "unknown scope must never delete snapshots")
		})
	}
}

func TestApplyRetention_NoopWhenKeepDailyUnset(t *testing.T) {
	f := newFakeExec()
	svc := newTestService(t, f)

	require.NoError(t, svc.ApplyRetention(context.Background()))
	assert.Empty(t, f.history, "no retention policy means restic is never called")
}

func TestApplyRetention_PropagatesResticFailure(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		return CmdResult{ExitCode: 1, Stderr: "repository is already locked exclusively"}, nil
	})
	svc := newTestService(t, f)
	svc.cfg.KeepDaily = 7

	err := svc.ApplyRetention(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already locked")
}
