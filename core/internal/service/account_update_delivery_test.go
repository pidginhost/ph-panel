package service

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

func accountUpdateDeliveryFixture(t *testing.T) (*sql.DB, uuid.UUID, *EventDispatcher, *AgentPushHooks) {
	t.Helper()
	db, accountID, _ := resourceEventFixture(t)
	plan := &models.Plan{Name: "delivery-" + uuid.NewString(), DiskSpaceMB: 1024}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	t.Cleanup(func() {
		_, err := db.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, accountID)
		require.NoError(t, err)
		_, err = db.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID)
		require.NoError(t, err)
	})
	_, err := db.Exec(`UPDATE accounts SET plan_id=$2 WHERE id=$1`, accountID, plan.ID)
	require.NoError(t, err)
	events := NewEventDispatcher()
	hooks := NewAgentPushHooks(nil, db, nil, nil)
	RegisterAgentPushHooks(events, hooks)
	return db, accountID, events, hooks
}

func TestQueuedAccountEditCannotUndoJobSuspension(t *testing.T) {
	for _, job := range []string{"restore", "node migration", "database migration"} {
		t.Run(job, func(t *testing.T) {
			db, accountID, events, hooks := accountUpdateDeliveryFixture(t)
			pusher := &statusPushRecorder{}
			hooks.pusher = pusher
			var deliveries []func()
			hooks.WithSpawn(func(deliver func()) { deliveries = append(deliveries, deliver) })
			svc := NewAccountService(db, nil, events)
			account, err := svc.EditAccount(t.Context(), accountID, func(accounts *repo.AccountRepo, account *models.Account) error {
				_, err := accounts.UpdateRuntimeForAccounts(t.Context(), []uuid.UUID{account.ID}, "php", "8.4")
				return err
			})
			require.NoError(t, err)
			require.Equal(t, models.StatusActive, account.Status)
			require.Len(t, deliveries, 1)

			staleBefore := time.Now().Add(-JobStaleAfter)
			switch job {
			case "restore":
				err = repo.NewBackupRestoreRepo(db).InsertRunning(t.Context(), &models.BackupRestore{TenantID: accountID}, staleBefore)
			case "node migration":
				err = repo.NewAccountMigrationRepo(db).InsertRunning(t.Context(), &models.AccountMigration{
					AccountID: accountID, SourceNodeID: *account.NodeID, DestNodeID: *account.NodeID,
				}, staleBefore)
			case "database migration":
				clusterID := uuid.New()
				_, err = db.Exec(`INSERT INTO db_clusters (id, name, engine, endpoint_host)
					VALUES ($1, $2, 'postgresql', 'db.example.test')`, clusterID, clusterID.String())
				require.NoError(t, err)
				t.Cleanup(func() {
					_, err := db.Exec(`DELETE FROM db_clusters WHERE id=$1`, clusterID)
					require.NoError(t, err)
				})
				err = repo.NewDbClusterMigrationRepo(db).InsertRunning(t.Context(), &models.DbClusterMigration{
					AccountID: accountID, TargetClusterID: clusterID, SourceNodeID: account.NodeID,
				}, staleBefore)
			}
			require.NoError(t, err)
			pushCtx, pushed := SynchronousAgentPushes(t.Context())
			require.NoError(t, svc.suspendForJob(pushCtx, accountID))
			require.NoError(t, pushed())
			require.Len(t, pusher.requests, 1)
			require.Equal(t, models.StatusSuspended, pusher.requests[0].GetTenant().Status)
			require.ErrorIs(t, svc.ActivateAccount(t.Context(), accountID), ErrAccountBusy)

			// The edit committed before the job claim, but reaches the agent last.
			deliveries[0]()
			require.Len(t, pusher.requests, 2)
			tenant := pusher.requests[1].GetTenant()
			require.NotNil(t, tenant)
			require.Equal(t, models.StatusSuspended, tenant.Status)
			require.Equal(t, "8.4", tenant.GetRuntime().GetVersion())
		})
	}
}

type accountUpdateLockPusher struct {
	t         *testing.T
	db        *sql.DB
	accountID uuid.UUID
	calls     int
}

func (p *accountUpdateLockPusher) PushWithRetry(ctx context.Context, _ uuid.UUID, _ *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
	p.calls++
	tx, err := p.db.BeginTx(ctx, nil)
	require.NoError(p.t, err)
	defer func() { require.NoError(p.t, tx.Rollback()) }()
	_, err = tx.ExecContext(ctx, `SELECT id FROM accounts WHERE id=$1 FOR UPDATE NOWAIT`, p.accountID)
	var pgErr *pq.Error
	require.ErrorAs(p.t, err, &pgErr, "a job claim must wait until the agent update finishes")
	require.Equal(p.t, "55P03", string(pgErr.Code))
	return &agentv1.ChangeResult{Success: true}, nil
}

func TestAccountEditDeliveryHoldsAccountLock(t *testing.T) {
	db, accountID, events, hooks := accountUpdateDeliveryFixture(t)
	pusher := &accountUpdateLockPusher{t: t, db: db, accountID: accountID}
	hooks.pusher = pusher
	ctx, pushed := SynchronousAgentPushes(t.Context())
	_, err := NewAccountService(db, nil, events).EditAccount(ctx, accountID, func(accounts *repo.AccountRepo, account *models.Account) error {
		return accounts.UpdatePHPIniOverrides(ctx, account.ID, map[string]string{"memory_limit": "256M"})
	})
	require.NoError(t, err)
	require.NoError(t, pushed())
	require.Equal(t, 1, pusher.calls)
}
