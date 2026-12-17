package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// The panel takes over what the node serves once the files are back and
// before visitors are.
func TestTenantRestoreReadsStaticSitesBeforeTheResume(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, failure := range []error{nil, errors.New("node restarting")} {
		f := newRestoreFixture(t, &backupProvisioning{}, nil)
		asked := 0
		f.svc.WithStaticSites(func(_ context.Context, accountID uuid.UUID) error {
			asked++
			assert.Equal(t, f.accountID, accountID)
			assert.Equal(t, 1, f.agent.restoreCalls)
			account, _ := f.statuses(t)
			assert.Equal(t, models.StatusSuspended, account)
			return failure
		})
		req := selfRestore(f.catalogID)
		job, err := f.svc.Start(t.Context(), req)
		require.NoError(t, err)
		done, err := f.svc.Run(t.Context(), job, req)
		require.NoError(t, err)
		assert.Equal(t, models.BackupRestoreStatusSuccess, done.Status)
		assert.False(t, done.LeftSuspended)
		assert.Equal(t, 1, asked)
	}
}

func TestTenantRestoreThatFailedAsksNothingAboutStaticSites(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{restoreResult: &agentv1.RestoreTenantResult{
		Success: false, FailedStep: "restic_restore", Message: "repository locked"}}, nil)
	f.svc.WithStaticSites(func(context.Context, uuid.UUID) error {
		t.Error("nothing was restored")
		return nil
	})
	req := selfRestore(f.catalogID)
	job, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	_, err = f.svc.Run(t.Context(), job, req)
	require.Error(t, err)
}
