package service_test

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// seedBandwidthAccount creates an active account, placed on no node,
// under a plan with the given bandwidth cap.
func seedBandwidthAccount(t *testing.T, db *sql.DB, planBandwidthMB int64, overrideBandwidthMB *int64) uuid.UUID {
	t.Helper()
	return seedBandwidthAccountOnNode(t, db, uuid.Nil, planBandwidthMB, overrideBandwidthMB)
}

// seedBandwidthAccountOnNode is seedBandwidthAccount with the account
// homed on nodeID; uuid.Nil leaves it unplaced.
func seedBandwidthAccountOnNode(t *testing.T, db *sql.DB, nodeID uuid.UUID, planBandwidthMB int64, overrideBandwidthMB *int64) uuid.UUID {
	t.Helper()

	ownerID := uuid.New()
	userID := uuid.New()
	accountID := uuid.New()

	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'owner', 'active')`,
		ownerID, "owner-"+uuid.NewString()[:8], "owner-"+uuid.NewString()[:8]+"@example.com")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "acct-"+uuid.NewString()[:8], "acct-"+uuid.NewString()[:8]+"@example.com")
	require.NoError(t, err)

	plan := &models.Plan{
		Name:        "Bandwidth " + uuid.NewString()[:8],
		BandwidthMB: planBandwidthMB,
	}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))

	_, err = db.Exec(`INSERT INTO accounts
		(id, user_id, reseller_id, plan_id, node_id, status, main_domain, override_bandwidth_mb)
		VALUES ($1, $2, $3, $4, $5, 'active', $6, $7)`,
		accountID, userID, ownerID, plan.ID, uuid.NullUUID{UUID: nodeID, Valid: nodeID != uuid.Nil}, "bw-"+uuid.NewString()[:8]+".example.com", overrideBandwidthMB)
	require.NoError(t, err)

	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", plan.ID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", userID, ownerID)
	})
	return accountID
}

func TestBandwidthEnforcingUsageWriterSuspendsAtEffectiveLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	nodeID := seedNode(t, db)
	accountID := seedBandwidthAccountOnNode(t, db, nodeID, 1000, nil)
	events := service.NewEventDispatcher()
	var statusEvents atomic.Int64
	events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) {
		statusEvents.Add(1)
		if e.Account == nil || e.Account.ID != accountID || e.Account.Status != models.StatusSuspended {
			t.Fatalf("unexpected tenant status event: %#v", e)
		}
	})

	writer := service.NewBandwidthEnforcingUsageWriter(db, events, quietLogger())

	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 1000))
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, models.StatusActive, account.Status)
	require.Equal(t, int64(0), statusEvents.Load())

	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 1001))
	account, err = repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, models.StatusSuspended, account.Status)
	require.Equal(t, int64(1001), account.BandwidthUsedMB)
	require.Equal(t, int64(1), statusEvents.Load())
}

func TestBandwidthEnforcingUsageWriterUsesOverrideLimit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	override := int64(2000)
	nodeID := seedNode(t, db)
	accountID := seedBandwidthAccountOnNode(t, db, nodeID, 1000, &override)
	writer := service.NewBandwidthEnforcingUsageWriter(db, service.NewEventDispatcher(), quietLogger())

	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 1500))
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, models.StatusActive, account.Status)

	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 2001))
	account, err = repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, models.StatusSuspended, account.Status)
}

// Only the node the account is homed on moves its bandwidth counter,
// so another node's figure can neither overwrite it nor suspend the
// account.
func TestBandwidthEnforcingUsageWriterIgnoresAnotherNodesFigure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	home := seedNode(t, db)
	other := seedNode(t, db)
	accountID := seedBandwidthAccountOnNode(t, db, home, 1000, nil)
	events := service.NewEventDispatcher()
	var statusEvents atomic.Int64
	events.On(service.EventTenantStatusChanged, func(context.Context, service.Event) {
		statusEvents.Add(1)
	})
	writer := service.NewBandwidthEnforcingUsageWriter(db, events, quietLogger())

	require.ErrorIs(t, writer.UpdateBandwidthUsed(t.Context(), other, accountID, 5000), sql.ErrNoRows)

	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, models.StatusActive, account.Status)
	require.Equal(t, int64(0), account.BandwidthUsedMB)
	require.Equal(t, int64(0), statusEvents.Load())

	home2, err := writer.AccountHome(t.Context(), other, accountID)
	require.NoError(t, err)
	require.Equal(t, models.ResourceOnOtherNode, home2)
	home1, err := writer.AccountHome(t.Context(), home, accountID)
	require.NoError(t, err)
	require.Equal(t, models.ResourceOnNode, home1)
}

// Placement cannot change between the counter write and the suspension.
// Hold the plan lookup so the move races with the enforcement decision.
func TestBandwidthEnforcementSerializesWithPlacement(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home, other := seedNode(t, db), seedNode(t, db)
	accountID := seedBandwidthAccountOnNode(t, db, home, 1000, nil)
	events := service.NewEventDispatcher()
	emitted := make(chan service.Event, 2)
	events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) {
		emitted <- e
	})
	writerDB := openPusherTestDB(t)
	defer writerDB.Close() //nolint:errcheck
	writerDB.SetMaxOpenConns(1)
	var writerPID int
	require.NoError(t, writerDB.QueryRow(`SELECT pg_backend_pid()`).Scan(&writerPID))
	writer := service.NewBandwidthEnforcingUsageWriter(writerDB, events, quietLogger())
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	_, err = tx.Exec(`LOCK TABLE plans IN ACCESS EXCLUSIVE MODE`)
	require.NoError(t, err)
	var blocker int
	require.NoError(t, tx.QueryRow(`SELECT pg_backend_pid()`).Scan(&blocker))
	done := make(chan error, 1)
	go func() { done <- writer.UpdateBandwidthUsed(t.Context(), home, accountID, 1001) }()
	require.Eventually(t, func() bool {
		var blocked bool
		err := db.QueryRow(`SELECT $1 = ANY(pg_blocking_pids($2))`, blocker, writerPID).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond, "enforcement must reach the plan lookup")

	moveCtx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, moveErr := db.ExecContext(moveCtx, `UPDATE accounts SET node_id=$2 WHERE id=$1`, accountID, other)
	// Release the plan lock before asserting so both implementations finish.
	require.NoError(t, tx.Commit())
	require.NoError(t, <-done)
	require.Error(t, moveErr, "a move must wait until enforcement releases the account")
	select {
	case event := <-emitted:
		require.NotNil(t, event.Account)
		require.Equal(t, &home, event.NodeID, "agent pushes must stay scoped after the transaction commits")
		require.Equal(t, &home, event.Account.NodeID, "a report cannot suspend a tenant on its new node")
	default:
		t.Fatal("missing suspension event")
	}
	_, err = db.Exec(`UPDATE accounts SET node_id=$2 WHERE id=$1`, accountID, other)
	require.NoError(t, err, "enforcement must release the placement lock")
}

func TestBandwidthEnforcementRollsBackFailedUserSuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home := seedNode(t, db)
	accountID := seedBandwidthAccountOnNode(t, db, home, 1000, nil)
	var userID uuid.UUID
	require.NoError(t, db.QueryRow(`SELECT user_id FROM accounts WHERE id=$1`, accountID).Scan(&userID))
	_, err := db.Exec(`ALTER TABLE users ADD CONSTRAINT test_bandwidth_user_failure
		CHECK (id != '` + userID.String() + `' OR status != 'suspended') NOT VALID`)
	require.NoError(t, err)
	defer func() {
		_, err := db.Exec(`ALTER TABLE users DROP CONSTRAINT IF EXISTS test_bandwidth_user_failure`)
		require.NoError(t, err)
	}()
	events := service.NewEventDispatcher()
	var statusEvents atomic.Int64
	events.On(service.EventTenantStatusChanged, func(context.Context, service.Event) { statusEvents.Add(1) })
	writer := service.NewBandwidthEnforcingUsageWriter(db, events, quietLogger())
	require.Error(t, writer.UpdateBandwidthUsed(t.Context(), home, accountID, 1001))
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, models.StatusActive, account.Status, "retry must still be able to suspend both rows")
	require.Zero(t, account.BandwidthUsedMB)
	require.Zero(t, statusEvents.Load(), "failed suspension must not emit an agent change")
	_, err = db.Exec(`ALTER TABLE users DROP CONSTRAINT test_bandwidth_user_failure`)
	require.NoError(t, err)
	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), home, accountID, 1001))
	var accountStatus, userStatus string
	require.NoError(t, db.QueryRow(`SELECT a.status, u.status FROM accounts a
		JOIN users u ON u.id=a.user_id WHERE a.id=$1`, accountID).Scan(&accountStatus, &userStatus))
	require.Equal(t, models.StatusSuspended, accountStatus)
	require.Equal(t, models.StatusSuspended, userStatus)
	require.Equal(t, int64(1), statusEvents.Load())
}

func TestBandwidthEnforcementConcurrentReportsSuspendOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	home := seedNode(t, db)
	accountID := seedBandwidthAccountOnNode(t, db, home, 1000, nil)
	events := service.NewEventDispatcher()
	var statusEvents atomic.Int64
	events.On(service.EventTenantStatusChanged, func(context.Context, service.Event) { statusEvents.Add(1) })
	writer := service.NewBandwidthEnforcingUsageWriter(db, events, quietLogger())
	start := make(chan struct{})
	done := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			done <- writer.UpdateBandwidthUsed(t.Context(), home, accountID, 1001)
		}()
	}
	close(start)
	for range 2 {
		require.NoError(t, <-done)
	}
	require.Equal(t, int64(1), statusEvents.Load())
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, models.StatusSuspended, account.Status)
	require.Equal(t, int64(1001), account.BandwidthUsedMB)
}

// bandwidthTenantState reads the account through the repository and the
// linked user's status.
func bandwidthTenantState(t *testing.T, db *sql.DB, accountID uuid.UUID) (*models.Account, string) {
	t.Helper()
	account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, account)
	var userStatus string
	require.NoError(t, db.QueryRow(`SELECT status FROM users WHERE id=$1`, account.UserID).Scan(&userStatus))
	return account, userStatus
}

// The enforcer records why it suspended an account and lifts its own
// suspension once usage is back under the cap: after the monthly counter
// resets, or after an operator raises the limit.
func TestBandwidthSuspensionLiftsUnderCap(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, tc := range []struct {
		name  string
		raise bool
		used  int64
	}{
		{name: "period reset", used: 0},
		{name: "limit raised", raise: true, used: 1001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openPusherTestDB(t)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			nodeID := seedNode(t, db)
			accountID := seedBandwidthAccountOnNode(t, db, nodeID, 1000, nil)
			events := service.NewEventDispatcher()
			var changes []service.Event
			events.On(service.EventTenantStatusChanged, func(_ context.Context, e service.Event) {
				changes = append(changes, e)
			})
			writer := service.NewBandwidthEnforcingUsageWriter(db, events, quietLogger())

			require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 1001))
			require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 1001))
			account, userStatus := bandwidthTenantState(t, db, accountID)
			require.Equal(t, models.StatusSuspended, account.Status)
			require.Equal(t, models.SuspensionReasonBandwidth, account.SuspensionReason)
			require.Equal(t, models.StatusSuspended, userStatus)
			require.Len(t, changes, 1, "a report still over the cap must not lift or re-suspend")

			if tc.raise {
				// An operator edit that keeps the status keeps the reason.
				limit := int64(5000)
				account.OverrideBandwidthMB = &limit
				require.NoError(t, repo.NewAccountRepo(db).Update(t.Context(), account))
			}
			require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, tc.used))
			account, userStatus = bandwidthTenantState(t, db, accountID)
			require.Equal(t, models.StatusActive, account.Status)
			require.Empty(t, account.SuspensionReason)
			require.Equal(t, models.StatusActive, userStatus)
			require.Len(t, changes, 2)
			lifted := changes[1]
			require.NotNil(t, lifted.Account)
			require.Equal(t, models.StatusActive, lifted.Account.Status)
			require.NotNil(t, lifted.User)
			require.Equal(t, models.StatusActive, lifted.User.Status)
			require.Equal(t, &nodeID, lifted.NodeID, "the lift is pushed to the reporting node")
		})
	}
}

// Only a suspension the enforcer set is lifted. An operator suspension,
// including one placed over a bandwidth suspension, stays. So does a
// bandwidth suspension while a restore holds the tenant.
func TestBandwidthEnforcerLiftsOnlyItsOwnSuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, name := range []string{"operator", "operator over bandwidth", "restore running"} {
		t.Run(name, func(t *testing.T) {
			db := openPusherTestDB(t)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			nodeID := seedNode(t, db)
			accountID := seedBandwidthAccountOnNode(t, db, nodeID, 1000, nil)
			events := service.NewEventDispatcher()
			var changes atomic.Int64
			events.On(service.EventTenantStatusChanged, func(context.Context, service.Event) { changes.Add(1) })
			writer := service.NewBandwidthEnforcingUsageWriter(db, events, quietLogger())
			accounts := service.NewAccountService(db, nil, nil)

			if name != "operator" {
				require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 1001))
			}
			if name == "restore running" {
				_, err := db.Exec(`INSERT INTO backup_restores (tenant_id) VALUES ($1)`, accountID)
				require.NoError(t, err)
			} else {
				require.NoError(t, accounts.SuspendAccount(t.Context(), accountID))
			}
			before := changes.Load()

			require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 0))
			account, userStatus := bandwidthTenantState(t, db, accountID)
			require.Equal(t, models.StatusSuspended, account.Status)
			require.Equal(t, models.StatusSuspended, userStatus)
			require.Equal(t, before, changes.Load())
			if name != "restore running" {
				require.Empty(t, account.SuspensionReason, "an operator suspension replaces the bandwidth reason")
				return
			}

			_, err := db.Exec(`UPDATE backup_restores SET status='success', phase='completed', finished_at=NOW() WHERE tenant_id=$1`, accountID)
			require.NoError(t, err)
			require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 0))
			account, _ = bandwidthTenantState(t, db, accountID)
			require.Equal(t, models.StatusActive, account.Status, "the suspension lifts once the restore ends")
		})
	}
}

// Any status change outside the enforcer drops the bandwidth reason, so a
// later suspension by someone else is never taken for the enforcer's.
func TestAccountStatusChangeClearsSuspensionReason(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	nodeID := seedNode(t, db)
	accountID := seedBandwidthAccountOnNode(t, db, nodeID, 1000, nil)
	writer := service.NewBandwidthEnforcingUsageWriter(db, service.NewEventDispatcher(), quietLogger())
	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 1001))

	require.NoError(t, service.NewAccountService(db, nil, nil).ActivateAccount(t.Context(), accountID))
	account, _ := bandwidthTenantState(t, db, accountID)
	require.Equal(t, models.StatusActive, account.Status)
	require.Empty(t, account.SuspensionReason)

	account.Status = models.StatusSuspended
	require.NoError(t, repo.NewAccountRepo(db).Update(t.Context(), account))
	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 0))
	account, _ = bandwidthTenantState(t, db, accountID)
	require.Equal(t, models.StatusSuspended, account.Status, "a suspension the enforcer did not set must stay")
}

// A settings edit loaded before an operator takes ownership must not restore
// the old bandwidth marker and permit a later report to reactivate the tenant.
func TestAccountUpdateCannotRestoreBandwidthOwnership(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	nodeID := seedNode(t, db)
	accountID := seedBandwidthAccountOnNode(t, db, nodeID, 1000, nil)
	writer := service.NewBandwidthEnforcingUsageWriter(db, nil, quietLogger())
	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 1001))
	stale, _ := bandwidthTenantState(t, db, accountID)
	require.NoError(t, service.NewAccountService(db, nil, nil).SuspendAccount(t.Context(), accountID))
	limit := int64(5000)
	stale.OverrideBandwidthMB = &limit
	require.NoError(t, repo.NewAccountRepo(db).Update(t.Context(), stale))
	require.Empty(t, stale.SuspensionReason, "responses and events must use the persisted reason")
	require.NoError(t, writer.UpdateBandwidthUsed(t.Context(), nodeID, accountID, 0))
	account, userStatus := bandwidthTenantState(t, db, accountID)
	require.Equal(t, models.StatusSuspended, account.Status)
	require.Empty(t, account.SuspensionReason)
	require.Equal(t, models.StatusSuspended, userStatus)
}
