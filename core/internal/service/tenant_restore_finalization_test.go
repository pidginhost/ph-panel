package service_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestTenantRestoreService_RefusesReleasedClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	req := selfRestore(f.catalogID)
	restore, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	r := repo.NewBackupRestoreRepo(f.db)
	require.NoError(t, r.Finish(t.Context(), restore.ID, models.BackupRestoreStatusFailed, restore.Phase, repo.StaleJobError, false))
	done, err := f.svc.Run(t.Context(), restore, req)
	require.ErrorIs(t, err, repo.ErrJobNotRunning)
	assert.Equal(t, repo.StaleJobError, done.Error)
	assert.Zero(t, f.agent.restoreCalls)
	account, user := f.statuses(t)
	assert.Equal(t, models.StatusActive, account)
	assert.Equal(t, models.StatusActive, user)
}

func TestTenantRestoreService_LostClaimDoesNotResumeTenant(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	events := service.NewEventDispatcher()
	f := newRestoreFixture(t, &backupProvisioning{}, events)
	req := selfRestore(f.catalogID)
	restore, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	events.On(service.EventTenantStatusChanged, func(ctx context.Context, e service.Event) {
		if e.Account.Status != models.StatusSuspended {
			return
		}
		require.NoError(t, repo.NewBackupRestoreRepo(f.db).Finish(ctx, restore.ID,
			models.BackupRestoreStatusFailed, models.BackupRestorePhaseSuspending, repo.StaleJobError, true))
	})
	done, err := f.svc.Run(t.Context(), restore, req)
	require.ErrorIs(t, err, repo.ErrJobNotRunning)
	assert.Equal(t, repo.StaleJobError, done.Error)
	assert.True(t, done.LeftSuspended)
	assert.Zero(t, f.agent.restoreCalls)
	account, user := f.statuses(t)
	assert.Equal(t, models.StatusSuspended, account)
	assert.Equal(t, models.StatusSuspended, user)
}

// A trigger scoped to one restore injects a real write failure without
// preventing reads or changing the semantics of the repository under test.
func rejectRestoreWrite(t *testing.T, f restoreFixture, id uuid.UUID, condition string) {
	t.Helper()
	name := "restore_failure_" + id.String()[:8]
	_, err := f.db.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.id = '%s' AND (%s) THEN RAISE EXCEPTION 'injected restore write failure'; END IF;
 RETURN NEW; END $$;
 CREATE TRIGGER %s BEFORE UPDATE ON backup_restores FOR EACH ROW EXECUTE FUNCTION %s()`,
		name, id, condition, name, name))
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := f.db.Exec(fmt.Sprintf(`DROP TRIGGER %s ON backup_restores; DROP FUNCTION %s()`, name, name))
		require.NoError(t, err)
	})
}

func TestTenantRestoreService_ResumeRequiresRecordedPhase(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	req := selfRestore(f.catalogID)
	restore, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	rejectRestoreWrite(t, f, restore.ID, "NEW.phase = 'resuming' AND NEW.status = 'running'")
	done, err := f.svc.Run(t.Context(), restore, req)
	require.ErrorContains(t, err, "injected restore write failure")
	assert.Equal(t, models.BackupRestoreStatusFailed, done.Status)
	assert.True(t, done.LeftSuspended)
	account, user := f.statuses(t)
	assert.Equal(t, models.StatusSuspended, account)
	assert.Equal(t, models.StatusSuspended, user)
}

func TestTenantRestoreService_ReturnsOutcomeWriteFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	req := selfRestore(f.catalogID)
	restore, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	rejectRestoreWrite(t, f, restore.ID, "NEW.status = 'success'")
	done, err := f.svc.Run(t.Context(), restore, req)
	require.ErrorContains(t, err, "injected restore write failure")
	assert.Equal(t, models.BackupRestoreStatusRunning, done.Status, "return the persisted outcome")
	assert.Nil(t, done.FinishedAt)
}

func TestTenantRestoreService_ResumeRefreshesClaimAfterCancellation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	events := service.NewEventDispatcher()
	f := newRestoreFixture(t, &backupProvisioning{}, events)
	req := selfRestore(f.catalogID)
	restore, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) {
		if e.Account.Status == models.StatusSuspended {
			_, err := f.db.Exec(`UPDATE backup_restores SET heartbeat_at = NOW() - interval '4 minutes' WHERE id = $1`, restore.ID)
			require.NoError(t, err)
			cancel()
		} else {
			var heartbeat time.Time
			require.NoError(t, f.db.QueryRow(`SELECT heartbeat_at FROM backup_restores WHERE id = $1`, restore.ID).Scan(&heartbeat))
			assert.WithinDuration(t, time.Now(), heartbeat, 10*time.Second, "compensation must refresh its claim")
		}
	})
	done, err := f.svc.Run(ctx, restore, req)
	require.Error(t, err)
	assert.False(t, done.LeftSuspended)
	account, user := f.statuses(t)
	assert.Equal(t, models.StatusActive, account)
	assert.Equal(t, models.StatusActive, user)
}

func TestTenantRestoreService_RetryRecordsStaleSuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := newRestoreFixture(t, &backupProvisioning{}, nil)
	req := selfRestore(f.catalogID)
	first, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	suspendFixtureAccount(t, f.db, f.accountID)
	_, err = f.db.Exec(`UPDATE backup_restores SET heartbeat_at = NOW() - interval '1 hour' WHERE id = $1`, first.ID)
	require.NoError(t, err)
	second, err := f.svc.Start(t.Context(), req)
	require.NoError(t, err)
	assert.NotEqual(t, first.ID, second.ID)
	done, err := repo.NewBackupRestoreRepo(f.db).FindByID(t.Context(), first.ID)
	require.NoError(t, err)
	assert.Equal(t, models.BackupRestoreStatusFailed, done.Status)
	assert.True(t, done.LeftSuspended, "a retry must record the same suspension as the stale sweep")
}
