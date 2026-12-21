package service_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestTrafficExactLimitAndReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	db := openPusherTestDB(t)
	node := seedNode(t, db)
	id := seedBandwidthAccountOnNode(t, db, node, 1, nil)
	writer := service.NewBandwidthEnforcingUsageWriter(db, service.NewEventDispatcher(), quietLogger())
	current := time.Now().UTC().Format("2006-01")
	prev, _ := time.Parse("2006-01", current)
	previous := prev.AddDate(0, -1, 0).Format("2006-01")
	ctx := t.Context()
	send := func(month string, n int64) {
		require.NoError(t, writer.UpdateTraffic(ctx, node, id, models.Traffic{Month: month, Bytes: n, Sites: map[string]int64{"one.example": n}}))
	}
	status := func(want string) {
		var got string
		require.NoError(t, db.QueryRow("SELECT status FROM accounts WHERE id=$1", id).Scan(&got))
		require.Equal(t, want, got)
	}
	other := seedNode(t, db)
	require.Error(t, writer.UpdateTraffic(ctx, other, id, models.Traffic{Month: current, Bytes: 3 << 20}))
	send(previous, 3<<20)
	status("active")
	require.NoError(t, writer.UpdateTraffic(ctx, node, id, models.Traffic{Month: current, Bytes: 1 << 20, PreviousBytes: 3<<20 + 7}))
	status("active")
	send(current, 1<<20+1)
	status("suspended")
	send(current, 1)
	send(previous, 0)
	status("suspended")
	require.NoError(t, writer.UpdateBandwidthUsed(ctx, node, id, 0))
	status("suspended")
	var got, site int64
	require.NoError(t, db.QueryRow("SELECT used_bytes,(sites->>'one.example')::bigint FROM account_traffic WHERE account_id=$1 AND month=$2", id, current).Scan(&got, &site))
	require.Equal(t, int64(1<<20+1), got)
	require.Equal(t, got, site)
	require.NoError(t, db.QueryRow("SELECT used_bytes FROM account_traffic WHERE account_id=$1 AND month=$2", id, previous).Scan(&got))
	require.Equal(t, int64(3<<20+7), got)
}

func TestTrafficPausePush(t *testing.T) {
	if testing.Short() {
		t.Skip("integration")
	}
	db := openPusherTestDB(t)
	node := seedNode(t, db)
	id := seedBandwidthAccountOnNode(t, db, node, 1, nil)
	stub := &recordingProvisioning{}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)
	writer := service.NewBandwidthEnforcingUsageWriter(db, events, quietLogger())
	require.NoError(t, writer.UpdateTraffic(t.Context(), node, id, models.Traffic{Month: time.Now().UTC().Format("2006-01"), Bytes: 1<<20 + 1}))
	wg.Wait()
	calls := stub.snapshotRequests()
	require.Len(t, calls, 1)
	require.True(t, calls[0].GetTenant().GetTrafficPaused())
	account := &models.Account{ID: id, Status: models.StatusSuspended, SuspensionReason: models.SuspensionReasonBandwidth}
	create := func() bool {
		r, err := hooks.TenantCreateRequest(t.Context(), id, account, "example", nil)
		require.NoError(t, err)
		return r.GetTenant().GetTrafficPaused()
	}
	require.True(t, create())
	account.BillingHold = true
	require.False(t, create())
	account.BillingHold = false
	account.SuspensionReason = "owner"
	require.False(t, create())
}
