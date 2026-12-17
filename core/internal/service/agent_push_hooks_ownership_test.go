package service_test

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// clearOwnership turns a seeded domain into one added after ownership
// verification, not yet verified.
func clearOwnership(t *testing.T, domainID uuid.UUID) {
	t.Helper()
	db := openPusherTestDB(t)
	_, err := db.Exec(`UPDATE domains SET ownership_verified_at = NULL, ownership_verified_via = NULL WHERE id = $1`, domainID)
	require.NoError(t, err)
}

// An unverified domain reaches the node with its mail routed elsewhere and
// flagged unverified, whatever routing the tenant chose, and keeps none of
// its forwarders there. Once verified, the domain is pushed again with its
// own routing and its forwarders follow.
func TestAgentPushHooks_UnverifiedDomainCarriesNoMail(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	domainID := seedDomainForAccount(t, accountID, "claimed-"+uuid.NewString()[:8]+".example")
	clearOwnership(t, domainID)
	domain, err := repo.NewDomainRepo(db).FindByID(t.Context(), domainID)
	require.NoError(t, err)
	require.Equal(t, models.DomainMailRoutingLocal, domain.MailRouting)

	stub := &recordingProvisioning{}
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(startRecordingStub(t, stub))
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	var wg sync.WaitGroup
	hooks.WithSpawn(service.InlineSpawn(&wg))
	events := service.NewEventDispatcher()
	service.RegisterAgentPushHooks(events, hooks)

	req, err := hooks.TenantCreateRequest(t.Context(), accountID,
		&models.Account{ID: accountID, Status: models.StatusActive}, "alice", domain)
	require.NoError(t, err)
	pushed := req.GetTenant().Domains[0]
	require.Equal(t, agentv1.MailRouting_MAIL_ROUTING_REMOTE, pushed.MailRouting)
	require.True(t, pushed.MailUnverified)

	forwarders := repo.NewEmailForwarderRepo(db)
	first := &models.EmailForwarder{AccountID: accountID, DomainID: domainID,
		Source: "billing@" + domain.Name, Destination: "alice@example.com"}
	require.NoError(t, forwarders.Create(t.Context(), first))
	events.Emit(t.Context(), service.Event{Type: service.EventEmailForwarderCreated, AccountID: accountID, Forwarder: first})
	previous := *first
	first.Destination = "bob@example.com"
	_, err = forwarders.Update(t.Context(), first)
	require.NoError(t, err)
	events.Emit(t.Context(), service.Event{Type: service.EventEmailForwarderUpdated, AccountID: accountID,
		Forwarder: first, PreviousForwarder: &previous})
	wg.Wait()
	for _, r := range stub.snapshotRequests() {
		if f := r.GetForwarder(); f != nil {
			require.Equal(t, agentv1.ChangeType_DELETE, r.Type, "no forwarder of an unverified domain reaches the node")
		}
	}

	marked, err := repo.NewDomainRepo(db).MarkOwnershipVerified(t.Context(), domainID, models.OwnershipViaTXT)
	require.NoError(t, err)
	require.True(t, marked)
	before := len(stub.snapshotRequests())
	ctx, result := service.SynchronousAgentPushes(t.Context())
	events.Emit(ctx, service.Event{Type: service.EventDomainOwnershipVerified, AccountID: accountID,
		Domain: &models.Domain{ID: domainID}})
	require.NoError(t, result())
	wg.Wait()
	reqs := stub.snapshotRequests()[before:]
	require.Len(t, reqs, 2)
	require.Equal(t, agentv1.ChangeType_UPDATE, reqs[0].Type)
	require.Equal(t, agentv1.MailRouting_MAIL_ROUTING_LOCAL, reqs[0].GetDomain().MailRouting)
	require.False(t, reqs[0].GetDomain().MailUnverified)
	require.Equal(t, agentv1.ChangeType_CREATE, reqs[1].Type)
	require.Equal(t, "bob@example.com", reqs[1].GetForwarder().Destination)
}

// A full resync of the node sends an unverified domain's forwarders no more
// than the event that created them did.
func TestNodePushService_WithholdsUnverifiedForwarders(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openPusherTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID := seedNode(t, db)
	accountID := seedAccountOnNode(t, nodeID)
	verifiedID := seedDomainForAccount(t, accountID, "kept-"+uuid.NewString()[:8]+".example")
	claimedName := "claimed-" + uuid.NewString()[:8] + ".example"
	claimedID := seedDomainForAccount(t, accountID, claimedName)
	clearOwnership(t, claimedID)
	forwarders := repo.NewEmailForwarderRepo(db)
	require.NoError(t, forwarders.Create(t.Context(), &models.EmailForwarder{AccountID: accountID, DomainID: verifiedID,
		Source: "info@kept.example", Destination: "alice@example.com"}))
	require.NoError(t, forwarders.Create(t.Context(), &models.EmailForwarder{AccountID: accountID, DomainID: claimedID,
		Source: "ceo@" + claimedName, Destination: "alice@example.com"}))

	var mu sync.Mutex
	var sent []*agentv1.EmailForwarder
	pusher := service.NewApplyChangePusher(db, quietLogger(), nil)
	pusher.WithDialer(func(_ uuid.UUID, endpoint string) (*agentclient.Client, error) {
		return agentclient.Dial(endpoint, agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, _ string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				if f := req.(*agentv1.ChangeRequest).GetForwarder(); f != nil {
					mu.Lock()
					sent = append(sent, f)
					mu.Unlock()
				}
				reply.(*agentv1.ChangeResult).Success = true
				return nil
			})},
		})
	})
	events := service.NewEventDispatcher()
	hooks := service.NewAgentPushHooks(pusher, db, nil, quietLogger())
	hooks.WithSpawn(func(func()) { t.Fatal("resync must wait for delivery") })
	service.RegisterAgentPushHooks(events, hooks)
	require.NoError(t, service.NewNodePushService(db, nil, events).WithPusher(pusher).PushNodeState(t.Context(), nodeID))
	require.Len(t, sent, 1)
	require.Equal(t, "info@kept.example", sent[0].Source)
}
