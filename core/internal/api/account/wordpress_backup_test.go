package account_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/account"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Cleanup holds the repository exclusively. Even before it releases the
// lock, both panels must be able to return the same committed backup id.
func TestUpdateWordPressWhileRepositoryBusy(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := setupWPFixture(t)
	f.enableBackups(t)
	f.installWP(t, "")
	var runs atomic.Int32
	f.node.wpMu.Lock()
	f.node.onBackup = func() error { runs.Add(1); return nil }
	f.node.wpMu.Unlock()
	jobs := service.NewBackgroundJobs(nil)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require.NoError(t, jobs.Shutdown(ctx))
	})
	other := accountRouterWithInstallDialerOpts(t, f.db, f.dialer, func(h *account.Handler) {
		h.WithBackups(repo.NewBackupRepo(f.db), f.handler.BackupServiceForTest()).WithJobs(jobs)
	})
	nodeID := accountNodeID(t, f.db, f.accountID)
	release, err := repo.LockBackupRepository(t.Context(), f.db, nodeID, true)
	require.NoError(t, err)
	defer func() {
		if release != nil {
			release()
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	const requests = 12
	results := make(chan *httptest.ResponseRecorder, requests)
	for i := range requests {
		router := http.Handler(f.router)
		if i%2 == 0 {
			router = other
		}
		go func() {
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, f.wpPath()+"/update", strings.NewReader(`{"background":true}`))
			req.Header.Set("Authorization", "Bearer "+f.token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			results <- rec
		}()
	}
	var id uuid.UUID
	for range requests {
		rec := <-results
		require.Equal(t, http.StatusAccepted, rec.Code)
		var data struct {
			BackupID uuid.UUID `json:"backup_id"`
		}
		decodeData(t, rec.Body.Bytes(), &data)
		require.NotEqual(t, uuid.Nil, data.BackupID)
		if id == uuid.Nil {
			id = data.BackupID
		}
		require.Equal(t, id, data.BackupID)
	}
	cancel()
	require.Eventually(t, func() bool { return f.db.Stats().InUse == 2 }, time.Second, 10*time.Millisecond)
	require.Zero(t, runs.Load())
	release()
	release = nil
	require.Eventually(t, func() bool {
		b, err := repo.NewBackupRepo(f.db).FindByID(t.Context(), id)
		return err == nil && b.Status == models.BackupStatusSuccess
	}, 5*time.Second, 10*time.Millisecond)
	require.EqualValues(t, 1, runs.Load())
}

func TestUpdateWordPressChunkedRequest(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := setupWPFixture(t)
	f.enableBackups(t)
	f.installWP(t, "")
	body, err := json.Marshal(map[string]string{"backup_id": uuid.NewString()})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, f.wpPath()+"/update", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.ContentLength = -1
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusNotFound, rec.Code)
	requireErrorCode(t, rec.Body.Bytes(), "backup_not_found")
	require.Empty(t, f.node.updates)
}

func TestUpdateWordPressZeroBackupID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := setupWPFixture(t)
	f.enableBackups(t)
	f.installWP(t, "")
	rec := doJSON(t, f.router, f.token, http.MethodPost, f.wpPath()+"/update", `{"backup_id":"00000000-0000-0000-0000-000000000000"}`)
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Empty(t, f.node.updates)
}

func TestUpdateWordPressShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := setupWPFixture(t)
	f.enableBackups(t)
	jobs := service.NewBackgroundJobs(nil)
	f.handler.WithJobs(jobs)
	release, err := repo.LockBackupRepository(t.Context(), f.db, accountNodeID(t, f.db, f.accountID), true)
	require.NoError(t, err)
	defer release()
	id, err := f.handler.StartBackupForTest(t.Context(), f.accountID)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, jobs.Shutdown(ctx))
	row, err := repo.NewBackupRepo(f.db).FindByID(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, models.BackupStatusFailed, row.Status)
	for range 6 {
		_, err := f.handler.StartBackupForTest(t.Context(), uuid.New())
		require.ErrorIs(t, err, service.ErrJobsShuttingDown)
	}
}

func TestUpdateWordPressCancelledDuringStart(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	f := setupWPFixture(t)
	f.enableBackups(t)
	tx, err := f.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck // Release the lock on early test failure. The normal path checks Rollback below.
	_, err = tx.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "tenant_backup:"+f.accountID.String())
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := f.handler.StartBackupForTest(ctx, f.accountID)
		done <- err
	}()
	require.Eventually(t, func() bool {
		var blocked bool
		err := tx.QueryRowContext(t.Context(), `SELECT EXISTS (
			SELECT FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	require.Eventually(t, func() bool { return f.db.Stats().InUse == 1 }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Rollback())
	rows, err := repo.NewBackupRepo(f.db).ListByTenant(t.Context(), f.accountID, 1)
	require.NoError(t, err)
	require.Empty(t, rows)
}
