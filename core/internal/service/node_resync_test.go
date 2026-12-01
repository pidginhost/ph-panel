package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"
	"github.com/pidginhost/phpanel/core/internal/control"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
	"github.com/pidginhost/phpanel/pkg/agentclient"
)

// hostingAgent answers ApplyChange like an agent: an UPDATE of a domain
// it never created is rejected, and an offline agent is unreachable.
type hostingAgent struct {
	mu            sync.Mutex
	offline       bool
	domains       map[string]bool
	tenantCreates int
	rejection     string
}

func (a *hostingAgent) set(fn func(a *hostingAgent)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a)
}

func (a *hostingAgent) knows(domain string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.domains[domain]
}

func (a *hostingAgent) creates() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tenantCreates
}

func (a *hostingAgent) apply(req *agentv1.ChangeRequest, reply *agentv1.ChangeResult) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.offline {
		return status.Error(codes.Unavailable, "connection refused")
	}
	reply.Success = true
	switch {
	case req.GetTenant() != nil && req.GetType() == agentv1.ChangeType_CREATE:
		a.tenantCreates++
	case req.GetDomain() != nil && req.GetType() == agentv1.ChangeType_CREATE:
		a.domains[req.GetDomain().GetName()] = true
	case req.GetDomain() != nil && req.GetType() == agentv1.ChangeType_UPDATE && !a.domains[req.GetDomain().GetName()]:
		reply.Success = false
		reply.Message = "domain not found for update: " + req.GetDomain().GetName()
		if a.rejection != "" {
			reply.Message = a.rejection
		}
	}
	return nil
}

// hostingWiring wires live event delivery to agent.
func hostingWiring(t *testing.T, db *sql.DB, agent *hostingAgent) *EventWiring {
	t.Helper()
	pusher := NewApplyChangePusher(db, slog.New(slog.DiscardHandler), nil)
	pusher.WithDialer(func(_ uuid.UUID, endpoint string) (*agentclient.Client, error) {
		return agentclient.Dial(endpoint, agentclient.DialOptions{
			Insecure: true,
			Extra: []grpc.DialOption{grpc.WithUnaryInterceptor(func(_ context.Context, method string, req, reply any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
				switch method {
				case agentv1.ProvisioningService_ApplyChange_FullMethodName:
					return agent.apply(req.(*agentv1.ChangeRequest), reply.(*agentv1.ChangeResult))
				case agentv1.MailService_GetMailDNS_FullMethodName:
					reply.(*agentv1.GetMailDNSResponse).MailIpv4 = "192.0.2.10"
					return nil
				}
				return errors.New("unexpected agent RPC: " + method)
			})},
		})
	})
	wiring := WireEvents(db, pusher, nil, "https://panel.example.com", slog.New(slog.DiscardHandler))
	// Only the heartbeat path may repair here.
	wiring.Repair.afterFunc = func(time.Duration, func()) {}
	return wiring
}

// Acceptance: a domain added while its primary's agent is offline reaches
// the agent when its heartbeat returns, and the zone then publishes. A
// later fresh heartbeat sends nothing more.
func TestDomainAddedWhileAgentOfflineConvergesAfterItReturns(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.85", "", 0x85)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	agent := &hostingAgent{domains: map[string]bool{}}
	wiring := hostingWiring(t, db, agent)
	h.r.publisher = wiring.Push

	// The agent goes offline; the domain is added and its push fails. The
	// cluster role is applied over the separate cluster channel.
	agent.set(func(a *hostingAgent) { a.offline = true })
	name := uniqueZoneName("offline-add")
	zone := seedClusterZone(t, db, primary, name, "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	_, err := db.Exec(`UPDATE node_health SET received_at = NOW() - interval '1 hour', uptime_seconds = 500 WHERE node_id = $1`, primary)
	require.NoError(t, err)
	d, err := repo.NewDomainRepo(db).FindByName(ctx, name)
	require.NoError(t, err)
	require.NotNil(t, d)
	pushCtx, result := SynchronousAgentPushes(ctx)
	wiring.Push.onDomainCreated(pushCtx, Event{Type: EventDomainCreated, AccountID: d.AccountID, Domain: d})
	require.Error(t, result(), "the agent is offline")
	publishZone(t, db, h.r, zone)
	require.True(t, zoneParked(t, db, zone))

	// The agent returns.
	agent.set(func(a *hostingAgent) { a.offline = false })
	var resyncs sync.WaitGroup
	resyncer := wiring.Resync
	resyncer.spawn = resyncs.Go
	recoveries := 0
	svc := control.NewService(repo.NewNodeHealthRepo(db), repo.NewNodeEventRepo(db), nil, nil, slog.New(slog.DiscardHandler)).
		WithRecovery(h.r.staleAfter, time.Now().Add(-2*time.Hour), func(id uuid.UUID) { recoveries++; resyncer.Schedule(id) })
	beat := func(uptime int64) {
		t.Helper()
		_, err := svc.Heartbeat(ctx, &panelv1.HeartbeatRequest{NodeId: primary.String(), AgentVersion: "1.2.0",
			UptimeSeconds: uptime, Capabilities: []string{models.DNSClusterCapability}})
		require.NoError(t, err)
		resyncs.Wait()
	}
	beat(30)
	assert.Equal(t, 1, recoveries)
	assert.True(t, agent.knows(name), "the resync creates the domain on the agent")
	assert.Equal(t, 1, agent.creates(), "one resync for the return")

	for range 100 {
		require.NoError(t, h.r.publishDue(ctx))
		if readZonePublication(t, db, zone).confirmed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	assert.True(t, readZonePublication(t, db, zone).confirmed, "the zone publishes after the resync")

	beat(40)
	beat(50)
	assert.Equal(t, 1, recoveries, "fresh heartbeats schedule nothing")
	assert.Equal(t, 1, agent.creates(), "and send nothing")
}

// Until the agent has the domain, the zone's publication error names it.
func TestPublicationNamesDomainMissingOnAgent(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.86", "", 0x86)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	h.r.publisher = hostingWiring(t, db, &hostingAgent{domains: map[string]bool{}}).Push

	name := uniqueZoneName("missing")
	zone := seedClusterZone(t, db, primary, name, "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	publishZone(t, db, h.r, zone)
	got := readZonePublication(t, db, zone)
	assert.False(t, got.confirmed)
	assert.Contains(t, got.lastError, "domain not found for update: "+name, "publication %+v", got)
}

func TestPublicationPersistsAgentRejectionWithNUL(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.88", "", 0x88)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	h.r.publisher = hostingWiring(t, db, &hostingAgent{
		domains: map[string]bool{}, rejection: "invalid zone\x00data",
	}).Push
	zone := seedClusterZone(t, db, primary, uniqueZoneName("rejected"), "active")
	require.NoError(t, h.r.ReconcileNode(t.Context(), primary))
	h.settle(t)
	publishZone(t, db, h.r, zone)
	got := readZonePublication(t, db, zone)
	assert.False(t, got.confirmed)
	assert.Contains(t, got.lastError, "invalid zone?data")
}

// A primary agent restart short enough that its heartbeat never goes stale
// leaves a new zone in failure backoff ("connection refused"), not parked.
// The heartbeat that reports the restart makes it due at once without
// counting a failure; a zone backing off for another reason keeps its wait.
func TestRestartedPrimaryWakesZonesBackingOffForIt(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.89", "", 0x89)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	agent := &hostingAgent{domains: map[string]bool{}}
	h.r.publisher = hostingWiring(t, db, agent).Push
	down := seedClusterZone(t, db, primary, uniqueZoneName("restart"), "active")
	rejected := seedClusterZone(t, db, primary, uniqueZoneName("refused"), "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	h.settle(t)

	publishZone(t, db, h.r, rejected)
	agent.set(func(a *hostingAgent) { a.offline = true })
	publishZone(t, db, h.r, down)
	agent.set(func(a *hostingAgent) { a.offline = false })
	for _, z := range []uuid.UUID{down, rejected} {
		require.False(t, zoneDue(t, db, z), "both back off")
		require.False(t, zoneParked(t, db, z), "neither is parked")
	}
	// Several failed attempts back off for 16 seconds.
	_, err := db.Exec(`UPDATE dns_zones SET publication_attempts = 4,
		publication_next_attempt_at = NOW() + interval '16 seconds' WHERE id = ANY($1)`, pq.Array([]uuid.UUID{down, rejected}))
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE node_health SET received_at = NOW() - interval '10 seconds', uptime_seconds = 500 WHERE node_id = $1`, primary)
	require.NoError(t, err)

	svc := control.NewService(repo.NewNodeHealthRepo(db), repo.NewNodeEventRepo(db), nil, nil, slog.New(slog.DiscardHandler)).
		WithRecovery(h.r.staleAfter, time.Now().Add(-2*time.Hour), func(uuid.UUID) {})
	_, err = svc.Heartbeat(ctx, &panelv1.HeartbeatRequest{NodeId: primary.String(), AgentVersion: "1.2.0",
		UptimeSeconds: 5, Capabilities: []string{models.DNSClusterCapability}})
	require.NoError(t, err)
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))

	assert.True(t, zoneDue(t, db, down), "the restart wakes the zone that failed while the agent was down")
	assert.False(t, zoneDue(t, db, rejected), "an agent rejection keeps its backoff")
	var attempts int
	require.NoError(t, db.QueryRow(`SELECT publication_attempts FROM dns_zones WHERE id = $1`, down).Scan(&attempts))
	assert.Equal(t, 4, attempts, "the wake counts no failure")

	publishZone(t, db, h.r, down)
	assert.Contains(t, readZonePublication(t, db, down).lastError, "domain not found",
		"the next attempt reaches the agent")
}

// A claimed zone is in flight: the primary's return must not make it due
// again before its attempt ends.
func TestPrimaryReturnLeavesClaimedZonesAlone(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.90", "", 0x90)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	agent := &hostingAgent{domains: map[string]bool{}, offline: true}
	h.r.publisher = hostingWiring(t, db, agent).Push
	zone := seedClusterZone(t, db, primary, uniqueZoneName("inflight"), "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	h.settle(t)
	publishZone(t, db, h.r, zone)

	_, err := db.Exec(`UPDATE dns_zones SET publication_next_attempt_at = NOW() WHERE id = $1`, zone)
	require.NoError(t, err)
	claimed, err := h.r.state.ClaimDuePublications(ctx, time.Minute, 100)
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(claimed, func(p repo.DNSPublication) bool { return p.ZoneID == zone }))
	_, err = db.Exec(`INSERT INTO dns_zone_publication_wakes (kind, node_id) VALUES ('primary', $1)`, primary)
	require.NoError(t, err)
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.False(t, zoneDue(t, db, zone), "the claim's lease stands")
}

// One resync runs per node at a time; requests during a run, however
// many, queue exactly one more.
func TestNodeResyncerCoalescesPerNode(t *testing.T) {
	release := make(chan struct{})
	started := make(chan uuid.UUID, 10)
	var mu sync.Mutex
	runs := map[uuid.UUID]int{}
	r := NewNodeResyncer(func(_ context.Context, id uuid.UUID) error {
		mu.Lock()
		runs[id]++
		mu.Unlock()
		started <- id
		<-release
		return errors.New("agent unreachable")
	}, slog.New(slog.DiscardHandler))
	var wg sync.WaitGroup
	r.spawn = wg.Go

	a, b := uuid.New(), uuid.New()
	r.Schedule(a)
	r.Schedule(b)
	<-started
	<-started
	r.Schedule(a)
	r.Schedule(a)
	r.Schedule(a)
	release <- struct{}{}
	release <- struct{}{}
	<-started
	close(release)
	wg.Wait()
	assert.Equal(t, map[uuid.UUID]int{a: 2, b: 1}, runs)

	// A finished node runs again on the next request.
	r.Schedule(b)
	wg.Wait()
	assert.Equal(t, 2, runs[b])
}

// A heartbeat whose gap began before the panel started is the panel's own
// outage: nothing was lost, so nothing is resent, though parked zones wake.
func TestHeartbeatAfterPanelRestartResyncsNothing(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.87", "", 0x87)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	agent := &hostingAgent{domains: map[string]bool{}}
	wiring := hostingWiring(t, db, agent)
	zone := seedClusterZone(t, db, primary, uniqueZoneName("panel-down"), "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	_, err := db.Exec(`UPDATE node_health SET received_at = NOW() - interval '1 hour', uptime_seconds = 500 WHERE node_id = $1`, primary)
	require.NoError(t, err)
	publishZone(t, db, h.r, zone)
	require.True(t, zoneParked(t, db, zone))

	var resyncs sync.WaitGroup
	wiring.Resync.spawn = resyncs.Go
	recoveries := 0
	svc := control.NewService(repo.NewNodeHealthRepo(db), repo.NewNodeEventRepo(db), nil, nil, slog.New(slog.DiscardHandler)).
		WithRecovery(h.r.staleAfter, time.Now(), func(id uuid.UUID) { recoveries++; wiring.Resync.Schedule(id) })
	_, err = svc.Heartbeat(ctx, &panelv1.HeartbeatRequest{NodeId: primary.String(), AgentVersion: "1.2.0",
		UptimeSeconds: 4100, Capabilities: []string{models.DNSClusterCapability}})
	require.NoError(t, err)
	resyncs.Wait()
	assert.Zero(t, recoveries)
	assert.Zero(t, agent.creates(), "no resync")
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneDue(t, db, zone), "the parked zone still wakes")
}

// Many nodes coming back at once never run more than the cap of resyncs
// together; the rest wait and all run.
func TestNodeResyncerBoundsConcurrency(t *testing.T) {
	const nodes = 3*nodeResyncParallel + 1
	var mu sync.Mutex
	running, peak, done := 0, 0, 0
	started := make(chan struct{}, nodes)
	gate := make(chan struct{})
	r := NewNodeResyncer(func(context.Context, uuid.UUID) error {
		mu.Lock()
		running++
		peak = max(peak, running)
		mu.Unlock()
		started <- struct{}{}
		<-gate
		mu.Lock()
		running--
		done++
		mu.Unlock()
		return nil
	}, slog.New(slog.DiscardHandler))
	var wg sync.WaitGroup
	r.spawn = wg.Go
	for range nodes {
		r.Schedule(uuid.New())
	}
	for range nodeResyncParallel {
		<-started
	}
	// The other runs are spawned and must stay queued while the cap is held.
	select {
	case <-started:
		t.Fatal("a resync started beyond the cap")
	case <-time.After(200 * time.Millisecond):
	}
	mu.Lock()
	assert.Equal(t, nodeResyncParallel, running, "the cap is reached and held")
	mu.Unlock()
	close(gate)
	wg.Wait()
	assert.Equal(t, nodes, done, "queued resyncs are not dropped")
	assert.Equal(t, nodeResyncParallel, peak)
}
