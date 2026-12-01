package service

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"

	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

type statusPushRecorder struct {
	nodes    []uuid.UUID
	requests []*agentv1.ChangeRequest
}

func (p *statusPushRecorder) PushWithRetry(_ context.Context, node uuid.UUID, req *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
	p.nodes = append(p.nodes, node)
	p.requests = append(p.requests, req)
	return &agentv1.ChangeResult{Success: true}, nil
}

func TestTenantStatusPushUsesReportingNode(t *testing.T) {
	reporter, other, accountID := uuid.New(), uuid.New(), uuid.New()
	pusher := &statusPushRecorder{}
	hooks := &AgentPushHooks{
		pusher: pusher, logger: slog.Default(), pushTimeout: time.Second,
		spawn: func(fn func()) { fn() },
	}
	// An event from a node must keep its explicit destination, even when
	// the account has moved by the time subscribers process the event.
	require.NotPanics(t, func() {
		hooks.onTenantStatusChanged(t.Context(), Event{
			Type: EventTenantStatusChanged, AccountID: accountID, NodeID: &reporter,
			Account: &models.Account{ID: accountID, NodeID: &other, Status: models.StatusSuspended},
			User:    &models.User{Username: "tenant"},
		})
	}, "an explicitly scoped event must not resolve a new destination")
	require.Equal(t, []uuid.UUID{reporter}, pusher.nodes)
	require.Len(t, pusher.requests, 1)
	require.Equal(t, accountID.String(), pusher.requests[0].TenantId)
	require.Equal(t, models.StatusSuspended, pusher.requests[0].GetTenant().Status)
}

func TestQueuedBandwidthLiftCannotOverrideOperatorSuspension(t *testing.T) {
	db, accountID, _ := resourceEventFixture(t)
	accounts := repo.NewAccountRepo(db)
	account, err := accounts.FindByID(t.Context(), accountID)
	require.NoError(t, err)
	pusher := &statusPushRecorder{}
	var jobs []func()
	hooks := NewAgentPushHooks(nil, db, nil, nil)
	hooks.pusher = pusher
	hooks.WithSpawn(func(job func()) { jobs = append(jobs, job) })
	events := NewEventDispatcher()
	RegisterAgentPushHooks(events, hooks)
	// The first event has committed activation, but its network delivery is delayed.
	events.Emit(t.Context(), Event{Type: EventTenantStatusChanged, AccountID: accountID, NodeID: account.NodeID, Account: account})
	require.NoError(t, NewAccountService(db, nil, events).SuspendAccount(t.Context(), accountID))
	for i := len(jobs) - 1; i >= 0; i-- {
		jobs[i]()
	}
	require.NotEmpty(t, pusher.requests)
	for _, req := range pusher.requests {
		require.Equal(t, models.StatusSuspended, req.GetTenant().Status, "an old automatic activation must never reach the node")
	}
}
