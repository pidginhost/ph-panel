package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestResellerActivationWaitsForJobClaim(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, job := range []string{"restore", "account migration", "database migration"} {
		t.Run(job, func(t *testing.T) {
			db := openPusherTestDB(t)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			nodeID := seedNode(t, db)
			cluster := newClusterRow(t, db, repo.NewDbClusterRepo(db), models.DbClusterEnginePostgreSQL)
			accountID := seedBandwidthAccountOnNode(t, db, nodeID, 1000, nil)
			require.NoError(t, service.NewAccountService(db, nil, nil).SuspendAccountAsReseller(t.Context(), accountID))
			worker := openPusherTestDB(t)
			t.Cleanup(func() { require.NoError(t, worker.Close()) })
			worker.SetMaxOpenConns(1)
			var workerPID int
			require.NoError(t, worker.QueryRow(`SELECT pg_backend_pid()`).Scan(&workerPID))
			events := service.NewEventDispatcher()
			emitted := make(chan service.Event, 1)
			events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) { emitted <- e })
			svc := service.NewAccountService(worker, nil, events)
			tx, err := db.BeginTx(t.Context(), nil)
			require.NoError(t, err)
			defer tx.Rollback() //nolint:errcheck
			var blocker int
			require.NoError(t, tx.QueryRow(`SELECT pg_backend_pid() FROM accounts WHERE id=$1 FOR UPDATE`, accountID).Scan(&blocker))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- svc.ActivateAccountAsReseller(ctx, accountID) }()
			require.Eventually(t, func() bool {
				var blocked bool
				err := db.QueryRow(`SELECT $1 = ANY(pg_blocking_pids($2))`, blocker, workerPID).Scan(&blocked)
				return err == nil && blocked
			}, 5*time.Second, 10*time.Millisecond)
			// Job claims hold this lock before inserting their running row.
			// Activation must see the row even when its first statement waited.
			switch job {
			case "restore":
				_, err = tx.Exec(`INSERT INTO backup_restores (tenant_id) VALUES ($1)`, accountID)
			case "account migration":
				_, err = tx.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id)
					VALUES ($1, $2, $2)`, accountID, nodeID)
			case "database migration":
				_, err = tx.Exec(`INSERT INTO db_cluster_migrations (account_id, target_cluster_id) VALUES ($1, $2)`, accountID, cluster.ID)
			}
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			require.ErrorIs(t, <-done, service.ErrAccountBusy)
			account, userStatus := bandwidthTenantState(t, db, accountID)
			require.Equal(t, models.StatusSuspended, account.Status)
			require.Equal(t, models.SuspensionReasonReseller, account.SuspensionReason)
			require.Equal(t, models.StatusSuspended, userStatus)
			require.Empty(t, emitted)
			switch job {
			case "restore":
				_, err = db.Exec(`UPDATE backup_restores SET status='success', finished_at=NOW() WHERE tenant_id=$1`, accountID)
			case "account migration":
				_, err = db.Exec(`UPDATE account_migrations SET status='success', finished_at=NOW() WHERE account_id=$1`, accountID)
			case "database migration":
				_, err = db.Exec(`UPDATE db_cluster_migrations SET status='success', finished_at=NOW() WHERE account_id=$1`, accountID)
			}
			require.NoError(t, err)
			require.NoError(t, svc.ActivateAccountAsReseller(t.Context(), accountID))
			account, userStatus = bandwidthTenantState(t, db, accountID)
			require.Equal(t, models.StatusActive, account.Status)
			require.Empty(t, account.SuspensionReason)
			require.Equal(t, models.StatusActive, userStatus)
			require.Len(t, emitted, 1)
		})
	}
}
