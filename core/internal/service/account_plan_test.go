package service_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestAccountServiceChangeAccountPlanUpdatesAccountUserAndEmits(t *testing.T) {
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID := seedBandwidthAccount(t, db, 1000, nil)
	nextPlan := &models.Plan{Name: "Upgrade " + uuid.NewString()[:8], BandwidthMB: 4096}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), nextPlan))
	t.Cleanup(func() {
		_, _ = db.Exec("UPDATE accounts SET plan_id = NULL WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM plans WHERE id = $1", nextPlan.ID)
	})

	events := service.NewEventDispatcher()
	var emitted atomic.Int64
	events.On(service.EventAccountUpdated, func(_ context.Context, e service.Event) {
		emitted.Add(1)
		require.NotNil(t, e.Account)
		require.NotNil(t, e.User)
		require.Equal(t, accountID, e.Account.ID)
		require.Equal(t, nextPlan.ID, *e.Account.PlanID)
		require.Equal(t, nextPlan.ID, *e.User.PlanID)
	})

	account, user, plan, err := service.NewAccountService(db, nil, events).
		ChangeAccountPlan(t.Context(), accountID, nextPlan.ID)
	require.NoError(t, err)
	require.Equal(t, nextPlan.ID, plan.ID)
	require.Equal(t, nextPlan.ID, *account.PlanID)
	require.Equal(t, nextPlan.ID, *user.PlanID)
	require.Equal(t, int64(1), emitted.Load())

	storedAccount, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.Equal(t, nextPlan.ID, *storedAccount.PlanID)

	storedUser, err := repo.NewUserRepo(db).FindByID(t.Context(), storedAccount.UserID)
	require.NoError(t, err)
	require.NotNil(t, storedUser.PlanID)
	require.Equal(t, nextPlan.ID, *storedUser.PlanID)
}

func TestAccountServiceChangeAccountPlanRejectsMissingPlan(t *testing.T) {
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	accountID := seedBandwidthAccount(t, db, 1000, nil)
	_, _, _, err := service.NewAccountService(db, nil, service.NewEventDispatcher()).
		ChangeAccountPlan(t.Context(), accountID, uuid.New())
	require.ErrorIs(t, err, service.ErrPlanNotFound)
}
