package service_test

import (
	"context"
	"maps"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// A failed preflight must send nothing, including when domain rules or
// certificates cannot be read, or delivery uses only the event dispatcher.
func TestNodePushService_ReadFailureSendsNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck

	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	planID := seedPlan(t, 512, 50, 0, 64, 1024)
	_, err := db.Exec(`UPDATE accounts SET plan_id=$2 WHERE id=$1`, accountID, planID)
	require.NoError(t, err)
	domainID := seedDomainForAccount(t, accountID, "resync.example.com")
	seedZoneWithRecords(t, domainID, []models.DnsRecord{{Type: "A", Name: "@", Content: "192.0.2.10", TTL: 3600}})
	keyring, err := crypto.NewKeyring(schedulerTestEncryptionKey, "")
	require.NoError(t, err)

	type outcome struct{ pushes, events, replays int }
	run := func(t *testing.T, configure func(*service.NodePushService)) (outcome, error) {
		stub := &recordingProvisioning{}
		pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
		pusher.WithDialer(startRecordingStub(t, stub))
		events := service.NewEventDispatcher()
		emitted, replayed := 0, 0
		for _, typ := range []service.EventType{
			service.EventAccountCreated, service.EventDomainCreated, service.EventSubdomainCreated,
			service.EventEmailForwarderCreated, service.EventEmailCreated, service.EventCronJobCreated,
		} {
			events.On(typ, func(_ context.Context, e service.Event) {
				emitted++
				if e.Replay {
					replayed++
				}
			})
		}
		svc := service.NewNodePushService(db, keyring, events).WithPusher(pusher)
		configure(svc)
		err := svc.PushNodeState(t.Context(), nodeID)
		return outcome{pushes: len(stub.snapshotRequests()), events: emitted, replays: replayed}, err
	}

	t.Run("control", func(t *testing.T) {
		got, err := run(t, func(*service.NodePushService) {})
		require.NoError(t, err)
		require.Equal(t, outcome{pushes: 1, events: 2, replays: 2}, got, "tenant sync plus account and domain events, each marked as a replay")
	})

	for _, broken := range []string{
		"accounts", "users", "plans", "domains", "subdomains", "forwarders", "emails", "cron jobs",
		"dns zones", "dns records", "redirects", "protected directories", "error pages",
		"hotlink protection", "ip rules", "directory index rules", "static sites",
	} {
		t.Run(broken, func(t *testing.T) {
			got, err := run(t, func(s *service.NodePushService) { s.UseReaderDB(broken, closedDB(t)) })
			require.Error(t, err, "the read failure must fail the resync")
			require.Equal(t, outcome{}, got, "nothing may be sent before every read succeeds")
		})
	}

	t.Run("plan lookup without a direct pusher", func(t *testing.T) {
		got, err := run(t, func(s *service.NodePushService) {
			s.WithPusher(nil)
			s.UseReaderDB("plans", closedDB(t))
		})
		require.Error(t, err)
		require.Equal(t, outcome{}, got)
	})

	t.Run("unreadable custom SSL", func(t *testing.T) {
		_, err := db.Exec(`UPDATE domains SET ssl_mode='custom', ssl_enabled=true WHERE id=$1`, domainID)
		require.NoError(t, err)
		defer func() {
			_, err := db.Exec(`UPDATE domains SET ssl_mode='acme' WHERE id=$1`, domainID)
			require.NoError(t, err)
		}()
		got, err := run(t, func(*service.NodePushService) {})
		require.Error(t, err)
		require.Equal(t, outcome{}, got)
	})

	t.Run("more accounts than one resync covers", func(t *testing.T) {
		seedAccountOnNode(t, nodeID)
		got, err := run(t, func(s *service.NodePushService) { s.LimitAccounts(1) })
		require.Error(t, err, "a truncated account list must fail the resync")
		require.Equal(t, outcome{}, got, "nothing may be sent for a truncated account list")
	})
}

// Real hooks must finish parent delivery before children, and a failed
// delivery must reach the caller instead of returning a successful resync.
func TestNodePushService_StopsOnDeliveryFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "delivery.example.com")
	seedZoneWithRecords(t, domainID, []models.DnsRecord{{Type: "A", Name: "@", Content: "192.0.2.20", TTL: 3600}})

	for _, tc := range []struct {
		name                  string
		rejectAt              int
		wantCalls, wantEvents int
	}{
		{name: "success", wantCalls: 3, wantEvents: 2},
		{name: "tenant rejected", rejectAt: 1, wantCalls: 1},
		{name: "account event rejected", rejectAt: 2, wantCalls: 2, wantEvents: 1},
		{name: "domain event rejected", rejectAt: 3, wantCalls: 3, wantEvents: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, emitted := 0, 0
			pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
			pusher.WithDialer(func(_ uuid.UUID, endpoint string) (*agentclient.Client, error) {
				return agentclient.Dial(endpoint, agentclient.DialOptions{
					Insecure: true,
					Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
						require.Equal(t, agentv1.ProvisioningService_ApplyChange_FullMethodName, method)
						calls++
						change := req.(*agentv1.ChangeRequest)
						if calls <= 2 {
							require.NotNil(t, change.GetTenant(), "parents must be sent before domains")
							require.Empty(t, change.GetTenant().Domains, "domain provisioning must wait for DNS seeding during replay")
						} else {
							require.NotNil(t, change.GetDomain())
							require.Len(t, change.GetDomain().DnsRecords, 1)
						}
						reply.(*agentv1.ChangeResult).Success = calls != tc.rejectAt
						return nil
					})},
				})
			})
			events := service.NewEventDispatcher()
			hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
			hooks.WithSpawn(func(func()) { t.Fatal("resync must wait for delivery") })
			service.RegisterAgentPushHooks(events, hooks)
			for _, typ := range []service.EventType{service.EventAccountCreated, service.EventDomainCreated} {
				events.On(typ, func(context.Context, service.Event) { emitted++ })
			}
			err := service.NewNodePushService(db, nil, events).WithPusher(pusher).PushNodeState(t.Context(), nodeID)
			if tc.rejectAt == 0 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			require.Equal(t, tc.wantCalls, calls)
			require.Equal(t, tc.wantEvents, emitted, "failed parents must stop dependent events")
		})
	}
}

// tenantRejectingProvisioning rejects the tenant sync of one account and
// counts every change per tenant.
type tenantRejectingProvisioning struct {
	agentv1.UnimplementedProvisioningServiceServer
	reject string

	mu    sync.Mutex
	calls map[string]int
}

func (s *tenantRejectingProvisioning) ApplyChange(_ context.Context, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = make(map[string]int)
	}
	s.calls[req.TenantId]++
	if req.TenantId == s.reject && req.GetTenant() != nil {
		return &agentv1.ChangeResult{Success: false, Message: "rejected"}, nil
	}
	return &agentv1.ChangeResult{Success: true}, nil
}

func (s *tenantRejectingProvisioning) byTenant() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.calls)
}

// One account's failed delivery must not leave the node's other accounts
// unrepaired, and an account repair sends only that account.
func TestNodePushService_AccountFailureDoesNotStopNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID := seedNode(t, db)
	rejected := seedAccountOnNode(t, nodeID)
	healthy := seedAccountOnNode(t, nodeID)

	stub := &tenantRejectingProvisioning{reject: rejected.String()}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	events := service.NewEventDispatcher()
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	hooks.WithSpawn(func(func()) { t.Fatal("resync must wait for delivery") })
	service.RegisterAgentPushHooks(events, hooks)
	svc := service.NewNodePushService(db, nil, events).WithPusher(pusher)

	err := svc.PushNodeState(t.Context(), nodeID)
	require.ErrorContains(t, err, rejected.String())
	require.Equal(t, map[string]int{rejected.String(): 1, healthy.String(): 2}, stub.byTenant(),
		"the healthy account gets its tenant sync and account event")

	require.NoError(t, svc.PushAccountState(t.Context(), healthy))
	require.Equal(t, map[string]int{rejected.String(): 1, healthy.String(): 4}, stub.byTenant(),
		"an account repair sends only that account")

	require.ErrorContains(t, svc.PushAccountState(t.Context(), rejected), "rejected tenant create")

	for _, stmt := range []string{
		`UPDATE accounts SET status='deleted' WHERE id=$1`,
		`UPDATE accounts SET status='active', node_id=NULL WHERE id=$1`,
	} {
		_, err := db.Exec(stmt, healthy)
		require.NoError(t, err)
		require.NoError(t, svc.PushAccountState(t.Context(), healthy))
	}
	require.NoError(t, svc.PushAccountState(t.Context(), uuid.New()))
	require.Equal(t, 4, stub.byTenant()[healthy.String()], "a deleted, unplaced or unknown account sends nothing")
}
