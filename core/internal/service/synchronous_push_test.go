package service

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

type pushFunc func(context.Context, uuid.UUID, *agentv1.ChangeRequest, RetryPolicy) (*agentv1.ChangeResult, error)

func (f pushFunc) PushWithRetry(ctx context.Context, node uuid.UUID, req *agentv1.ChangeRequest, policy RetryPolicy) (*agentv1.ChangeResult, error) {
	return f(ctx, node, req, policy)
}

func TestSynchronousPushWaitsAndReportsErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *agentv1.ChangeResult
		err    error
		failed bool
	}{
		{"success", &agentv1.ChangeResult{Success: true}, nil, false},
		{"rejection", &agentv1.ChangeResult{Success: false}, nil, true},
		{"transport", nil, errors.New("unreachable"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewAgentPushHooks(nil, nil, nil, nil)
			h.WithSpawn(func(func()) { t.Fatal("migration pushes must finish before the next resource") })
			calls := 0
			h.pusher = pushFunc(func(context.Context, uuid.UUID, *agentv1.ChangeRequest, RetryPolicy) (*agentv1.ChangeResult, error) {
				calls++
				return tc.result, tc.err
			})
			ctx, result := SynchronousAgentPushes(t.Context())
			h.dispatch(ctx, uuid.New(), &agentv1.ChangeRequest{Type: agentv1.ChangeType_CREATE})
			require.Equal(t, 1, calls)
			if tc.failed {
				require.ErrorIs(t, result(), ErrAgentPush)
			} else {
				require.NoError(t, result())
			}
			if tc.err != nil {
				require.ErrorIs(t, result(), tc.err)
			}
		})
	}
}

func TestSynchronousPushUsesThePhaseContext(t *testing.T) {
	h := NewAgentPushHooks(nil, nil, nil, nil)
	h.pusher = pushFunc(func(ctx context.Context, _ uuid.UUID, _ *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		return nil, ctx.Err()
	})
	parent, cancel := context.WithCancel(t.Context())
	ctx, result := SynchronousAgentPushes(parent)
	cancel()
	h.dispatch(ctx, uuid.New(), &agentv1.ChangeRequest{})
	require.ErrorIs(t, result(), context.Canceled)
}

func TestSynchronousPushReportsLookupFailures(t *testing.T) {
	db, err := sql.Open("postgres", "")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	h := NewAgentPushHooks(nil, db, nil, nil)
	for _, emit := range []func(context.Context){
		func(ctx context.Context) {
			h.onAccountCreated(ctx, Event{AccountID: uuid.New(), Account: &models.Account{}})
		},
		func(ctx context.Context) {
			h.pushDatabase(ctx, Event{AccountID: uuid.New(), Database: &models.Database{}}, agentv1.ChangeType_CREATE)
		},
		func(ctx context.Context) { h.emailAddress(ctx, &models.EmailAccount{}) },
		func(ctx context.Context) { h.subdomainFQDN(ctx, &models.Subdomain{Prefix: "www"}) },
	} {
		ctx, result := SynchronousAgentPushes(t.Context())
		emit(ctx)
		require.ErrorIs(t, result(), ErrAgentPush, "a lookup failure must not checkpoint an undelivered resource")
	}
}

func TestSynchronousPushReportsEventPanics(t *testing.T) {
	events := NewEventDispatcher()
	events.On(EventAccountCreated, func(context.Context, Event) { panic("push interrupted") })
	ctx, result := SynchronousAgentPushes(t.Context())
	events.Emit(ctx, Event{Type: EventAccountCreated})
	require.ErrorIs(t, result(), ErrAgentPush)
}

// An unrelated provisioning failure can leave a child delete applied. The
// remaining deletes must still be attempted after the HTTP request ends.
func TestOrderedPushesContinueAfterFailedChild(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *agentv1.ChangeResult
		err    error
	}{
		{name: "transport", err: errors.New("unreachable")},
		{name: "deadline", err: context.DeadlineExceeded},
		{name: "rejected", result: &agentv1.ChangeResult{Success: false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for failedChild, name := range []string{"forwarder", "mailbox", "subdomain"} {
				t.Run(name, func(t *testing.T) {
					h := NewAgentPushHooks(nil, nil, nil, nil)
					var jobs []func()
					h.WithSpawn(func(job func()) { jobs = append(jobs, job) })
					node, tenant := uuid.New(), uuid.New().String()
					requests := []*agentv1.ChangeRequest{
						{Type: agentv1.ChangeType_DELETE, TenantId: tenant,
							Change: &agentv1.ChangeRequest_Forwarder{Forwarder: &agentv1.EmailForwarder{Source: "sales@example.com", Destination: "alice@example.com"}}},
						{Type: agentv1.ChangeType_DELETE, TenantId: tenant,
							Change: &agentv1.ChangeRequest_Email{Email: &agentv1.EmailAccount{Address: "alice@example.com"}}},
						{Type: agentv1.ChangeType_DELETE, TenantId: tenant,
							Change: &agentv1.ChangeRequest_Subdomain{Subdomain: &agentv1.Subdomain{Name: "blog.example.com"}}},
						{Type: agentv1.ChangeType_DELETE, TenantId: tenant,
							Change: &agentv1.ChangeRequest_Domain{Domain: &agentv1.Domain{Name: "example.com"}}},
					}
					var calls []*agentv1.ChangeRequest
					h.pusher = pushFunc(func(ctx context.Context, gotNode uuid.UUID, req *agentv1.ChangeRequest, _ RetryPolicy) (*agentv1.ChangeResult, error) {
						require.NoError(t, ctx.Err(), "each push must outlive the HTTP request and earlier failures")
						require.Equal(t, node, gotNode)
						calls = append(calls, req)
						if len(calls)-1 == failedChild {
							return tc.result, tc.err
						}
						return &agentv1.ChangeResult{Success: true}, nil
					})
					parent, cancel := context.WithCancel(t.Context())
					defer cancel()
					ctx, run := OrderedAgentPushes(parent)
					for _, req := range requests {
						h.dispatch(ctx, node, req)
					}
					after := 0
					AfterOrderedPushes(ctx, func() { after = len(calls) })
					require.Empty(t, jobs)
					run()
					require.Len(t, jobs, 1, "the batch must use one background job")
					require.Empty(t, calls, "the request must not wait for agent delivery")
					cancel()
					jobs[0]()
					require.Equal(t, requests, calls, "attempt every child in order, then the domain, despite a failed child")
					require.Equal(t, len(requests), after, "after the last push")
				})
			}
		})
	}
}
