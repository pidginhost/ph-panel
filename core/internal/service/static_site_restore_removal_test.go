package service_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// queuedFolder has accountID wait for the folder of a removed domain to be
// deleted, and returns what tells whether it still does.
func queuedFolder(t *testing.T, db *sql.DB, accountID uuid.UUID) func() bool {
	t.Helper()
	d := &models.Domain{AccountID: accountID, Name: "gone-" + uuid.NewString()[:8] + ".static.test",
		Type: models.DomainTypeAddon, Status: models.DomainStatusActive, DocumentRoot: "public_html/gone"}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), d))
	require.NoError(t, repo.NewDomainRepo(db).Delete(t.Context(), d.ID))
	require.NoError(t, repo.NewStaticSiteRemovalRepo(db).Add(t.Context(), d.ID, time.Hour))
	return func() bool {
		var n int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM static_site_removals WHERE domain_id=$1`, d.ID).Scan(&n))
		return n == 1
	}
}

// What a restore brings back must not be deleted for a removal that was
// asked for before it.
func TestTenantRestoreEndsTheRemovalOfFolders(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	events := service.NewEventDispatcher()
	f := newRestoreFixture(t, &backupProvisioning{}, events)
	queued := queuedFolder(t, f.db, f.accountID)
	events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) {
		if e.Account.Status == models.StatusSuspended {
			assert.True(t, queued(), "the account is suspended first, so no removal is at work")
		}
	})
	req := selfRestore(f.catalogID)
	job, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	require.True(t, queued())
	_, err = f.svc.Run(t.Context(), job, req)
	require.NoError(t, err)
	assert.False(t, queued())
}

func TestRestoreOfPathsEndsTheRemovalOfFolders(t *testing.T) {
	for _, tc := range []struct {
		mode    agentv1.RestoreMode
		failure error
		asked   int
	}{
		{agentv1.RestoreMode_RESTORE_MODE_OVERWRITE, nil, 1},
		{agentv1.RestoreMode_RESTORE_MODE_OVERWRITE, errors.New("database away"), 1},
		{agentv1.RestoreMode_RESTORE_MODE_STAGING, nil, 0},
	} {
		agent := newFakeRestoreAgent()
		accountID, nodeID := uuid.New(), uuid.New()
		asked := 0
		svc := service.NewRestoreService(service.RestoreServiceConfig{
			Accounts: &stubAccountLookup{
				account: &models.Account{ID: accountID, NodeID: &nodeID, Status: models.StatusActive},
				node:    &models.Node{ID: nodeID}, user: &models.User{Username: "alice"},
			},
			Restore: agent.restore, Apply: agent.apply,
			KeepFolders: func(_ context.Context, id uuid.UUID) error {
				asked++
				assert.Equal(t, accountID, id)
				assert.EqualValues(t, 1, agent.applyCalls.Load(), "after the suspension")
				assert.Zero(t, agent.restoreCalls.Load(), "before the files are written")
				return tc.failure
			},
		})
		_, err := svc.Restore(t.Context(), accountID, service.RestorePathsRequest{
			SnapshotID: "snap-1", Paths: []string{"/home/u/sites/a.example/releases/x"},
			RestoreKind: agentv1.RestoreKind_RESTORE_KIND_SITE_FILES, Mode: tc.mode,
		})
		assert.Equal(t, tc.asked, asked)
		if tc.failure != nil {
			require.ErrorIs(t, err, tc.failure)
			assert.Zero(t, agent.restoreCalls.Load())
			continue
		}
		require.NoError(t, err)
		assert.EqualValues(t, 1, agent.restoreCalls.Load())
	}
}

func TestRestoreServiceFromPusherEndsTheRemovalOfFolders(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	suspendFixtureAccount(t, f.db, f.accountID)
	queued := queuedFolder(t, f.db, f.accountID)
	svc := service.NewRestoreServiceFromPusher(f.db, quietLogger(), nil, nil, nil)
	_, err := svc.Restore(t.Context(), f.accountID, service.RestorePathsRequest{
		SnapshotID: "snap-1", Paths: []string{"/home/u/x"},
		RestoreKind: agentv1.RestoreKind_RESTORE_KIND_SITE_FILES, Mode: agentv1.RestoreMode_RESTORE_MODE_OVERWRITE,
	})
	require.Error(t, err, "the fixture's node has no address")
	assert.False(t, queued())
}
