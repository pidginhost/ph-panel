package service

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// clusterStub is one node's agent DNS service. Handlers default to an
// agent that applies every snapshot and keeps its result.
type clusterStub struct {
	agentv1.UnimplementedDNSServiceServer

	mu          sync.Mutex
	applies     [][]byte
	results     map[uint64]*agentv1.ApplyDNSClusterResponse
	resultCalls []string
	inflight    int
	maxInflight int
	onApply     func(req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error)
	onResult    func(gen uint64, cursor string) (*agentv1.ApplyDNSClusterResponse, error)
	onHealth    func(req *agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error)
	healthReqs  []*agentv1.ZoneHealthRequest
}

func appliedResponse(gen uint64) *agentv1.ApplyDNSClusterResponse {
	return &agentv1.ApplyDNSClusterResponse{Generation: gen, State: agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED, AppliedZones: 1}
}

func (s *clusterStub) ApplyDNSCluster(_ context.Context, req *agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.applies = append(s.applies, raw)
	s.inflight++
	s.maxInflight = max(s.maxInflight, s.inflight)
	fn := s.onApply
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inflight--
		s.mu.Unlock()
	}()
	if fn != nil {
		return fn(req)
	}
	resp := appliedResponse(req.GetGeneration())
	s.keep(resp)
	return resp, nil
}

func (s *clusterStub) keep(resp *agentv1.ApplyDNSClusterResponse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.results == nil {
		s.results = map[uint64]*agentv1.ApplyDNSClusterResponse{}
	}
	s.results[resp.GetGeneration()] = resp
}

func (s *clusterStub) DNSClusterResult(_ context.Context, req *agentv1.DNSClusterResultRequest) (*agentv1.ApplyDNSClusterResponse, error) {
	s.mu.Lock()
	s.resultCalls = append(s.resultCalls, fmt.Sprintf("%d/%s", req.GetGeneration(), req.GetCursor()))
	fn, resp := s.onResult, s.results[req.GetGeneration()]
	s.mu.Unlock()
	if fn != nil {
		return fn(req.GetGeneration(), req.GetCursor())
	}
	if resp == nil {
		return nil, status.Error(codes.NotFound, "unknown generation")
	}
	return resp, nil
}

func (s *clusterStub) ZoneHealth(_ context.Context, req *agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
	s.mu.Lock()
	s.healthReqs = append(s.healthReqs, proto.Clone(req).(*agentv1.ZoneHealthRequest))
	fn := s.onHealth
	s.mu.Unlock()
	return fn(req)
}

func (s *clusterStub) set(fn func(s *clusterStub)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

func (s *clusterStub) applied() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.applies...)
}

func (s *clusterStub) request(t *testing.T, i int) *agentv1.ApplyDNSClusterRequest {
	t.Helper()
	all := s.applied()
	require.Greater(t, len(all), i)
	req := &agentv1.ApplyDNSClusterRequest{}
	require.NoError(t, proto.Unmarshal(all[i], req))
	return req
}

// startClusterAgents serves one stub per node and returns a dialer that
// routes each node to its own stub.
func startClusterAgents(t *testing.T, ids ...uuid.UUID) (map[uuid.UUID]*clusterStub, AgentDialer) {
	t.Helper()
	stubs := map[uuid.UUID]*clusterStub{}
	listeners := map[uuid.UUID]*bufconn.Listener{}
	for _, id := range ids {
		stub := &clusterStub{}
		lis := bufconn.Listen(1 << 20)
		srv := grpc.NewServer()
		agentv1.RegisterDNSServiceServer(srv, stub)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = srv.Serve(lis)
		}()
		t.Cleanup(func() {
			srv.Stop()
			<-done
		})
		stubs[id], listeners[id] = stub, lis
	}
	dial := func(id uuid.UUID, _ string) (*agentclient.Client, error) {
		lis, ok := listeners[id]
		if !ok {
			return nil, fmt.Errorf("no test agent for node %s", id)
		}
		conn, err := grpc.NewClient("passthrough:///bufnet",
			grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
			grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, err
		}
		return agentclient.NewClientFromConn(conn), nil
	}
	return stubs, dial
}

func inventoryPusher(t *testing.T) (*ApplyChangePusher, *clusterStub, uuid.UUID) {
	t.Helper()
	db := clusterTestDB(t)
	node := seedClusterNode(t, db, clusterNodeSeed{ipv4: "192.0.2.80"})
	_, err := db.Exec(`UPDATE nodes SET agent_url = 'bufnet://agent' WHERE id = $1`, node)
	require.NoError(t, err)
	stubs, dial := startClusterAgents(t, node)
	p := NewApplyChangePusher(db, nil, nil)
	p.WithDialer(dial)
	return p, stubs[node], node
}

func healthZones(names ...string) []*agentv1.ZoneHealthStatus {
	out := make([]*agentv1.ZoneHealthStatus, len(names))
	for i, n := range names {
		out[i] = &agentv1.ZoneHealthStatus{Zone: n, Type: "primary", Serial: uint32(i + 1)}
	}
	return out
}

// pagedInventory serves pages of zones keyed by cursor "" -> "p2" -> "p3".
func pagedInventory(gen func(page int) uint64, fail func(call, page int) error) func(*agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
	pages := map[string]int{"": 0, "p2": 1, "p3": 2}
	next := []string{"p2", "p3", ""}
	call := 0
	var mu sync.Mutex
	return func(req *agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		call++
		page, ok := pages[req.GetCursor()]
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "bad cursor")
		}
		if err := fail(call, page); err != nil {
			return nil, err
		}
		return &agentv1.ZoneHealthResponse{
			Zones:               healthZones(fmt.Sprintf("z%d-a.example.com", page), fmt.Sprintf("z%d-b.example.com", page)),
			NextCursor:          next[page],
			InventoryGeneration: gen(page),
		}, nil
	}
}

func TestDNSClusterZoneHealthPage(t *testing.T) {
	p, stub, node := inventoryPusher(t)
	stub.set(func(s *clusterStub) {
		s.onHealth = func(req *agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
			return &agentv1.ZoneHealthResponse{Zones: healthZones("a.example.com"), NextCursor: "n", InventoryGeneration: 9}, nil
		}
	})
	resp, err := p.DNSZoneHealthPage(t.Context(), node, &agentv1.ZoneHealthRequest{PageSize: 7, Cursor: "c"})
	require.NoError(t, err)
	assert.Equal(t, "n", resp.GetNextCursor())
	assert.Equal(t, uint64(9), resp.GetInventoryGeneration())
	assert.Equal(t, uint32(7), stub.healthReqs[0].GetPageSize())
	assert.Equal(t, "c", stub.healthReqs[0].GetCursor())
}

func TestDNSClusterReadZoneInventory(t *testing.T) {
	sameGen := func(int) uint64 { return 4 }
	never := func(int, int) error { return nil }
	tests := []struct {
		name      string
		gen       func(page int) uint64
		fail      func(call, page int) error
		wantZones int
		wantCalls int
		wantErr   string
	}{
		{name: "all pages", gen: sameGen, fail: never, wantZones: 6, wantCalls: 3},
		{name: "cursor invalidated once restarts", gen: sameGen, fail: func(call, page int) error {
			if call == 2 {
				return status.Error(codes.FailedPrecondition, "inventory changed; restart the read")
			}
			return nil
		}, wantZones: 6, wantCalls: 5},
		{name: "page from another generation restarts", gen: func() func(int) uint64 {
			calls := 0
			return func(page int) uint64 {
				calls++
				if calls == 2 {
					return 5
				}
				return 4
			}
		}(), fail: never, wantZones: 6, wantCalls: 5},
		{name: "restarts are bounded", gen: sameGen, fail: func(_, page int) error {
			if page == 1 {
				return status.Error(codes.FailedPrecondition, "inventory changed; restart the read")
			}
			return nil
		}, wantCalls: 8, wantErr: "changed during 3 restarts"},
		{name: "page error returns nothing", gen: sameGen, fail: func(_, page int) error {
			if page == 2 {
				return status.Error(codes.Internal, "knotc failed")
			}
			return nil
		}, wantCalls: 3, wantErr: "knotc failed"},
		{name: "oversized page returns nothing", gen: sameGen, fail: func(_, page int) error {
			if page == 1 {
				return status.Error(codes.ResourceExhausted, "response over 3 MiB")
			}
			return nil
		}, wantCalls: 2, wantErr: "ResourceExhausted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, stub, node := inventoryPusher(t)
			stub.set(func(s *clusterStub) { s.onHealth = pagedInventory(tt.gen, tt.fail) })
			zones, gen, err := p.ReadZoneInventory(t.Context(), node)
			assert.Len(t, stub.healthReqs, tt.wantCalls)
			for _, req := range stub.healthReqs {
				assert.Equal(t, uint32(500), req.GetPageSize())
			}
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, zones)
				assert.Zero(t, gen)
				return
			}
			require.NoError(t, err)
			assert.Len(t, zones, tt.wantZones)
			assert.Equal(t, uint64(4), gen)
		})
	}
}

func TestDNSClusterReadZoneInventoryIsBounded(t *testing.T) {
	p, stub, node := inventoryPusher(t)
	calls := 0
	serve := func(detail int) {
		stub.set(func(s *clusterStub) {
			s.onHealth = func(*agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
				calls++
				zone := &agentv1.ZoneHealthStatus{Zone: "z.example.com", Details: map[string]string{"x": strings.Repeat("x", detail)}}
				resp := &agentv1.ZoneHealthResponse{Zones: []*agentv1.ZoneHealthStatus{zone}, InventoryGeneration: 1, NextCursor: fmt.Sprint("c", calls)}
				if detail > 0 && calls > 40 {
					resp.NextCursor = ""
				}
				return resp, nil
			}
		})
	}
	serve(3 << 20)
	zones, _, err := p.ReadZoneInventory(t.Context(), node)
	require.ErrorContains(t, err, "too large")
	assert.Nil(t, zones, "a partial inventory never stands for absent zones")

	serve(0)
	old := zoneInventoryTimeout
	zoneInventoryTimeout = 200 * time.Millisecond
	t.Cleanup(func() { zoneInventoryTimeout = old })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	zones, _, err = p.ReadZoneInventory(ctx, node)
	require.Error(t, err)
	assert.Nil(t, zones)
	require.NoError(t, ctx.Err(), "the read must end on its own deadline")
}

// A response past the 4 MiB gRPC receive limit fails the read; nothing is
// returned in its place.
func TestDNSClusterReadZoneInventoryReceiveLimit(t *testing.T) {
	p, stub, node := inventoryPusher(t)
	stub.set(func(s *clusterStub) {
		s.onHealth = func(*agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
			big := &agentv1.ZoneHealthStatus{Zone: "big.example.com", Details: map[string]string{"x": strings.Repeat("x", 5<<20)}}
			return &agentv1.ZoneHealthResponse{Zones: []*agentv1.ZoneHealthStatus{big}, InventoryGeneration: 1}, nil
		}
	})
	zones, gen, err := p.ReadZoneInventory(t.Context(), node)
	require.Error(t, err)
	assert.Equal(t, codes.ResourceExhausted, status.Code(err))
	assert.Nil(t, zones)
	assert.Zero(t, gen)
}
