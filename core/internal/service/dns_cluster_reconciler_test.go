package service

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// seedReadyClusterNode adds a DNS node whose agent is current and meets
// every cluster prerequisite.
func seedReadyClusterNode(t *testing.T, db *sql.DB, ipv4, ipv6 string, pin byte) uuid.UUID {
	t.Helper()
	id := seedClusterNode(t, db, clusterNodeSeed{ipv4: ipv4, ipv6: ipv6, pin: seqBytes(pin)})
	_, err := db.Exec(`UPDATE nodes SET agent_url = 'bufnet://agent' WHERE id = $1`, id)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE node_dns_identity SET knot_version = '3.4.1', knot_tls = true, csm_tcp_in_allow = true,
		csm_firewall_active = true, csm_ipv6_filtering = true, state = 'ready', reported_at = NOW() WHERE node_id = $1`, id)
	require.NoError(t, err)
	setClusterHealth(t, db, id, "1.2.0", true)
	return id
}

func setClusterHealth(t *testing.T, db *sql.DB, id uuid.UUID, version string, capable bool) {
	t.Helper()
	caps := []string{}
	if capable {
		caps = append(caps, models.DNSClusterCapability)
	}
	_, err := db.Exec(`INSERT INTO node_health (node_id, received_at, agent_version, capabilities) VALUES ($1, NOW(), $2, $3)
		ON CONFLICT (node_id) DO UPDATE SET received_at = NOW(), agent_version = EXCLUDED.agent_version,
		capabilities = EXCLUDED.capabilities`, id, version, pq.Array(caps))
	require.NoError(t, err)
}

// publisherLog records publication steps in order across stubs.
type publisherLog struct {
	mu    sync.Mutex
	steps []string
	push  func(d *models.Domain) error
	probe func(server netip.AddrPort, zone string) error
}

func (p *publisherLog) add(step string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.steps = append(p.steps, step)
}

func (p *publisherLog) log() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.steps...)
}

func (p *publisherLog) PushDomainDNS(_ context.Context, d *models.Domain) error {
	p.add("push " + d.Name)
	if p.push != nil {
		return p.push(d)
	}
	return nil
}

type clusterHarness struct {
	db      *sql.DB
	r       *DNSClusterReconciler
	stubs   map[uuid.UUID]*clusterStub
	pub     *publisherLog
	mu      sync.Mutex
	member  ClusterMembership
	viewErr error
}

func newClusterHarness(t *testing.T, db *sql.DB, members ClusterMembership, nodes ...uuid.UUID) *clusterHarness {
	t.Helper()
	stubs, dial := startClusterAgents(t, nodes...)
	h := &clusterHarness{db: db, stubs: stubs, pub: &publisherLog{}, member: members}
	h.r = h.reconciler(dial)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM dns_cluster_node_state WHERE node_id = ANY($1)`, pq.Array(nodes))
	})
	return h
}

// reconciler builds a reconciler over the harness state; a second one
// stands in for another panel replica or a restarted process.
func (h *clusterHarness) reconciler(dial AgentDialer) *DNSClusterReconciler {
	pusher := NewApplyChangePusher(h.db, nil, nil)
	pusher.WithDialer(dial)
	r := NewDNSClusterReconciler(h.db, clusterTestKeyringStatic(), pusher, h.pub, time.Minute, nil)
	r.membership = func(context.Context, *sql.Tx) (ClusterMembership, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.member, h.viewErr
	}
	r.probe = func(_ context.Context, server netip.AddrPort, zone string) (string, []string, error) {
		h.pub.add(fmt.Sprintf("probe %s %s", zone, server.Addr()))
		if h.pub.probe != nil {
			if err := h.pub.probe(server, zone); err != nil {
				return "", nil, err
			}
		}
		return "ns1.example.com.", nil, nil
	}
	return r
}

func (h *clusterHarness) setMembers(m ClusterMembership) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.member = m
}

func clusterTestKeyringStatic() *crypto.Keyring {
	kr, err := crypto.NewKeyring(hex.EncodeToString([]byte("0123456789abcdef0123456789abcdef")), "")
	if err != nil {
		panic(err)
	}
	return kr
}

func clusterState(t *testing.T, db *sql.DB, id uuid.UUID) *repo.DNSClusterNodeState {
	t.Helper()
	st, err := repo.NewDNSClusterStateRepo(db, clusterTestKeyringStatic()).Get(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, st)
	return st
}

func makeDue(t *testing.T, db *sql.DB, ids ...uuid.UUID) {
	t.Helper()
	_, err := db.Exec(`UPDATE dns_cluster_node_state SET next_attempt_at = NOW() WHERE node_id = ANY($1)`, pq.Array(ids))
	require.NoError(t, err)
}

func twoPublishers(t *testing.T, db *sql.DB) (p1, p2 uuid.UUID, m ClusterMembership) {
	t.Helper()
	p1 = seedReadyClusterNode(t, db, "198.51.100.11", "", 0x41)
	p2 = seedReadyClusterNode(t, db, "198.51.100.12", "", 0x42)
	return p1, p2, ClusterMembership{Revision: 1, Active: []uuid.UUID{p1, p2}}
}

func TestDNSClusterRetryBackoff(t *testing.T) {
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60}
	for attempts, w := range want {
		assert.Equal(t, w*time.Second, clusterRetryDelay(attempts), "after %d failures", attempts)
	}
}

func TestDNSClusterInterruptedRetryResolvesBeforeReplacement(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return &agentv1.ApplyDNSClusterResponse{Generation: req.Generation,
				State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_FAILED}, nil
		}
	})
	require.NoError(t, h.r.ReconcileNode(t.Context(), p1))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			cancel() // The agent keeps working after the panel stops.
			return nil, status.Error(codes.Canceled, "panel stopped")
		}
		s.onResult = func(gen uint64, _ string) (*agentv1.ApplyDNSClusterResponse, error) {
			return &agentv1.ApplyDNSClusterResponse{Generation: gen,
				State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_IN_PROGRESS}, nil
		}
	})
	require.Error(t, h.r.ReconcileNode(ctx, p1))
	assert.Equal(t, repo.DNSClusterStateSending, clusterState(t, db, p1).LastState)
	h.setMembers(ClusterMembership{Revision: 2, Active: []uuid.UUID{p2}})
	require.NoError(t, h.r.ReconcileNode(t.Context(), p1))
	assert.Equal(t, int64(1), clusterState(t, db, p1).DesiredGeneration)
	assert.Len(t, h.stubs[p1].applied(), 2, "replacement must wait for the retry to settle")
	assert.Equal(t, []string{"1/"}, h.stubs[p1].resultCalls)
}

func TestDNSClusterOversizedSnapshotNeverDispatches(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	view, err := h.r.loadView(t.Context())
	require.NoError(t, err)
	view.Keys[p2] = repo.TSIGKey{Name: "test-key", Secret: seqBytes(1)}
	for i := range 16000 {
		view.Zones = append(view.Zones, ClusterZone{
			Name:          fmt.Sprintf("%d.%s.example.test", i, strings.Repeat(strings.Repeat("a", 60)+".", 3)+"a"),
			PrimaryNodeID: p2, Confirmed: true,
		})
	}
	require.NoError(t, h.r.Trigger(t.Context(), p1))
	require.NoError(t, h.r.state.FoldMarks(t.Context()))
	claim, err := h.r.state.Claim(t.Context(), p1, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	err = h.r.runClaim(t.Context(), claim, view, nil)
	require.ErrorIs(t, err, ErrDNSClusterCapacity)
	assert.Empty(t, h.stubs[p1].applied())
	st := clusterState(t, db, p1)
	assert.Zero(t, st.DesiredGeneration)
	assert.True(t, st.Dirty())
	assert.Contains(t, st.LastReason, ErrDNSClusterCapacity.Error())
}

func TestDNSClusterConflictPagesValidateProgress(t *testing.T) {
	for _, scenario := range []string{"repeated cursor", "wrong generation"} {
		t.Run(scenario, func(t *testing.T) {
			db := clusterTestDB(t)
			p1, p2, m := twoPublishers(t, db)
			h := newClusterHarness(t, db, m, p1, p2)
			calls := 0
			h.stubs[p1].set(func(s *clusterStub) {
				s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
					return &agentv1.ApplyDNSClusterResponse{Generation: req.Generation,
						State:         agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED_WITH_CONFLICTS,
						ConflictCount: 2, NextCursor: "next",
						Conflicts: []*agentv1.DNSClusterConflict{{Zone: "first.example.test"}}}, nil
				}
				s.onResult = func(gen uint64, _ string) (*agentv1.ApplyDNSClusterResponse, error) {
					calls++
					if calls > 3 {
						return nil, status.Error(codes.Unavailable, "stop broken pagination")
					}
					next := "next"
					if scenario == "wrong generation" {
						gen++
						next = ""
					}
					return &agentv1.ApplyDNSClusterResponse{Generation: gen,
						State:      agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED_WITH_CONFLICTS,
						NextCursor: next, Conflicts: []*agentv1.DNSClusterConflict{{Zone: "invalid.example.test"}}}, nil
				}
			})
			require.NoError(t, h.r.ReconcileNode(t.Context(), p1))
			assert.Equal(t, 1, calls, "invalid continuation must stop the read")
			st := clusterState(t, db, p1)
			assert.Equal(t, []repo.DNSClusterConflict{{Zone: "first.example.test"}}, st.Conflicts)
			assert.Equal(t, repo.DNSClusterStateConflicts, st.LastState)
			assert.Positive(t, st.Attempts)
		})
	}
}

// An agent that keeps sending new cursors must not hold the read, or the
// panel's memory, for as long as it likes.
func TestDNSClusterConflictPagesAreBounded(t *testing.T) {
	for name, tc := range map[string]struct {
		reason       string
		applyTimeout time.Duration
	}{
		"large pages": {strings.Repeat("x", 3<<20), time.Minute},
		"slow pages":  {"held elsewhere", 100 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			db := clusterTestDB(t)
			p1, p2, m := twoPublishers(t, db)
			h := newClusterHarness(t, db, m, p1, p2)
			h.r.applyTimeout = tc.applyTimeout
			var calls atomic.Int64
			page := func(gen uint64) *agentv1.ApplyDNSClusterResponse {
				return &agentv1.ApplyDNSClusterResponse{Generation: gen,
					State:         agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED_WITH_CONFLICTS,
					ConflictCount: 9, NextCursor: fmt.Sprint("c", calls.Add(1)),
					Conflicts: []*agentv1.DNSClusterConflict{{Zone: "a.example.test", Reason: tc.reason}}}
			}
			h.stubs[p1].set(func(s *clusterStub) {
				s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
					return page(req.GetGeneration()), nil
				}
				s.onResult = func(gen uint64, _ string) (*agentv1.ApplyDNSClusterResponse, error) {
					if calls.Load() > 20 && tc.applyTimeout == time.Minute {
						return nil, status.Error(codes.Unavailable, "stop endless pagination")
					}
					time.Sleep(10 * time.Millisecond)
					return page(gen), nil
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			require.NoError(t, h.r.ReconcileNode(ctx, p1))
			assert.Less(t, calls.Load(), int64(100))
			st := clusterState(t, db, p1)
			assert.Equal(t, repo.DNSClusterStateConflicts, st.LastState)
			assert.NotEmpty(t, st.Conflicts)
			assert.LessOrEqual(t, len(st.Conflicts)*len(tc.reason), maxClusterConflictBytes)
		})
	}
}

func TestDNSClusterBackoffSequenceStored(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return &agentv1.ApplyDNSClusterResponse{Generation: req.GetGeneration(),
				State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_FAILED, Reason: "knotc conf-commit failed", FailedZones: 2}, nil
		}
	})
	for i, want := range []int{1, 2, 4, 8, 16, 32, 60, 60} {
		require.NoError(t, h.r.ReconcileNode(t.Context(), p1))
		st := clusterState(t, db, p1)
		assert.Equal(t, repo.DNSClusterStateFailed, st.LastState)
		assert.Equal(t, int64(2), st.FailedZones)
		assert.InDelta(t, float64(time.Duration(want)*time.Second), float64(time.Until(st.NextAttemptAt)),
			float64(900*time.Millisecond), "attempt %d", i+1)
	}
	all := h.stubs[p1].applied()
	require.Len(t, all, 8)
	for _, raw := range all {
		assert.Equal(t, all[0], raw, "a failed generation resumes with the same bytes")
	}
	assert.Equal(t, int64(1), clusterState(t, db, p1).DesiredGeneration)
}

func TestDNSClusterTwoReplicasOneGeneration(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	release := make(chan struct{})
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			<-release
			resp := appliedResponse(req.GetGeneration())
			h.stubs[p1].keep(resp)
			return resp, nil
		}
	})
	_, dial := startClusterAgentsShared(h)
	other := h.reconciler(dial)
	require.NoError(t, h.r.Trigger(t.Context(), p1))
	require.NoError(t, h.r.state.FoldMarks(t.Context()))
	makeDue(t, db, p1)

	// Both replicas keep passing; other nodes in the database may be due
	// first, so neither is guaranteed to reach p1 on its first pass.
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, r := range []*DNSClusterReconciler{h.r, other} {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = r.Pass(t.Context())
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
	require.Eventually(t, func() bool { return len(h.stubs[p1].applied()) == 1 }, 10*time.Second, 10*time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	close(release)
	require.Eventually(t, func() bool {
		return clusterState(t, db, p1).LastState == repo.DNSClusterStateApplied
	}, 10*time.Second, 20*time.Millisecond)
	close(stop)
	wg.Wait()
	assert.Len(t, h.stubs[p1].applied(), 1)
	assert.Equal(t, 1, h.stubs[p1].maxInflight)
}

// startClusterAgentsShared returns a dialer onto the harness's existing
// stubs, for a second reconciler.
func startClusterAgentsShared(h *clusterHarness) (map[uuid.UUID]*clusterStub, AgentDialer) {
	return h.stubs, h.r.agent.dial
}

func TestDNSClusterCoalescesTriggers(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Len(t, h.stubs[p1].applied(), 1)

	// Ten changes within two seconds, each needing a new snapshot.
	start := time.Now()
	for i := range 10 {
		_, err := db.Exec(`UPDATE nodes SET ipv6_address = $2 WHERE id = $1`, p2, fmt.Sprintf("2001:db8::%x", 0x100+i))
		require.NoError(t, err)
		require.NoError(t, h.r.Trigger(ctx, p1))
		time.Sleep(150 * time.Millisecond)
	}
	// Pass until the burst went out, then keep passing a while: other nodes
	// in the database may be due at the same time.
	var sent time.Time
	for time.Since(start) < 15*time.Second && (sent.IsZero() || time.Since(sent) < time.Second) {
		_ = h.r.Pass(ctx)
		if sent.IsZero() && len(h.stubs[p1].applied()) > 1 {
			sent = time.Now()
		}
		time.Sleep(100 * time.Millisecond)
	}
	all := h.stubs[p1].applied()
	require.Len(t, all, 2, "one dispatch for the burst")
	assert.GreaterOrEqual(t, sent.Sub(start), 2*time.Second, "not before the coalescing window closed")
	assert.Equal(t, uint64(2), h.stubs[p1].request(t, 1).GetGeneration())
	assert.Contains(t, h.stubs[p1].request(t, 1).GetPublisherAddresses(), "2001:db8::109", "built after the last change")
}

func TestDNSClusterTriggerDuringRPCStaysDirty(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	entered, release := make(chan struct{}), make(chan struct{})
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			close(entered)
			<-release
			return appliedResponse(req.GetGeneration()), nil
		}
	})
	done := make(chan error, 1)
	go func() { done <- h.r.ReconcileNode(ctx, p1) }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("the worker stopped before sending: %v", err)
	}
	require.NoError(t, h.r.Trigger(ctx, p1))
	require.NoError(t, h.r.state.FoldMarks(ctx))
	close(release)
	require.NoError(t, <-done)
	st := clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
	assert.True(t, st.Dirty(), "the trigger that arrived during the call is kept")
}

func TestDNSClusterLeaseLossRejectsStaleCompletion(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	h.r.lease, h.r.leaseRefresh = 500*time.Millisecond, time.Hour // the lease lapses during the call

	var calls int
	var mu sync.Mutex
	entered, release := make(chan struct{}), make(chan struct{})
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			mu.Lock()
			calls++
			first := calls == 1
			mu.Unlock()
			resp := appliedResponse(req.GetGeneration())
			if first {
				close(entered)
				<-release
				return resp, nil
			}
			h.stubs[p1].keep(resp)
			return resp, nil
		}
	})
	stale := make(chan error, 1)
	go func() { stale <- h.r.ReconcileNode(ctx, p1) }()
	select {
	case <-entered:
	case err := <-stale:
		t.Fatalf("the first worker stopped before sending: %v", err)
	}
	time.Sleep(700 * time.Millisecond)

	other := h.reconciler(h.r.agent.dial)
	require.NoError(t, other.ReconcileNode(ctx, p1), "the expired lease is reclaimed")
	close(release)
	err := <-stale
	require.ErrorIs(t, err, repo.ErrDNSClusterLeaseLost)

	all := h.stubs[p1].applied()
	require.Len(t, all, 2)
	assert.Equal(t, all[0], all[1], "the reclaiming worker resends the same generation")
	st := clusterState(t, db, p1)
	assert.Equal(t, int64(1), st.DesiredGeneration)
	assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
}

func TestDNSClusterRestartResendsIdenticalBytes(t *testing.T) {
	t.Run("before send", func(t *testing.T) {
		db := clusterTestDB(t)
		p1, p2, m := twoPublishers(t, db)
		h := newClusterHarness(t, db, m, p1, p2)
		ctx := t.Context()
		// Persist the generation, then stop as if the process died.
		claim, err := h.r.state.Claim(ctx, p1, time.Minute)
		require.NoError(t, err)
		view, err := h.r.loadView(ctx)
		require.NoError(t, err)
		req, _, err := BuildNodeSnapshot(view, p1)
		require.NoError(t, err)
		persisted, err := h.r.saveNext(ctx, claim, req, nodeGate{prereqs: true})
		require.NoError(t, err)
		require.True(t, persisted)
		saved := clusterState(t, db, p1).DesiredRequest
		require.NoError(t, h.r.state.Release(ctx, claim))
		require.Empty(t, h.stubs[p1].applied())

		restarted := h.reconciler(h.r.agent.dial)
		require.NoError(t, restarted.ReconcileNode(ctx, p1))
		assert.Equal(t, []string{"1/"}, h.stubs[p1].resultCalls, "the outcome is read first")
		require.Len(t, h.stubs[p1].applied(), 1)
		assert.Equal(t, saved, h.stubs[p1].applied()[0])
		assert.Equal(t, repo.DNSClusterStateApplied, clusterState(t, db, p1).LastState)
	})
	t.Run("call never arrived", func(t *testing.T) {
		db := clusterTestDB(t)
		p1, p2, m := twoPublishers(t, db)
		h := newClusterHarness(t, db, m, p1, p2)
		ctx := t.Context()
		h.stubs[p1].set(func(s *clusterStub) {
			s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
				return nil, status.Error(codes.Unavailable, "connection reset")
			}
		})
		require.NoError(t, h.r.ReconcileNode(ctx, p1))
		assert.Equal(t, repo.DNSClusterStateInProgress, clusterState(t, db, p1).LastState)
		h.stubs[p1].set(func(s *clusterStub) { s.onApply = nil })

		restarted := h.reconciler(h.r.agent.dial)
		require.NoError(t, restarted.ReconcileNode(ctx, p1))
		all := h.stubs[p1].applied()
		require.Len(t, all, 2)
		assert.Equal(t, all[0], all[1])
		assert.Equal(t, repo.DNSClusterStateApplied, clusterState(t, db, p1).LastState)
	})
	t.Run("response lost", func(t *testing.T) {
		db := clusterTestDB(t)
		p1, p2, m := twoPublishers(t, db)
		h := newClusterHarness(t, db, m, p1, p2)
		ctx := t.Context()
		h.stubs[p1].set(func(s *clusterStub) {
			s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
				h.stubs[p1].keep(appliedResponse(req.GetGeneration()))
				return nil, status.Error(codes.DeadlineExceeded, "deadline exceeded")
			}
		})
		require.NoError(t, h.r.ReconcileNode(ctx, p1))
		assert.Equal(t, repo.DNSClusterStateInProgress, clusterState(t, db, p1).LastState)

		restarted := h.reconciler(h.r.agent.dial)
		require.NoError(t, restarted.ReconcileNode(ctx, p1))
		assert.Len(t, h.stubs[p1].applied(), 1, "the durable result settles it without a second apply")
		assert.Equal(t, repo.DNSClusterStateApplied, clusterState(t, db, p1).LastState)
	})
}

func TestDNSClusterUnknownResultRetriesThenSettles(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	inProgress := func(gen uint64) *agentv1.ApplyDNSClusterResponse {
		return &agentv1.ApplyDNSClusterResponse{Generation: gen, State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_IN_PROGRESS}
	}
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return inProgress(req.GetGeneration()), nil
		}
		s.onResult = func(gen uint64, _ string) (*agentv1.ApplyDNSClusterResponse, error) { return inProgress(gen), nil }
	})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st := clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateInProgress, st.LastState)
	assert.Equal(t, 2, st.Attempts)
	assert.Len(t, h.stubs[p1].applied(), 1, "an unknown outcome is read back, not applied again")

	h.stubs[p1].set(func(s *clusterStub) {
		s.onResult = func(gen uint64, _ string) (*agentv1.ApplyDNSClusterResponse, error) { return appliedResponse(gen), nil }
	})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st = clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
	assert.Equal(t, int64(1), st.AppliedGeneration)
	assert.Zero(t, st.Attempts)
}

func TestDNSClusterConflictsAreNotConverged(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	page := func(gen uint64, zone, next string) *agentv1.ApplyDNSClusterResponse {
		return &agentv1.ApplyDNSClusterResponse{Generation: gen,
			State:        agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED_WITH_CONFLICTS,
			AppliedZones: 3, ConflictCount: 2, Conflicts: []*agentv1.DNSClusterConflict{{Zone: zone, Reason: "local primary"}},
			NextCursor: next}
	}
	invalidOnce := true
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return page(req.GetGeneration(), "a.example.com", "c1"), nil
		}
		s.onResult = func(gen uint64, cursor string) (*agentv1.ApplyDNSClusterResponse, error) {
			switch {
			case cursor == "c1" && invalidOnce:
				invalidOnce = false // the agent restarted: cursors it signed before are void
				return nil, status.Error(codes.InvalidArgument, "invalid cursor")
			case cursor == "c1":
				return page(gen, "b.example.com", ""), nil
			default:
				return page(gen, "a.example.com", "c1"), nil
			}
		}
	})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st := clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateConflicts, st.LastState)
	assert.Equal(t, []repo.DNSClusterConflict{{Zone: "a.example.com", Reason: "local primary"}, {Zone: "b.example.com", Reason: "local primary"}}, st.Conflicts)
	assert.Equal(t, int64(2), st.ConflictCount)
	assert.Equal(t, int64(3), st.AppliedZones)
	assert.Equal(t, []string{"1/c1", "1/", "1/c1"}, h.stubs[p1].resultCalls)

	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	all := h.stubs[p1].applied()
	require.Len(t, all, 2, "pending conflicts keep the generation retrying")
	assert.Equal(t, all[0], all[1])
}

func TestDNSClusterGenerationNeverReused(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.21", "", 0x43)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	inProgress := func(gen uint64) *agentv1.ApplyDNSClusterResponse {
		return &agentv1.ApplyDNSClusterResponse{Generation: gen, State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_IN_PROGRESS}
	}
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return inProgress(req.GetGeneration()), nil
		}
		s.onResult = func(gen uint64, _ string) (*agentv1.ApplyDNSClusterResponse, error) { return inProgress(gen), nil }
	})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	first := clusterState(t, db, p1)

	// The inventory changes while generation 1's outcome is unknown.
	confirmClusterZone(t, db, seedClusterZone(t, db, primary, uniqueZoneName("gen"), "active"), 1, primary)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st := clusterState(t, db, p1)
	assert.Equal(t, int64(1), st.DesiredGeneration, "no new generation before the previous one settles")
	assert.Equal(t, first.DesiredDigest, st.DesiredDigest)
	assert.True(t, st.Dirty())
	assert.Len(t, h.stubs[p1].applied(), 1)

	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = nil
		s.onResult = func(gen uint64, _ string) (*agentv1.ApplyDNSClusterResponse, error) { return appliedResponse(gen), nil }
	})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st = clusterState(t, db, p1)
	assert.Equal(t, int64(2), st.DesiredGeneration)
	assert.NotEqual(t, first.DesiredDigest, st.DesiredDigest)
	require.Len(t, h.stubs[p1].applied(), 2)
	assert.Equal(t, uint64(2), h.stubs[p1].request(t, 1).GetGeneration())
	assert.Len(t, h.stubs[p1].request(t, 1).GetSecondaries(), 1)

	// Same content and a verified result is a no-op.
	require.NoError(t, h.r.Trigger(ctx, p1))
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	assert.Len(t, h.stubs[p1].applied(), 2)
	assert.False(t, clusterState(t, db, p1).Dirty())
}

func TestDNSClusterViewFailureSendsNothing(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	h.mu.Lock()
	h.viewErr = errors.New("read fleet nameservers: connection reset")
	h.mu.Unlock()
	require.NoError(t, h.r.Trigger(t.Context(), p1))
	require.NoError(t, h.r.ReconcileNode(t.Context(), p1))
	assert.Empty(t, h.stubs[p1].applied())
	st := clusterState(t, db, p1)
	assert.True(t, st.Dirty(), "work stays pending")
	assert.Equal(t, repo.DNSClusterStateWaiting, st.LastState)
	assert.Contains(t, st.LastReason, "connection reset")
	assert.Zero(t, st.DesiredGeneration)
}

// A wait recorded on an applied node ends once the rebuilt snapshot is
// the one it already holds. A stored outcome that still needs sending, or
// one the agent rejected, keeps its reason.
func TestDNSClusterConvergedNodeDropsWaitReason(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Equal(t, repo.DNSClusterStateApplied, clusterState(t, db, p1).LastState)

	h.mu.Lock()
	h.viewErr = errors.New("view unavailable")
	h.mu.Unlock()
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st := clusterState(t, db, p1)
	require.Equal(t, repo.DNSClusterStateApplied, st.LastState)
	require.Contains(t, st.LastReason, "view unavailable")
	require.Equal(t, 1, st.Attempts)

	h.mu.Lock()
	h.viewErr = nil
	h.mu.Unlock()
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st = clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
	assert.Empty(t, st.LastReason)
	assert.Zero(t, st.Attempts)
	var problem bool
	require.NoError(t, db.QueryRow(`SELECT problem_since IS NOT NULL FROM dns_cluster_node_state WHERE node_id = $1`, p1).Scan(&problem))
	assert.False(t, problem)
	assert.Len(t, h.stubs[p1].applied(), 1, "the held generation is not sent again")

	// A failed apply of the same content is retried and keeps the agent's reason.
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return &agentv1.ApplyDNSClusterResponse{Generation: req.GetGeneration(),
				State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_FAILED, Reason: "knotc conf-commit failed"}, nil
		}
	})
	_, err := db.Exec(`UPDATE dns_cluster_node_state SET last_state = 'failed', last_reason = 'knotc conf-commit failed',
		attempts = 2 WHERE node_id = $1`, p1)
	require.NoError(t, err)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st = clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateFailed, st.LastState)
	assert.Equal(t, "knotc conf-commit failed", st.LastReason)
	assert.Equal(t, 3, st.Attempts)
	assert.Len(t, h.stubs[p1].applied(), 2, "the stored generation is retried")

	// A rejection is not a wait: it keeps its state and reason.
	h.stubs[p1].set(func(s *clusterStub) { s.onApply = nil })
	_, err = db.Exec(`UPDATE dns_cluster_node_state SET last_state = 'rejected',
		last_reason = 'agent rejected the snapshot: bad zone', attempts = 0 WHERE node_id = $1`, p1)
	require.NoError(t, err)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st = clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateRejected, st.LastState)
	assert.Equal(t, "agent rejected the snapshot: bad zone", st.LastReason)
	assert.Len(t, h.stubs[p1].applied(), 2)
}

func TestClusterRepairWhileDegraded(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.31", "", 0x44)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	z1 := seedClusterZone(t, db, primary, uniqueZoneName("keep"), "active")
	confirmClusterZone(t, db, z1, 1, primary)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Len(t, h.stubs[p1].request(t, 0).GetSecondaries(), 1)

	// Enforcement fails on the publisher: it may lose access, not gain it.
	_, err := db.Exec(`UPDATE node_dns_identity SET csm_firewall_active = false WHERE node_id = $1`, p1)
	require.NoError(t, err)

	z2 := seedClusterZone(t, db, primary, uniqueZoneName("add"), "active")
	confirmClusterZone(t, db, z2, 1, primary)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	assert.Len(t, h.stubs[p1].applied(), 1, "expansion is refused")
	st := clusterState(t, db, p1)
	assert.Contains(t, st.LastReason, "CSM firewall is not enabled")
	assert.True(t, st.Dirty())

	// Revocation goes out: both zones leave.
	for _, z := range []uuid.UUID{z2, z1} {
		_, err := db.Exec(`DELETE FROM dns_zones WHERE id = $1`, z)
		require.NoError(t, err)
	}
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Len(t, h.stubs[p1].applied(), 2)
	assert.Empty(t, h.stubs[p1].request(t, 1).GetSecondaries())
	assert.Equal(t, uint64(2), h.stubs[p1].request(t, 1).GetGeneration())

	// Repair: the agent lost its state; the same bytes go out again.
	time.Sleep(10 * time.Millisecond)
	_, err = db.Exec(`UPDATE node_dns_identity SET applied_generation = 0, state = 'blocked', reported_at = NOW() WHERE node_id = $1`, p1)
	require.NoError(t, err)
	require.NoError(t, h.r.Trigger(ctx, p1))
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	all := h.stubs[p1].applied()
	require.Len(t, all, 3)
	assert.Equal(t, all[1], all[2])
}

func TestClusterIncompatibleRecovery(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unimplemented, "unknown method ApplyDNSCluster")
		}
		s.onResult = func(uint64, string) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unimplemented, "unknown method DNSClusterResult")
		}
	})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st := clusterState(t, db, p1)
	require.True(t, st.Incompatible)
	assert.Equal(t, "1.2.0", st.IncompatibleVersion)

	retry := func() {
		require.NoError(t, h.r.state.ReviveIncompatible(ctx))
		require.NoError(t, h.r.ReconcileNode(ctx, p1))
	}
	retry()
	setClusterHealth(t, db, p1, "1.2.0", true) // the same agent again
	retry()
	assert.Len(t, h.stubs[p1].applied(), 1, "no retry until a qualifying heartbeat")
	assert.True(t, clusterState(t, db, p1).Incompatible)

	h.stubs[p1].set(func(s *clusterStub) { s.onApply, s.onResult = nil, nil })
	setClusterHealth(t, db, p1, "1.2.1", true)
	retry()
	st = clusterState(t, db, p1)
	assert.False(t, st.Incompatible)
	assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
	all := h.stubs[p1].applied()
	require.Len(t, all, 2)
	assert.Equal(t, all[0], all[1])
}

// A snapshot an agent version rejected is sent again, byte for byte, once a
// heartbeat reports another version; the version that rejected it gets it
// only with new content.
func TestClusterRejectedRetriedAfterAgentUpgrade(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.InvalidArgument, "unknown field in snapshot")
		}
	})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st := clusterState(t, db, p1)
	require.Equal(t, repo.DNSClusterStateRejected, st.LastState)
	assert.False(t, st.Incompatible)
	assert.Equal(t, "1.2.0", st.IncompatibleVersion)

	retry := func() {
		require.NoError(t, h.r.state.ReviveIncompatible(ctx))
		require.NoError(t, h.r.ReconcileNode(ctx, p1))
	}
	retry()
	setClusterHealth(t, db, p1, "1.2.0", true) // the same agent again
	retry()
	// A wait keeps the version that rejected the snapshot.
	h.mu.Lock()
	h.viewErr = errors.New("view unavailable")
	h.mu.Unlock()
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	h.mu.Lock()
	h.viewErr = nil
	h.mu.Unlock()
	retry()
	assert.Len(t, h.stubs[p1].applied(), 1, "the version that rejected it is not asked again")
	st = clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateRejected, st.LastState)
	assert.Equal(t, "1.2.0", st.IncompatibleVersion)

	h.stubs[p1].set(func(s *clusterStub) { s.onApply = nil })
	setClusterHealth(t, db, p1, "1.2.1", true)
	require.NoError(t, h.r.state.ReviveIncompatible(ctx))
	st = clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateWaiting, st.LastState)
	assert.True(t, st.Dirty(), "the revived node is due work without a trigger")
	assert.Empty(t, st.IncompatibleVersion)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st = clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
	all := h.stubs[p1].applied()
	require.Len(t, all, 2)
	assert.Equal(t, all[0], all[1], "the stored generation is resent unchanged")
}

// settle runs reconcile passes, as the one-second worker loop does, until no
// node has work due. A pass claims at most clusterBatch due nodes, oldest
// first, and the shared test database keeps nodes other tests left behind:
// an all-nodes dirty mark still pending (a sweep, a stage step, a pin
// approval) makes every one of them due before a node this test revives.
// The predicate is the claim query's; a node backing off is not due.
func (h *clusterHarness) settle(t *testing.T) {
	t.Helper()
	for range 100 {
		require.NoError(t, h.r.Pass(t.Context()))
		var due bool
		require.NoError(t, h.db.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT 1 FROM dns_cluster_dirty_marks)
			OR EXISTS (SELECT 1 FROM dns_cluster_node_state s
			 WHERE NOT s.incompatible AND (s.dirty_revision > s.reconciled_revision
			       OR (s.desired_generation > 0 AND s.last_state NOT IN ('applied', 'rejected', 'idle')))
			   AND s.next_attempt_at <= NOW() AND (s.claim_expires_at IS NULL OR s.claim_expires_at <= NOW()))`).Scan(&due))
		if !due {
			return
		}
	}
	t.Fatal("DNS cluster work still due after 100 passes")
}

// Every rejecting version parks the snapshot again, including an agent
// without a version. Only a capable heartbeat from another version revives it.
func TestClusterRejectedUpgradeCanRejectAgain(t *testing.T) {
	for _, version := range []string{"1.2.0", ""} {
		t.Run("version="+version, func(t *testing.T) {
			db := clusterTestDB(t)
			p1, p2, m := twoPublishers(t, db)
			h := newClusterHarness(t, db, m, p1, p2)
			ctx := t.Context()
			setClusterHealth(t, db, p1, version, true)
			h.stubs[p1].set(func(s *clusterStub) {
				s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
					return nil, status.Error(codes.InvalidArgument, "invalid snapshot")
				}
			})
			require.NoError(t, h.r.ReconcileNode(ctx, p1))
			original := clusterState(t, db, p1)
			require.Equal(t, repo.DNSClusterStateRejected, original.LastState)
			assert.Equal(t, version, original.IncompatibleVersion)
			h.settle(t)
			require.Len(t, h.stubs[p1].applied(), 1, "the rejecting version stays parked")

			for i, upgraded := range []string{"1.2.1", "1.2.2"} {
				setClusterHealth(t, db, p1, upgraded, false)
				h.settle(t)
				require.Len(t, h.stubs[p1].applied(), i+1, "version alone cannot revive a node without support")

				setClusterHealth(t, db, p1, upgraded, true)
				h.settle(t)
				st := clusterState(t, db, p1)
				assert.Equal(t, repo.DNSClusterStateRejected, st.LastState)
				assert.Equal(t, upgraded, st.IncompatibleVersion)
				assert.Equal(t, original.DesiredGeneration, st.DesiredGeneration)
				all := h.stubs[p1].applied()
				require.Len(t, all, i+2, "the normal worker retries without a manual reconcile")
				assert.Equal(t, all[0], all[i+1], "every version receives the same stored request")

				h.settle(t)
				require.NoError(t, h.r.ReconcileNode(ctx, p1))
				assert.Len(t, h.stubs[p1].applied(), i+2, "the newly rejecting version stays parked")
			}
		})
	}
}

func TestDNSClusterSinglePublisherSendsNothing(t *testing.T) {
	db := clusterTestDB(t)
	p1 := seedReadyClusterNode(t, db, "198.51.100.51", "", 0x51)
	primary := seedReadyClusterNode(t, db, "203.0.113.51", "", 0x52)
	setClusterHealth(t, db, p1, "1.1.0", false) // old agent
	h := newClusterHarness(t, db, ClusterMembership{Revision: 1, Active: []uuid.UUID{p1}}, p1, primary)
	seedClusterZone(t, db, primary, uniqueZoneName("solo"), "active")
	ctx := t.Context()
	require.NoError(t, h.r.TriggerAll(ctx))
	require.NoError(t, h.r.state.FoldMarks(ctx))
	makeDue(t, db, p1, primary)
	require.NoError(t, h.r.Pass(ctx))
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	assert.Empty(t, h.stubs[p1].applied())
	assert.Empty(t, h.stubs[primary].applied())
	assert.Empty(t, h.stubs[p1].resultCalls)
	assert.Empty(t, h.pub.log(), "no publication without a second publisher")
	assert.False(t, clusterState(t, db, p1).Dirty())
}

func makeZoneDue(t *testing.T, db *sql.DB, zone uuid.UUID) {
	t.Helper()
	_, err := db.Exec(`UPDATE dns_zones SET publication_next_attempt_at = NOW() WHERE id = $1`, zone)
	require.NoError(t, err)
}

// publishZone makes zone due and runs publication passes until one has
// handled it, which always moves its next attempt. Other zones in the
// database may be due first, and a pass claims only a batch.
func publishZone(t *testing.T, db *sql.DB, r *DNSClusterReconciler, zone uuid.UUID) {
	t.Helper()
	var due time.Time
	require.NoError(t, db.QueryRow(`UPDATE dns_zones SET publication_next_attempt_at = NOW() WHERE id = $1
		RETURNING publication_next_attempt_at`, zone).Scan(&due))
	for range 500 {
		require.NoError(t, r.publishDue(t.Context()))
		var handled bool
		require.NoError(t, db.QueryRow(`SELECT publication_next_attempt_at <> $2 FROM dns_zones WHERE id = $1`, zone, due).Scan(&handled))
		if handled {
			return
		}
	}
	t.Fatalf("zone %s was never handled", zone)
}

type zonePublication struct {
	confirmed  bool
	revision   sql.NullInt64
	node       uuid.NullUUID
	lastError  string
	waitReason string
}

func readZonePublication(t *testing.T, db *sql.DB, zone uuid.UUID) zonePublication {
	t.Helper()
	var p zonePublication
	require.NoError(t, db.QueryRow(`SELECT primary_confirmed_at IS NOT NULL, primary_confirmed_revision,
		primary_confirmed_node_id, publication_last_error, publication_wait_reason FROM dns_zones WHERE id = $1`, zone).
		Scan(&p.confirmed, &p.revision, &p.node, &p.lastError, &p.waitReason))
	return p
}

func TestPrimaryPublicationBarrier(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.61", "2001:db8::61", 0x61)
	elsewhere := seedReadyClusterNode(t, db, "203.0.113.62", "", 0x62)
	h := newClusterHarness(t, db, m, p1, p2, primary, elsewhere)
	ctx := t.Context()
	name := uniqueZoneName("pub")
	zone := seedClusterZone(t, db, primary, name, "active")
	var serial int64
	require.NoError(t, db.QueryRow(`SELECT serial FROM dns_zones WHERE id = $1`, zone).Scan(&serial))

	publish := func() zonePublication {
		t.Helper()
		publishZone(t, db, h.r, zone)
		return readZonePublication(t, db, zone)
	}

	// Before the primary applied its publisher permissions nothing is
	// pushed, and waiting is not counted as a failure.
	got := publish()
	assert.False(t, got.confirmed)
	assert.Empty(t, got.lastError)
	assert.Contains(t, got.waitReason, "waiting for primary "+primary.String())
	assert.True(t, zoneParked(t, db, zone))
	assert.Zero(t, publicationAttempts(t, db, zone))
	assert.Empty(t, h.pub.log())

	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	require.NotNil(t, h.stubs[primary].request(t, 0).GetPrimary(), "the primary's snapshot carries its role")
	h.pub.add("apply " + primary.String())

	t.Run("push not applied", func(t *testing.T) {
		h.pub.push = func(*models.Domain) error { return fmt.Errorf("%w: agent rejected provisioning", ErrAgentPush) }
		defer func() { h.pub.push = nil }()
		got := publish()
		assert.False(t, got.confirmed)
		assert.Contains(t, got.lastError, "did not apply the zone")
	})
	t.Run("answer not authoritative", func(t *testing.T) {
		h.pub.probe = func(server netip.AddrPort, _ string) error {
			if server.Addr().Is6() {
				return errors.New("answer is not authoritative")
			}
			return nil
		}
		defer func() { h.pub.probe = nil }()
		got := publish()
		assert.False(t, got.confirmed, "every primary address must answer")
		assert.Contains(t, got.lastError, "not authoritative")
	})
	t.Run("revision moved during the push", func(t *testing.T) {
		h.pub.push = func(*models.Domain) error {
			_, err := db.Exec(`UPDATE dns_zones SET serial = serial + 1 WHERE id = $1`, zone)
			return err
		}
		defer func() { h.pub.push = nil }()
		assert.False(t, publish().confirmed)
		serial++
	})
	t.Run("zone moved to another node", func(t *testing.T) {
		h.pub.push = func(d *models.Domain) error {
			_, err := db.Exec(`UPDATE accounts SET node_id = $2 WHERE id = $1`, d.AccountID, elsewhere)
			return err
		}
		got := publish()
		h.pub.push = nil
		assert.False(t, got.confirmed)
		_, err := db.Exec(`UPDATE accounts a SET node_id = $2 FROM domains d, dns_zones z
			WHERE z.id = $1 AND d.id = z.domain_id AND a.id = d.account_id`, zone, primary)
		require.NoError(t, err)
	})
	for _, p := range []uuid.UUID{p1, p2} {
		for _, req := range h.stubs[p].applied() {
			assert.NotContains(t, string(req), name, "no publisher saw the zone before confirmation")
		}
	}

	before := len(h.pub.log())
	got = publish()
	require.True(t, got.confirmed)
	assert.Equal(t, serial, got.revision.Int64)
	assert.Equal(t, primary, got.node.UUID)
	assert.Empty(t, got.lastError)
	assert.Equal(t, []string{"push " + name, "probe " + name + " 203.0.113.61", "probe " + name + " 2001:db8::61"},
		h.pub.log()[before:])

	// The confirmation marked the publishers in its own transaction.
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	secondaries := h.stubs[p1].request(t, len(h.stubs[p1].applied())-1).GetSecondaries()
	assert.True(t, slices.ContainsFunc(secondaries, func(s *agentv1.DNSClusterSecondaryZone) bool { return s.GetZone() == name }))
	assert.True(t, bytes.Contains(h.stubs[p1].applied()[len(h.stubs[p1].applied())-1], []byte(name)))
}

// A zone committed with no in-memory event, or existing before the
// cluster formed, is published by a fresh process from durable state and
// confirmed only by a live push and probe.
func TestPrimaryPublicationBackfill(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.71", "", 0x71)
	h := newClusterHarness(t, db, ClusterMembership{Revision: 1, Active: []uuid.UUID{p1}}, p1, p2, primary)
	ctx := t.Context()
	name := uniqueZoneName("backfill")
	zone := seedClusterZone(t, db, primary, name, "active")

	makeZoneDue(t, db, zone)
	require.NoError(t, h.r.publishDue(ctx))
	assert.False(t, readZonePublication(t, db, zone).confirmed, "nothing publishes while standalone")
	assert.True(t, zoneDue(t, db, zone), "and nothing is claimed")
	assert.Empty(t, h.pub.log())

	h.setMembers(m)
	restarted := h.reconciler(h.r.agent.dial)
	require.NoError(t, restarted.ReconcileNode(ctx, primary))
	publishZone(t, db, restarted, zone)
	got := readZonePublication(t, db, zone)
	require.True(t, got.confirmed)
	assert.Equal(t, []string{"push " + name, "probe " + name + " 203.0.113.71"}, h.pub.log())
}

type changeStub struct {
	agentv1.UnimplementedProvisioningServiceServer
	mu      sync.Mutex
	changes int
	result  *agentv1.ChangeResult
}

func (s *changeStub) ApplyChange(context.Context, *agentv1.ChangeRequest) (*agentv1.ChangeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes++
	if s.result != nil {
		return s.result, nil
	}
	return &agentv1.ChangeResult{Success: true}, nil
}

// PushDomainDNS counts only an applied change: a transport success with
// a rejected change is an error.
func TestPushDomainDNSReportsRejection(t *testing.T) {
	db := clusterTestDB(t)
	node := seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.90"})
	_, err := db.Exec(`UPDATE nodes SET agent_url = 'bufnet://agent' WHERE id = $1`, node)
	require.NoError(t, err)
	d := seedClusterDomain(t, db, node, uniqueZoneName("push"), "active")
	_, err = db.Exec(`INSERT INTO dns_zones (domain_id) VALUES ($1)`, d.ID)
	require.NoError(t, err)

	stub := &changeStub{}
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	agentv1.RegisterProvisioningServiceServer(srv, stub)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	pusher := NewApplyChangePusher(db, nil, nil)
	pusher.WithDialer(func(uuid.UUID, string) (*agentclient.Client, error) {
		conn, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	})
	hooks := NewAgentPushHooks(pusher, db, clusterTestKeyringStatic(), nil)

	require.NoError(t, hooks.PushDomainDNS(t.Context(), d))
	stub.mu.Lock()
	assert.Equal(t, 1, stub.changes)
	stub.result = &agentv1.ChangeResult{Success: false, Message: "tenant not found"}
	stub.mu.Unlock()
	require.ErrorIs(t, hooks.PushDomainDNS(t.Context(), d), ErrAgentPush)
}

// A node the panel sent a snapshot to stays a target after it leaves,
// even if its agent never reported a generation, and gets an empty
// withdrawal snapshot until that is applied.
func TestDNSClusterWithdrawnNodeGetsCleanup(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.NotEmpty(t, h.stubs[p1].request(t, 0).GetLocalAddresses())

	h.setMembers(ClusterMembership{Revision: 2, Active: []uuid.UUID{p2}})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Len(t, h.stubs[p1].applied(), 2)
	cleanup := h.stubs[p1].request(t, 1)
	assert.Equal(t, uint64(2), cleanup.GetGeneration())
	assert.Empty(t, cleanup.GetPeers())
	assert.Empty(t, cleanup.GetLocalAddresses())
	assert.Nil(t, cleanup.GetPrimary())

	// Applied and acknowledged: nothing more is sent.
	_, err := db.Exec(`UPDATE node_dns_identity SET applied_generation = 2, desired_generation = 2, state = 'standalone',
		reported_at = NOW() + interval '1 second' WHERE node_id = $1`, p1)
	require.NoError(t, err)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	assert.Len(t, h.stubs[p1].applied(), 2)
}

func TestDNSClusterGenerationExhaustion(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	_, err := db.Exec(`UPDATE node_dns_identity SET desired_generation = $2 WHERE node_id = $1`, p1, int64(math.MaxInt64))
	require.NoError(t, err)
	err = h.r.ReconcileNode(t.Context(), p1)
	require.ErrorIs(t, err, ErrDNSClusterGenerationExhausted)
	assert.Empty(t, h.stubs[p1].applied())
	st := clusterState(t, db, p1)
	assert.Contains(t, st.LastReason, "exhausted")
	assert.Zero(t, st.DesiredGeneration)
}

func publicationAttempts(t *testing.T, db *sql.DB, zone uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT publication_attempts FROM dns_zones WHERE id = $1`, zone).Scan(&n))
	return n
}

func zoneDue(t *testing.T, db *sql.DB, zone uuid.UUID) bool {
	t.Helper()
	var due bool
	require.NoError(t, db.QueryRow(`SELECT publication_next_attempt_at <= NOW() FROM dns_zones WHERE id = $1`, zone).Scan(&due))
	return due
}

func zoneParked(t *testing.T, db *sql.DB, zone uuid.UUID) bool {
	t.Helper()
	var parked bool
	require.NoError(t, db.QueryRow(`SELECT publication_next_attempt_at = 'infinity' FROM dns_zones WHERE id = $1`, zone).Scan(&parked))
	return parked
}

// A claim whose lease ran out before its turn, or during a call, sends
// nothing more to the agent.
func TestDNSClusterStaleClaimDispatchesNothing(t *testing.T) {
	t.Run("queued past its lease", func(t *testing.T) {
		db := clusterTestDB(t)
		p1, p2, m := twoPublishers(t, db)
		h := newClusterHarness(t, db, m, p1, p2)
		ctx := t.Context()
		// A failed generation is resent as is, only while its claim is held.
		h.stubs[p1].set(func(s *clusterStub) {
			s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
				return &agentv1.ApplyDNSClusterResponse{Generation: req.GetGeneration(),
					State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_FAILED, Reason: "conf-commit failed"}, nil
			}
		})
		require.NoError(t, h.r.ReconcileNode(ctx, p1))
		require.Len(t, h.stubs[p1].applied(), 1)
		stale, err := h.r.state.Claim(ctx, p1, 300*time.Millisecond)
		require.NoError(t, err)
		require.NotNil(t, stale)
		time.Sleep(400 * time.Millisecond)
		other, err := h.r.state.Claim(ctx, p1, time.Minute)
		require.NoError(t, err)
		require.NotNil(t, other, "another replica took the node over")

		err = h.r.reconcile(ctx, []repo.DNSClusterClaim{*stale})
		require.ErrorIs(t, err, repo.ErrDNSClusterLeaseLost)
		assert.Len(t, h.stubs[p1].applied(), 1, "the stale claim resent nothing")
		assert.Empty(t, h.stubs[p1].resultCalls)
	})
	t.Run("lease lapses before the resend", func(t *testing.T) {
		db := clusterTestDB(t)
		p1, p2, m := twoPublishers(t, db)
		h := newClusterHarness(t, db, m, p1, p2)
		ctx := t.Context()
		claim, err := h.r.state.Claim(ctx, p1, time.Minute)
		require.NoError(t, err)
		view, err := h.r.loadView(ctx)
		require.NoError(t, err)
		req, _, err := BuildNodeSnapshot(view, p1)
		require.NoError(t, err)
		persisted, err := h.r.saveNext(ctx, claim, req, nodeGate{prereqs: true})
		require.NoError(t, err)
		require.True(t, persisted)
		require.NoError(t, h.r.state.Release(ctx, claim))

		h.r.lease, h.r.leaseRefresh = 500*time.Millisecond, time.Hour
		h.stubs[p1].set(func(s *clusterStub) {
			s.onResult = func(uint64, string) (*agentv1.ApplyDNSClusterResponse, error) {
				time.Sleep(700 * time.Millisecond)
				return nil, status.Error(codes.NotFound, "unknown generation")
			}
		})
		err = h.r.ReconcileNode(ctx, p1)
		require.ErrorIs(t, err, repo.ErrDNSClusterLeaseLost)
		assert.Len(t, h.stubs[p1].resultCalls, 1)
		assert.Empty(t, h.stubs[p1].applied(), "no apply after the lease ran out")
	})
}

// Other nodes' dirtiness never holds back publication: confirming one zone
// marks every node, yet the next zone publishes at once. A primary whose
// applied publishers differ from the current ones waits without failing.
func TestPrimaryPublicationIgnoresUnrelatedDirtiness(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.81", "", 0x81)
	p3 := seedReadyClusterNode(t, db, "198.51.100.83", "", 0x83)
	h := newClusterHarness(t, db, m, p1, p2, primary, p3)
	ctx := t.Context()
	a := seedClusterZone(t, db, primary, uniqueZoneName("first"), "active")
	b := seedClusterZone(t, db, primary, uniqueZoneName("second"), "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	// b waits until a is confirmed, so the two are judged in separate passes.
	_, err := db.Exec(`UPDATE dns_zones SET publication_next_attempt_at = 'infinity' WHERE id = $1`, b)
	require.NoError(t, err)

	publishZone(t, db, h.r, a)
	require.True(t, readZonePublication(t, db, a).confirmed)
	require.NoError(t, h.r.state.FoldMarks(ctx))
	require.True(t, clusterState(t, db, primary).Dirty(), "the confirmation marked every node")
	// A newer generation pending on the primary does not withdraw the
	// permissions it already applied.
	_, err = db.Exec(`UPDATE dns_cluster_node_state SET desired_generation = desired_generation + 1,
		last_state = 'sending' WHERE node_id = $1`, primary)
	require.NoError(t, err)

	require.False(t, readZonePublication(t, db, b).confirmed)
	publishZone(t, db, h.r, b)
	got := readZonePublication(t, db, b)
	assert.True(t, got.confirmed)
	assert.Zero(t, publicationAttempts(t, db, b))

	// A third publisher: the primary has not applied permissions for it.
	h.setMembers(ClusterMembership{Revision: 2, Active: []uuid.UUID{p1, p2, p3}})
	c := seedClusterZone(t, db, primary, uniqueZoneName("third"), "active")
	before := len(h.pub.log())
	publishZone(t, db, h.r, c)
	got = readZonePublication(t, db, c)
	assert.False(t, got.confirmed)
	assert.Empty(t, got.lastError)
	assert.Zero(t, publicationAttempts(t, db, c))
	assert.Len(t, h.pub.log(), before, "nothing pushed")
	assert.Contains(t, got.waitReason, "waiting for primary")
	assert.True(t, zoneParked(t, db, c))

	// The primary's apply wakes its parked zones.
	_, err = db.Exec(`UPDATE dns_cluster_node_state SET desired_generation = applied_generation,
		last_state = 'applied' WHERE node_id = $1`, primary)
	require.NoError(t, err)
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneDue(t, db, c), "woken by the primary's apply")
	publishZone(t, db, h.r, c)
	got = readZonePublication(t, db, c)
	assert.True(t, got.confirmed)
	assert.Empty(t, got.waitReason)
}

// The expansion gate compares with what the agent applied, not with a
// desired generation it never applied.
func TestClusterExpansionGateUsesAppliedSnapshot(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.91", "", 0x91)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	z1 := seedClusterZone(t, db, primary, uniqueZoneName("one"), "active")
	confirmClusterZone(t, db, z1, 1, primary)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Len(t, h.stubs[p1].request(t, 0).GetSecondaries(), 1)

	// Generation 2 adds a zone and fails to apply.
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return &agentv1.ApplyDNSClusterResponse{Generation: req.GetGeneration(),
				State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_FAILED, Reason: "conf-commit failed"}, nil
		}
	})
	z2 := seedClusterZone(t, db, primary, uniqueZoneName("two"), "active")
	confirmClusterZone(t, db, z2, 1, primary)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Len(t, h.stubs[p1].applied(), 2)
	require.Equal(t, repo.DNSClusterStateFailed, clusterState(t, db, p1).LastState)

	_, err := db.Exec(`UPDATE node_dns_identity SET csm_firewall_active = false WHERE node_id = $1`, p1)
	require.NoError(t, err)
	h.stubs[p1].set(func(s *clusterStub) { s.onApply = nil })

	// The failed generation is not resent while it would add access.
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	assert.Len(t, h.stubs[p1].applied(), 2)
	st := clusterState(t, db, p1)
	assert.Contains(t, st.LastReason, "CSM firewall is not enabled")
	assert.Equal(t, int64(1), st.AppliedGeneration)

	// New content that is a subset of the failed generation still adds
	// access over what was applied.
	_, err = db.Exec(`DELETE FROM dns_zones WHERE id = $1`, z1)
	require.NoError(t, err)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	assert.Len(t, h.stubs[p1].applied(), 2)
	assert.Equal(t, int64(2), clusterState(t, db, p1).DesiredGeneration)

	// Enforcement back: the current content goes out.
	_, err = db.Exec(`UPDATE node_dns_identity SET csm_firewall_active = true WHERE node_id = $1`, p1)
	require.NoError(t, err)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Len(t, h.stubs[p1].applied(), 3)
	last := h.stubs[p1].request(t, 2)
	assert.Equal(t, uint64(3), last.GetGeneration())
	require.Len(t, last.GetSecondaries(), 1)
}

// Zones with nothing to publish leave the claim's candidate range and come
// back when their revision, owner or primary's DNS setting changes.
func TestPrimaryPublicationParksIdleZones(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.101", "", 0xa1)
	off := seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.102", dnsOff: true})
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	zone := seedClusterZone(t, db, primary, uniqueZoneName("park"), "active")
	dark := seedClusterZone(t, db, off, uniqueZoneName("dark"), "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))

	publishZone(t, db, h.r, zone)
	require.True(t, readZonePublication(t, db, zone).confirmed)
	assert.True(t, zoneParked(t, db, zone), "a confirmed zone is out of the candidate range")

	publishZone(t, db, h.r, dark)
	assert.True(t, zoneParked(t, db, dark), "a zone without a DNS primary is out of the candidate range")
	assert.NotEmpty(t, readZonePublication(t, db, dark).waitReason)
	assert.Zero(t, publicationAttempts(t, db, dark))

	_, err := db.Exec(`UPDATE dns_zones SET serial = serial + 1 WHERE id = $1`, zone)
	require.NoError(t, err)
	assert.True(t, zoneDue(t, db, zone), "a new revision is due")
	publishZone(t, db, h.r, zone)
	assert.True(t, zoneParked(t, db, zone))

	_, err = db.Exec(`UPDATE nodes SET dns_enabled = true WHERE id = $1`, off)
	require.NoError(t, err)
	assert.True(t, zoneParked(t, db, dark), "the change itself locks no zone")
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneDue(t, db, dark), "turning DNS on makes its zones due")

	_, err = db.Exec(`UPDATE accounts a SET node_id = $2 FROM domains d, dns_zones z
		WHERE z.id = $1 AND d.id = z.domain_id AND a.id = d.account_id`, zone, off)
	require.NoError(t, err)
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneDue(t, db, zone), "a new owner is due")
}

// A primary that is not ready parks all its zones at once with the reason,
// so they never hold the claim for other zones; the sweep un-parks any
// zone a lost wake left parked.
func TestPrimaryPublicationParksWaitingZonesTogether(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.111", "", 0xb1)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	zones := []uuid.UUID{
		seedClusterZone(t, db, primary, uniqueZoneName("w1"), "active"),
		seedClusterZone(t, db, primary, uniqueZoneName("w2"), "active"),
		seedClusterZone(t, db, primary, uniqueZoneName("w3"), "active"),
	}
	publishZone(t, db, h.r, zones[0])
	for _, z := range zones {
		got := readZonePublication(t, db, z)
		assert.True(t, zoneParked(t, db, z), "every zone of the primary is parked")
		assert.Contains(t, got.waitReason, "waiting for primary "+primary.String())
		assert.Empty(t, got.lastError)
		assert.Zero(t, publicationAttempts(t, db, z))
	}
	assert.Empty(t, h.pub.log())

	// A wake lost: the sweep un-parks zones not verified on a DNS owner.
	require.NoError(t, h.r.state.SweepPublications(ctx))
	for _, z := range zones {
		assert.True(t, zoneDue(t, db, z))
	}
}

// Confirm locks the zone and its owner: an account move in flight
// is waited for and seen, and the zone is not recorded on the old node.
func TestConfirmPublicationSeesOwnerChange(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.121", "", 0xc1)
	other := seedReadyClusterNode(t, db, "203.0.113.122", "", 0xc2)
	h := newClusterHarness(t, db, m, p1, p2, primary, other)
	ctx := t.Context()
	zone := seedClusterZone(t, db, primary, uniqueZoneName("move"), "active")
	var serial int64
	require.NoError(t, db.QueryRow(`SELECT serial FROM dns_zones WHERE id = $1`, zone).Scan(&serial))

	move, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer move.Rollback() //nolint:errcheck
	_, err = move.Exec(`SELECT id FROM dns_zones WHERE id = $1 FOR UPDATE`, zone)
	require.NoError(t, err)
	_, err = move.Exec(`UPDATE accounts a SET node_id = $2 FROM domains d, dns_zones z
		WHERE z.id = $1 AND d.id = z.domain_id AND a.id = d.account_id`, zone, other)
	require.NoError(t, err)

	done := make(chan bool, 1)
	go func() {
		ok, err := h.r.confirmPublication(ctx, zone, serial, primary)
		assert.NoError(t, err)
		done <- ok
	}()
	select {
	case <-done:
		t.Fatal("confirm did not wait for the owner change")
	case <-time.After(300 * time.Millisecond):
	}
	require.NoError(t, move.Commit())
	assert.False(t, <-done, "the zone now belongs to another node")
	got := readZonePublication(t, db, zone)
	assert.False(t, got.confirmed)
	assert.False(t, zoneParked(t, db, zone))

	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneDue(t, db, zone))
}

// A claim skips a zone whose owner is being changed, and judges it on the
// new owner once the change committed.
func TestClaimPublicationSkipsOwnerChangeInFlight(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.131", "", 0xd1)
	off := seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.132", dnsOff: true})
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	zone := seedClusterZone(t, db, primary, uniqueZoneName("skip"), "active")
	confirmClusterZone(t, db, zone, 1, primary)
	_, err := db.Exec(`UPDATE dns_zones SET serial = 1, publication_next_attempt_at = NOW() WHERE id = $1`, zone)
	require.NoError(t, err)

	move, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer move.Rollback() //nolint:errcheck
	_, err = move.Exec(`UPDATE accounts a SET node_id = $2 FROM domains d, dns_zones z
		WHERE z.id = $1 AND d.id = z.domain_id AND a.id = d.account_id`, zone, off)
	require.NoError(t, err)

	_, err = h.r.state.ClaimDuePublications(ctx, time.Minute, 100000)
	require.NoError(t, err)
	assert.True(t, zoneDue(t, db, zone), "not parked as verified on the node it is leaving")
	require.NoError(t, move.Commit())

	claims, err := h.r.state.ClaimDuePublications(ctx, time.Minute, 100000)
	require.NoError(t, err)
	for _, c := range claims {
		assert.NotEqual(t, zone, c.ZoneID, "the new owner serves no DNS")
	}
	assert.True(t, zoneParked(t, db, zone))
	assert.NotEmpty(t, readZonePublication(t, db, zone).waitReason)
}

func waitsForPrimary(t *testing.T, db *sql.DB, zone uuid.UUID) bool {
	t.Helper()
	var waits bool
	require.NoError(t, db.QueryRow(`SELECT publication_waits_primary FROM dns_zones WHERE id = $1`, zone).Scan(&waits))
	return waits
}

// Topology A: a publisher that also hosts accounts applies a new snapshot
// after every first confirmation. That apply wakes only zones waiting for
// it, never its verified zones; an owner change and a fleet change wake
// what they name.
func TestPublicationWakesByKind(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.141", "", 0xe1)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()

	// p1 hosts a verified zone.
	verified := seedClusterZone(t, db, p1, uniqueZoneName("hosted"), "active")
	confirmClusterZone(t, db, verified, 1, p1)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	_, err := db.Exec(`UPDATE dns_zones SET publication_next_attempt_at = 'infinity' WHERE id = $1`, verified)
	require.NoError(t, err)

	// The primary has not applied its role yet: its zone parks, waiting.
	waiting := seedClusterZone(t, db, primary, uniqueZoneName("waiting"), "active")
	publishZone(t, db, h.r, waiting)
	require.True(t, zoneParked(t, db, waiting))
	require.True(t, waitsForPrimary(t, db, waiting))
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))

	// p1 applies a new generation (a new secondary): its verified zone stays parked.
	other := seedClusterZone(t, db, p2, uniqueZoneName("p2zone"), "active")
	confirmClusterZone(t, db, other, 1, p2)
	before := clusterState(t, db, p1).AppliedGeneration
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Greater(t, clusterState(t, db, p1).AppliedGeneration, before)
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneParked(t, db, verified), "a publisher's apply does not wake its verified zones")
	assert.True(t, zoneParked(t, db, waiting), "nor another primary's waiting zones")

	// The waiting zone's primary applies: it wakes.
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneDue(t, db, waiting))
	assert.True(t, zoneParked(t, db, verified))

	// A fleet change written to the setting wakes every waiting zone only.
	_, err = db.Exec(`UPDATE dns_zones SET publication_next_attempt_at = 'infinity', publication_waits_primary = true
		WHERE id = $1`, waiting)
	require.NoError(t, err)
	useClusterFleet(t, db, 77, p1, p2)
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneDue(t, db, waiting), "the fleet change wakes waiting zones")
	assert.True(t, zoneParked(t, db, verified), "and leaves verified zones parked")
}

// A primary that applied something after it was judged not ready is not
// parked on that stale judgement.
func TestParkForPrimaryChecksAppliedGeneration(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.151", "", 0xf1)
	p3 := seedReadyClusterNode(t, db, "198.51.100.153", "", 0xf3)
	h := newClusterHarness(t, db, m, p1, p2, primary, p3)
	ctx := t.Context()
	zone := seedClusterZone(t, db, primary, uniqueZoneName("guard"), "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))

	// Judged not ready for a third publisher at the current applied
	// generation; then the primary applies.
	ready, judged, err := h.r.primaryReady(ctx, primary, ClusterMembership{Active: []uuid.UUID{p1, p2, p3}})
	require.NoError(t, err)
	require.False(t, ready)
	_, err = db.Exec(`UPDATE dns_cluster_node_state SET applied_generation = applied_generation + 1 WHERE node_id = $1`, primary)
	require.NoError(t, err)

	parked, err := h.r.state.ParkForPrimary(ctx, primary, judged, "waiting")
	require.NoError(t, err)
	assert.False(t, parked)
	assert.False(t, zoneParked(t, db, zone))

	parked, err = h.r.state.ParkForPrimary(ctx, primary, judged+1, "waiting")
	require.NoError(t, err)
	assert.True(t, parked)
	assert.True(t, zoneParked(t, db, zone))
	assert.True(t, waitsForPrimary(t, db, zone))
}

// A confirmation committed between the claim's view and dispatch (a
// backfill) is saved from the latest consistent view after rechecking
// it under the fleet lock, without counting a failed attempt.
func TestDNSClusterConfirmationRacingDispatchIsSaved(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.81", "", 0x81)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	confirmClusterZone(t, db, seedClusterZone(t, db, primary, uniqueZoneName("old"), "active"), 1, primary)
	require.NoError(t, h.r.Trigger(ctx, p1))
	require.NoError(t, h.r.state.FoldMarks(ctx))
	claim, err := h.r.state.Claim(ctx, p1, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	view, err := h.r.loadView(ctx)
	require.NoError(t, err)

	name := uniqueZoneName("race")
	confirmClusterZone(t, db, seedClusterZone(t, db, primary, name, "active"), 1, primary)
	require.NoError(t, h.r.runClaim(ctx, claim, view, nil))

	st := clusterState(t, db, p1)
	assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
	assert.Zero(t, st.Attempts)
	require.Len(t, h.stubs[p1].applied(), 1)
	assert.True(t, slices.ContainsFunc(h.stubs[p1].request(t, 0).GetSecondaries(), func(s *agentv1.DNSClusterSecondaryZone) bool {
		return s.GetZone() == name
	}), "the latest snapshot checked under the lock went out")
}

// The zones of a primary whose agent is offline park with a reason
// without calling the agent, so one dead primary does not hold the pass.
func TestPrimaryPublicationParksOfflinePrimary(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.82", "", 0x82)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	zone := seedClusterZone(t, db, primary, uniqueZoneName("offline"), "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	_, err := db.Exec(`UPDATE node_health SET received_at = NOW() - interval '1 hour' WHERE node_id = $1`, primary)
	require.NoError(t, err)

	publishZone(t, db, h.r, zone)
	got := readZonePublication(t, db, zone)
	assert.False(t, got.confirmed)
	assert.Equal(t, "waiting for primary "+primary.String()+": agent offline", got.waitReason)
	assert.Empty(t, got.lastError)
	assert.True(t, zoneParked(t, db, zone))
	assert.Zero(t, publicationAttempts(t, db, zone))
	assert.Empty(t, h.pub.log(), "the offline agent is not called")

	setClusterHealth(t, db, primary, "1.2.0", true)
	require.NoError(t, h.r.state.SweepPublications(ctx))
	publishZone(t, db, h.r, zone)
	assert.True(t, readZonePublication(t, db, zone).confirmed)
}

// The heartbeat that brings an offline primary back wakes its parked zones,
// so the next pass publishes them without waiting for the sweep.
func TestRecoveredPrimaryHeartbeatWakesParkedZones(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.84", "", 0x84)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	zone := seedClusterZone(t, db, primary, uniqueZoneName("back"), "active")
	require.NoError(t, h.r.ReconcileNode(ctx, primary))
	_, err := db.Exec(`UPDATE node_health SET received_at = NOW() - interval '1 hour', uptime_seconds = 500 WHERE node_id = $1`, primary)
	require.NoError(t, err)
	publishZone(t, db, h.r, zone)
	require.True(t, zoneParked(t, db, zone))
	require.True(t, waitsForPrimary(t, db, zone))

	health := repo.NewNodeHealthRepo(db)
	recovered, err := health.RecordHeartbeat(ctx, &models.NodeHealth{NodeID: primary, AgentVersion: "1.2.0",
		UptimeSeconds: 520, Capabilities: []string{models.DNSClusterCapability}}, h.r.staleAfter, time.Now().Add(-2*time.Hour))
	require.NoError(t, err)
	require.True(t, recovered)
	require.NoError(t, h.r.state.FoldPublicationWakes(ctx))
	assert.True(t, zoneDue(t, db, zone), "the returning heartbeat wakes the parked zone")

	// Passes as the worker runs them; leftovers in the shared database may
	// fill a batch, so pass until the zone is handled. No sweep runs.
	for range 100 {
		require.NoError(t, h.r.publishDue(ctx))
		if readZonePublication(t, db, zone).confirmed {
			break
		}
	}
	assert.True(t, readZonePublication(t, db, zone).confirmed, "published without the sweep")
}

// A saved generation the agent never received is not resent once the
// cluster changed: a canceled candidate must not regain access.
func TestDNSClusterNeverReceivedGenerationIsRebuilt(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, _ := twoPublishers(t, db)
	cand := seedReadyClusterNode(t, db, "198.51.100.14", "", 0x44)
	primary := seedReadyClusterNode(t, db, "203.0.113.83", "", 0x83)
	staged := ClusterMembership{Revision: 1, Active: []uuid.UUID{p1, p2}, Candidate: []uuid.UUID{cand}}
	h := newClusterHarness(t, db, staged, p1, p2, cand, primary)
	ctx := t.Context()
	seedClusterZone(t, db, primary, uniqueZoneName("cancel"), "active")
	hasCandidate := func(req *agentv1.ApplyDNSClusterRequest) bool {
		return slices.ContainsFunc(req.GetPeers(), func(p *agentv1.DNSClusterPeer) bool { return p.GetNodeId() == cand.String() })
	}
	claim, err := h.r.state.Claim(ctx, primary, time.Minute)
	require.NoError(t, err)
	view, err := h.r.loadView(ctx)
	require.NoError(t, err)
	req, _, err := BuildNodeSnapshot(view, primary)
	require.NoError(t, err)
	require.True(t, hasCandidate(req), "fixture: generation 1 trusts the candidate")
	persisted, err := h.r.saveNext(ctx, claim, req, nodeGate{prereqs: true})
	require.NoError(t, err)
	require.True(t, persisted)
	require.NoError(t, h.r.state.Release(ctx, claim))

	// The stage is canceled before generation 1 ever reached the agent.
	h.setMembers(ClusterMembership{Revision: 2, Active: []uuid.UUID{p1, p2}})
	require.NoError(t, h.r.ReconcileNode(ctx, primary))

	assert.Equal(t, []string{"1/"}, h.stubs[primary].resultCalls)
	require.Len(t, h.stubs[primary].applied(), 1)
	sent := h.stubs[primary].request(t, 0)
	assert.Equal(t, uint64(2), sent.GetGeneration())
	assert.False(t, hasCandidate(sent), "the canceled candidate is not trusted again")
	st := clusterState(t, db, primary)
	assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
	assert.Equal(t, int64(2), st.AppliedGeneration)
}

// A heartbeat saying the agent lost its applied state marks the node, so
// the stored snapshot goes out again without waiting for the sweep.
func TestDNSClusterLostAgentStateMarksNode(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	ids := repo.NewNodeDNSIdentityRepo(db)
	report := func(gen uint64, state panelv1.DNSClusterNodeState) {
		t.Helper()
		_, err := ids.ReplaceFromHeartbeat(ctx, p1, &panelv1.DNSClusterIdentity{
			TlsPin: seqBytes(0x41), KnotVersion: "3.4.1", KnotTls: true, CsmTcpInAllow: true, CsmFirewallActive: true,
			CsmIpv6Filtering: true, State: state, DesiredGeneration: gen, AppliedGeneration: gen,
		})
		require.NoError(t, err)
	}
	marks := func() int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM dns_cluster_dirty_marks WHERE node_id = $1`, p1).Scan(&n))
		return n
	}
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	report(1, panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_READY)
	require.NoError(t, h.r.state.FoldMarks(ctx))
	report(1, panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_READY)
	assert.Zero(t, marks(), "an unchanged report marks nothing")

	report(0, panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_BLOCKED)
	assert.Equal(t, 1, marks())
	require.NoError(t, h.r.state.FoldMarks(ctx))
	assert.True(t, clusterState(t, db, p1).Dirty())
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	all := h.stubs[p1].applied()
	require.Len(t, all, 2)
	assert.Equal(t, all[0], all[1], "the stored snapshot is resent")
}

// An agent that reports no version is stored as it is, so the same agent
// does not revive itself on every pass; only another version does.
func TestClusterIncompatibleWithoutVersion(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	ctx := t.Context()
	setClusterHealth(t, db, p1, "", true)
	h.stubs[p1].set(func(s *clusterStub) {
		s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unimplemented, "unknown method ApplyDNSCluster")
		}
	})
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	st := clusterState(t, db, p1)
	require.True(t, st.Incompatible)
	assert.Empty(t, st.IncompatibleVersion)
	assert.Equal(t, "agent unknown does not implement DNS cluster configuration", st.LastReason)

	require.NoError(t, h.r.state.ReviveIncompatible(ctx))
	assert.True(t, clusterState(t, db, p1).Incompatible, "the same versionless agent stays incompatible")
	setClusterHealth(t, db, p1, "1.2.1", true)
	require.NoError(t, h.r.state.ReviveIncompatible(ctx))
	assert.False(t, clusterState(t, db, p1).Incompatible)
}

func TestDNSClusterDispatchWithSingleConnection(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	require.Len(t, h.stubs[p1].applied(), 1)
	assert.Equal(t, repo.DNSClusterStateApplied, clusterState(t, db, p1).LastState)
}

// The initial view permits a reduction, but a later confirmation adds
// access. Waiting for prerequisites must not replay the old generation.
func TestDNSClusterDeferredSaveDoesNotDispatch(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	primary := seedReadyClusterNode(t, db, "203.0.113.84", "", 0x84)
	h := newClusterHarness(t, db, m, p1, p2, primary)
	ctx := t.Context()
	old := seedClusterZone(t, db, primary, uniqueZoneName("old"), "active")
	confirmClusterZone(t, db, old, 1, primary)
	require.NoError(t, h.r.ReconcileNode(ctx, p1))
	_, err := db.Exec(`DELETE FROM dns_zones WHERE id = $1`, old)
	require.NoError(t, err)
	require.NoError(t, h.r.Trigger(ctx, p1))
	require.NoError(t, h.r.state.FoldMarks(ctx))
	claim, err := h.r.state.Claim(ctx, p1, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	view, err := h.r.loadView(ctx)
	require.NoError(t, err)
	confirmClusterZone(t, db, seedClusterZone(t, db, primary, uniqueZoneName("new"), "active"), 1, primary)
	_, err = db.Exec(`UPDATE node_dns_identity SET csm_firewall_active = false WHERE node_id = $1`, p1)
	require.NoError(t, err)

	require.NoError(t, h.r.runClaim(ctx, claim, view, nil))
	assert.Equal(t, 1, len(h.stubs[p1].applied()), "no old snapshot replay after a deferred save")
	st := clusterState(t, db, p1)
	assert.Contains(t, st.LastReason, "CSM firewall is not enabled")
	assert.True(t, st.Dirty(), "the blocked change must be retried")
	assert.Positive(t, st.Attempts)
}

func TestDNSClusterViewChangedWhileAcquiringFleetLock(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	reads := 0
	h.r.membership = func(context.Context, *sql.Tx) (ClusterMembership, error) {
		reads++
		if reads == 3 {
			// The consistent reads saw a cluster, but the lock holder
			// has since withdrawn this never-enrolled candidate.
			return ClusterMembership{Revision: 2, Active: []uuid.UUID{p2}}, nil
		}
		return m, nil
	}
	require.NoError(t, h.r.ReconcileNode(t.Context(), p1))
	assert.Equal(t, 3, reads)
	assert.Zero(t, len(h.stubs[p1].applied()))
	st := clusterState(t, db, p1)
	assert.Zero(t, st.DesiredGeneration)
	assert.True(t, st.Dirty())
	assert.Contains(t, st.LastReason, "DNS cluster changed before dispatch")
}

// A view that keeps changing between the consistent read and the locked
// check (a confirmation backfill) is retried promptly, not backed off.
func TestDNSClusterViewChangedRetriesWithoutBackoff(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	h := newClusterHarness(t, db, m, p1, p2)
	const changes = 4
	reads := 0
	h.r.membership = func(context.Context, *sql.Tx) (ClusterMembership, error) {
		reads++
		if reads%3 == 0 && reads <= 3*changes {
			return ClusterMembership{Revision: 2, Active: []uuid.UUID{p2}}, nil
		}
		return m, nil
	}
	for i := range changes {
		require.NoError(t, h.r.ReconcileNode(t.Context(), p1))
		st := clusterState(t, db, p1)
		assert.Zero(t, st.Attempts, "change %d must not count an attempt", i)
		assert.WithinDuration(t, time.Now().Add(clusterViewChangedRetry), st.NextAttemptAt, time.Second, "change %d", i)
		assert.True(t, st.Dirty(), "change %d keeps the dirty revision", i)
		assert.Equal(t, repo.DNSClusterStateWaiting, st.LastState)
		assert.Zero(t, st.DesiredGeneration)
		assert.Zero(t, len(h.stubs[p1].applied()))
	}
	require.NoError(t, h.r.ReconcileNode(t.Context(), p1))
	assert.Equal(t, 1, len(h.stubs[p1].applied()), "a stable view saves and sends once")
	st := clusterState(t, db, p1)
	assert.Equal(t, int64(1), st.DesiredGeneration)
	assert.False(t, st.Dirty())
}

// settleNow runs passes with every harness node due at once, past the
// two-second coalesce delay and any backoff, until nothing is left to do.
// Only nodes something marked dirty build anything.
func (h *clusterHarness) settleNow(t *testing.T) {
	t.Helper()
	ids := slices.Collect(maps.Keys(h.stubs))
	for range 3 {
		require.NoError(t, h.r.state.FoldMarks(t.Context()))
		makeDue(t, h.db, ids...)
		h.settle(t)
	}
}

// lastApplied is the newest snapshot the node's agent applied.
func (h *clusterHarness) lastApplied(t *testing.T, id uuid.UUID) *agentv1.ApplyDNSClusterRequest {
	t.Helper()
	n := len(h.stubs[id].applied())
	require.Positive(t, n, "node %s applied nothing", id)
	return h.stubs[id].request(t, n-1)
}

func pullsFrom(req *agentv1.ApplyDNSClusterRequest, primary uuid.UUID) bool {
	return slices.ContainsFunc(req.GetUpstreams(), func(u *agentv1.DNSClusterUpstream) bool {
		return u.GetPrimaryNodeId() == primary.String()
	}) || slices.ContainsFunc(req.GetPeers(), func(p *agentv1.DNSClusterPeer) bool {
		return p.GetNodeId() == primary.String()
	})
}

func copiesZone(req *agentv1.ApplyDNSClusterRequest, zone string) bool {
	return slices.ContainsFunc(req.GetSecondaries(), func(s *agentv1.DNSClusterSecondaryZone) bool { return s.GetZone() == zone })
}

// A hosting node that cannot take part in the cluster never stops the
// publishers. In the lab a node on agent 1.1.0, marked incompatible, became
// an upstream of both publishers and every publisher apply failed its peer
// probe; a node without an approved pin made every publisher build fail.
// It is left out until it qualifies, shows why, and then joins.
func TestClusterIneligiblePrimaryDoesNotBlockPublishers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		seed    func(t *testing.T, db *sql.DB) uuid.UUID
		setup   func(h *clusterHarness, c uuid.UUID)
		cause   string
		qualify func(t *testing.T, h *clusterHarness, c uuid.UUID)
	}{{
		name: "incompatible agent",
		seed: func(t *testing.T, db *sql.DB) uuid.UUID {
			return seedReadyClusterNode(t, db, "203.0.113.81", "", 0x81)
		},
		setup: func(h *clusterHarness, c uuid.UUID) {
			h.stubs[c].set(func(s *clusterStub) {
				s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
					return nil, status.Error(codes.Unimplemented, "unknown method ApplyDNSCluster")
				}
				s.onResult = func(uint64, string) (*agentv1.ApplyDNSClusterResponse, error) {
					return nil, status.Error(codes.Unimplemented, "unknown method DNSClusterResult")
				}
			})
		},
		cause: "does not implement DNS cluster configuration",
		qualify: func(t *testing.T, h *clusterHarness, c uuid.UUID) {
			h.stubs[c].set(func(s *clusterStub) { s.onApply, s.onResult = nil, nil })
			setClusterHealth(t, h.db, c, "1.2.1", true)
		},
	}, {
		name: "agent 1.1.0",
		seed: func(t *testing.T, db *sql.DB) uuid.UUID {
			c := seedClusterNode(t, db, clusterNodeSeed{ipv4: "203.0.113.82"})
			_, err := db.Exec(`UPDATE nodes SET agent_url = 'bufnet://agent' WHERE id = $1`, c)
			require.NoError(t, err)
			setClusterHealth(t, db, c, "1.1.0", false)
			return c
		},
		cause: "does not report " + models.DNSClusterCapability,
		qualify: func(t *testing.T, h *clusterHarness, c uuid.UUID) {
			// The upgraded agent reports its identity; its first pin is trusted.
			setClusterHealth(t, h.db, c, "1.2.0", true)
			_, err := h.db.Exec(`INSERT INTO node_dns_identity (node_id, reported_pin, approved_pin, knot_version, knot_tls,
				csm_tcp_in_allow, csm_firewall_active, csm_ipv6_filtering, state, reported_at)
				VALUES ($1, $2, $2, '3.4.1', true, true, true, true, 'ready', NOW())`, c, seqBytes(0x82))
			require.NoError(t, err)
			require.NoError(t, repo.MarkDNSClusterPinChanged(t.Context(), h.db, c))
		},
	}, {
		name: "no approved pin",
		seed: func(t *testing.T, db *sql.DB) uuid.UUID {
			c := seedReadyClusterNode(t, db, "203.0.113.83", "", 0x83)
			_, err := db.Exec(`UPDATE node_dns_identity SET approved_pin = NULL WHERE node_id = $1`, c)
			require.NoError(t, err)
			return c
		},
		cause: "has no approved DNS transfer identity",
		qualify: func(t *testing.T, h *clusterHarness, c uuid.UUID) {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET approved_pin = reported_pin WHERE node_id = $1`, c)
			require.NoError(t, err)
			require.NoError(t, repo.MarkDNSClusterPinChanged(t.Context(), h.db, c))
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			db := clusterTestDB(t)
			p1, p2, m := twoPublishers(t, db)
			c := tc.seed(t, db)
			h := newClusterHarness(t, db, m, p1, p2, c)
			if tc.setup != nil {
				tc.setup(h, c)
			}
			hosted := uniqueZoneName("hosted")
			hostedZone := seedClusterZone(t, db, c, hosted, "active")
			confirmClusterZone(t, db, seedClusterZone(t, db, p1, uniqueZoneName("pre"), "active"), 1, p1)
			require.NoError(t, h.r.TriggerAll(t.Context()))
			h.settleNow(t)

			for _, p := range []uuid.UUID{p1, p2} {
				assert.Equal(t, repo.DNSClusterStateApplied, clusterState(t, db, p).LastState, "publisher %s", p)
				assert.False(t, pullsFrom(h.lastApplied(t, p), c), "publisher %s must not pull from %s", p, c)
			}
			st := clusterState(t, db, c)
			assert.Contains(t, st.LastReason, tc.cause, "the node shows why it is left out")
			sent := 0
			if st.Incompatible {
				sent = 1 // the one attempt that found the agent incompatible
			}
			assert.Len(t, h.stubs[c].applied(), sent)

			// Another primary's new zone still reaches the other publisher.
			fresh := uniqueZoneName("fresh")
			publishZone(t, db, h.r, seedClusterZone(t, db, p1, fresh, "active"))
			h.settleNow(t)
			assert.True(t, copiesZone(h.lastApplied(t, p2), fresh))
			publishZone(t, db, h.r, hostedZone)
			assert.False(t, readZonePublication(t, db, hostedZone).confirmed)

			// Once it qualifies it is an upstream, takes its role and its
			// zones replicate.
			tc.qualify(t, h, c)
			h.settleNow(t)
			for _, p := range []uuid.UUID{p1, p2} {
				assert.True(t, pullsFrom(h.lastApplied(t, p), c), "publisher %s pulls from %s", p, c)
			}
			assert.NotNil(t, h.lastApplied(t, c).GetPrimary())
			assert.Equal(t, repo.DNSClusterStateApplied, clusterState(t, db, c).LastState)
			publishZone(t, db, h.r, hostedZone)
			require.True(t, readZonePublication(t, db, hostedZone).confirmed)
			h.settleNow(t)
			for _, p := range []uuid.UUID{p1, p2} {
				assert.True(t, copiesZone(h.lastApplied(t, p), hosted), "publisher %s copies %s", p, hosted)
			}
		})
	}
}

// An eligible primary whose agent is offline stays an upstream: the
// publishers keep pulling from it and apply, and it waits for its agent.
func TestClusterOfflinePrimaryStaysUpstream(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	c := seedReadyClusterNode(t, db, "203.0.113.84", "", 0x84)
	_, err := db.Exec(`UPDATE node_health SET received_at = NOW() - interval '1 hour' WHERE node_id = $1`, c)
	require.NoError(t, err)
	h := newClusterHarness(t, db, m, p1, p2, c)
	seedClusterZone(t, db, c, uniqueZoneName("offline"), "active")
	require.NoError(t, h.r.TriggerAll(t.Context()))
	h.settleNow(t)
	for _, p := range []uuid.UUID{p1, p2} {
		assert.Equal(t, repo.DNSClusterStateApplied, clusterState(t, db, p).LastState)
		assert.True(t, pullsFrom(h.lastApplied(t, p), c), "publisher %s pulls from the offline primary", p)
	}
	assert.Empty(t, h.stubs[c].applied())
	assert.Contains(t, clusterState(t, db, c).LastReason, "heartbeat is stale")
}

// Applied permissions do not admit a never-confirmed primary after it
// loses eligibility, including while the publication probe is in flight.
func TestPublicationDoesNotAdmitIneligiblePrimary(t *testing.T) {
	for _, query := range []struct {
		name string
		sql  string
	}{
		{"capability", `UPDATE node_health SET capabilities = '{}' WHERE node_id = $1`},
		{"incompatible", `UPDATE dns_cluster_node_state SET incompatible = true WHERE node_id = $1`},
		{"pin", `UPDATE node_dns_identity SET approved_pin = NULL WHERE node_id = $1`},
		{"address", `UPDATE nodes SET ip_address = '', ipv6_address = '' WHERE id = $1`},
	} {
		for _, duringPush := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/during_push_%t", query.name, duringPush), func(t *testing.T) {
				db := clusterTestDB(t)
				p1, p2, m := twoPublishers(t, db)
				primary := seedReadyClusterNode(t, db, "203.0.113.91", "", 0x91)
				h := newClusterHarness(t, db, m, p1, p2, primary)
				zone := seedClusterZone(t, db, primary, uniqueZoneName("eligibility"), "active")
				require.NoError(t, h.r.ReconcileNode(t.Context(), primary))
				require.NotNil(t, h.lastApplied(t, primary).GetPrimary())
				block := func() error { _, err := db.Exec(query.sql, primary); return err }
				if duringPush {
					h.pub.push = func(*models.Domain) error { return block() }
				} else {
					require.NoError(t, block())
				}
				publishZone(t, db, h.r, zone)
				assert.False(t, readZonePublication(t, db, zone).confirmed,
					"old permissions cannot bypass current primary eligibility")
				view, err := h.r.loadView(t.Context())
				require.NoError(t, err)
				for _, p := range []uuid.UUID{p1, p2} {
					assert.False(t, pullsFrom(buildValid(t, view, p), primary))
				}
				if !duringPush {
					assert.Empty(t, h.pub.log(), "an ineligible primary is parked before publication")
				}
			})
		}
	}
}
