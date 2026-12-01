package panelbackup

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const snapshotsJSON = `[
  {"id":"aaa111","short_id":"aaa111","time":"2026-06-03T01:00:00Z","tags":["scope=panel-node","panel-db=paneldb"]},
  {"id":"tenant1","short_id":"tenant1","time":"2026-06-03T02:00:00Z","tags":["tenant=tenant-1"]},
  {"id":"bbb222","short_id":"bbb222","time":"2026-06-02T01:00:00Z","tags":["scope=panel-node","panel-db=paneldb"]}
]`

func TestListSnapshots_ParsesAndFiltersByPanelTag(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		assert.Equal(t, "snapshots", args[0])
		assert.Contains(t, strings.Join(args, " "), snapshotScopeTag)
		assert.Contains(t, strings.Join(args, " "), "--json")
		return CmdResult{Stdout: snapshotsJSON}, nil
	})

	svc := newTestService(t, f)
	snaps, err := svc.ListSnapshots(context.Background())
	require.NoError(t, err)
	require.Len(t, snaps, 2)
	assert.Equal(t, "aaa111", snaps[0].ShortID)
	assert.Equal(t, "2026-06-03T01:00:00Z", snaps[0].Time)
}

func TestListSnapshots_EmptyRepo(t *testing.T) {
	f := newFakeExec()
	f.on("restic", func(args []string) (CmdResult, error) {
		return CmdResult{Stdout: "[]"}, nil
	})
	svc := newTestService(t, f)
	snaps, err := svc.ListSnapshots(context.Background())
	require.NoError(t, err)
	assert.Empty(t, snaps)
}
