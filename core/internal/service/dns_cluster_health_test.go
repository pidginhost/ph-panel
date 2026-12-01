package service

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	panelv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/panel/v1"
	"github.com/pidginhost/phpanel/core/internal/alerts"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// healthHarness is the stage harness fleet (publishers p1 and p2, each
// the primary of one confirmed zone, every snapshot applied) with a fake
// zone inventory per node: by default each node serves its own zone as
// primary and the other as secondary, all at serial 1.
type healthHarness struct {
	*stageHarness
	svc *DNSClusterHealthService

	mu     sync.Mutex
	zones  map[uuid.UUID]map[string]*agentv1.ZoneHealthStatus
	errs   map[uuid.UUID]error
	reads  []uuid.UUID
	onRead func(id uuid.UUID)
}

func newHealthHarness(t *testing.T) *healthHarness {
	t.Helper()
	h := &healthHarness{stageHarness: newStageHarness(t), errs: map[uuid.UUID]error{}}
	h.settle(t)
	resetHealth := func() {
		_, _ = h.db.Exec(`DELETE FROM dns_cluster_zone_health`)
		_, _ = h.db.Exec(`UPDATE dns_cluster_health_poll SET claim_token = NULL, claimant = '', claim_expires_at = NULL,
			next_poll_at = '-infinity', last_poll_at = NULL, last_error = ''`)
	}
	resetHealth()
	t.Cleanup(resetHealth)
	h.zones = map[uuid.UUID]map[string]*agentv1.ZoneHealthStatus{
		h.p1: {h.zone1: master(1), h.zone2: secondary(1, 600000)},
		h.p2: {h.zone2: master(1), h.zone1: secondary(1, 600000)},
	}
	h.svc = h.newHealthService()
	return h
}

func (h *healthHarness) newHealthService() *DNSClusterHealthService {
	s := NewDNSClusterHealthService(h.db, clusterTestKeyringStatic(), NewApplyChangePusher(h.db, nil, nil), nil)
	s.inventory = h.read
	return s
}

func master(serial uint32) *agentv1.ZoneHealthStatus {
	return &agentv1.ZoneHealthStatus{Type: "master", Serial: serial}
}

func secondary(serial, expiresIn uint32) *agentv1.ZoneHealthStatus {
	return &agentv1.ZoneHealthStatus{Type: "slave", Serial: serial, ExpiresIn: expiresIn}
}

func (h *healthHarness) read(_ context.Context, id uuid.UUID) ([]*agentv1.ZoneHealthStatus, uint64, error) {
	h.mu.Lock()
	h.reads = append(h.reads, id)
	hook, err := h.onRead, h.errs[id]
	var out []*agentv1.ZoneHealthStatus
	for name, z := range h.zones[id] {
		c := &agentv1.ZoneHealthStatus{Zone: name + ".", Type: z.GetType(), Serial: z.GetSerial(), ExpiresIn: z.GetExpiresIn()}
		out = append(out, c)
	}
	h.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	if err != nil {
		return nil, 0, err
	}
	return out, 1, nil
}

func (h *healthHarness) set(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn()
}

func (h *healthHarness) readCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.reads)
}

// poll makes the poll due and runs one pass.
func (h *healthHarness) poll(t *testing.T) {
	t.Helper()
	h.makePollDue(t)
	require.NoError(t, h.svc.Pass(t.Context(), "test"))
}

func (h *healthHarness) makePollDue(t *testing.T) {
	t.Helper()
	_, err := h.db.Exec(`UPDATE dns_cluster_health_poll SET next_poll_at = '-infinity'`)
	require.NoError(t, err)
}

type healthRow struct {
	State                 string
	Serial, PrimarySerial sql.NullInt64
	ExpiresIn             sql.NullInt64
	LastOKSerial          sql.NullInt64
	LastOKExpiresIn       sql.NullInt64
	LastOKAt, FirstLagAt  sql.NullTime
	FirstUnknownAt        sql.NullTime
	ApplyGeneration       sql.NullInt64
	ApplyState            sql.NullString
	Reason                string
	CheckedAt             time.Time
}

func (h *healthHarness) row(t *testing.T, node uuid.UUID, zone string) *healthRow {
	t.Helper()
	var r healthRow
	err := h.db.QueryRow(`SELECT state, serial, primary_serial, expires_in, last_ok_serial, last_ok_expires_in,
		last_ok_at, first_lag_at, first_unknown_at, last_apply_generation, last_apply_state, reason, checked_at
		FROM dns_cluster_zone_health WHERE node_id = $1 AND zone = $2`, node, zone).
		Scan(&r.State, &r.Serial, &r.PrimarySerial, &r.ExpiresIn, &r.LastOKSerial, &r.LastOKExpiresIn,
			&r.LastOKAt, &r.FirstLagAt, &r.FirstUnknownAt, &r.ApplyGeneration, &r.ApplyState, &r.Reason, &r.CheckedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	require.NoError(t, err)
	return &r
}

func (h *healthHarness) rowCount(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM dns_cluster_zone_health`).Scan(&n))
	return n
}

type pollRow struct {
	LastPollAt sql.NullTime
	NextPollAt time.Time
	LastError  string
	Claimed    bool
}

func (h *healthHarness) pollState(t *testing.T) pollRow {
	t.Helper()
	var p pollRow
	require.NoError(t, h.db.QueryRow(`SELECT last_poll_at, next_poll_at, last_error, claim_token IS NOT NULL
		FROM dns_cluster_health_poll`).Scan(&p.LastPollAt, &p.NextPollAt, &p.LastError, &p.Claimed))
	return p
}

func (h *healthHarness) facts(t *testing.T, rule alerts.Rule, now time.Time) map[string]alerts.Fact {
	t.Helper()
	got, err := rule.Evaluate(t.Context(), now)
	require.NoError(t, err)
	out := map[string]alerts.Fact{}
	for _, f := range got {
		if f.NodeID != nil && (*f.NodeID == h.p1 || *f.NodeID == h.p2 || *f.NodeID == h.c) {
			out[f.ScopeKey] = f
		}
	}
	return out
}

func clusterScope(node uuid.UUID, subject, condition string) string {
	return "node:" + node.String() + ":dns_cluster:" + subject + ":" + condition
}

func TestDNSClusterHealthEqualCopies(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)

	assert.Equal(t, 4, h.rowCount(t), "each zone on its primary and on the other publisher")
	prim := h.row(t, h.p1, h.zone1)
	require.NotNil(t, prim)
	assert.Equal(t, DNSZoneHealthEqual, prim.State)
	assert.Equal(t, int64(1), prim.Serial.Int64)
	assert.False(t, prim.ExpiresIn.Valid, "a primary copy does not expire")
	sec := h.row(t, h.p2, h.zone1)
	require.NotNil(t, sec)
	assert.Equal(t, DNSZoneHealthEqual, sec.State)
	assert.Equal(t, int64(1), sec.Serial.Int64)
	assert.Equal(t, int64(1), sec.PrimarySerial.Int64)
	assert.Equal(t, int64(600000), sec.ExpiresIn.Int64)
	assert.Equal(t, int64(1), sec.LastOKSerial.Int64)
	assert.Equal(t, int64(600000), sec.LastOKExpiresIn.Int64)
	assert.True(t, sec.LastOKAt.Valid)
	assert.False(t, sec.FirstLagAt.Valid)
	st := clusterState(t, h.db, h.p2)
	assert.Equal(t, st.AppliedGeneration, sec.ApplyGeneration.Int64)
	assert.Equal(t, "applied", sec.ApplyState.String)
	assert.WithinDuration(t, time.Now(), sec.CheckedAt, time.Minute)

	p := h.pollState(t)
	assert.Empty(t, p.LastError)
	assert.False(t, p.Claimed, "the lease is released")
	require.True(t, p.LastPollAt.Valid)
	assert.Equal(t, dnsHealthInterval, p.NextPollAt.Sub(p.LastPollAt.Time), "the next poll is five minutes later")

	// A poller that stops completing samples alerts; the next poll clears it.
	stale := &alerts.DNSClusterHealthStaleRule{Health: alerts.NewDNSClusterAdapter(h.db), After: 15 * time.Minute}
	staleFacts := func(now time.Time) []alerts.Fact {
		t.Helper()
		got, err := stale.Evaluate(t.Context(), now)
		require.NoError(t, err)
		return got
	}
	assert.Empty(t, staleFacts(time.Now()))
	got := staleFacts(time.Now().Add(20 * time.Minute))
	require.Len(t, got, 1)
	assert.Equal(t, "dns_cluster:health_poll:stale", got[0].ScopeKey)
	h.makePollDue(t)
	h.poll(t)
	assert.Empty(t, staleFacts(time.Now()))
}

// The poll runs every five minutes across replicas: a pass before the
// next poll is due reads nothing, and a second replica never polls while
// the first holds the lease.
func TestDNSClusterHealthFiveMinuteWindow(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)
	reads := h.readCount()
	require.Equal(t, 2, reads)

	require.NoError(t, h.svc.Pass(t.Context(), "test"))
	require.NoError(t, h.newHealthService().Pass(t.Context(), "replica"))
	assert.Equal(t, reads, h.readCount(), "nothing is read before five minutes passed")

	// Four minutes and 59 seconds later it is still not due.
	_, err := h.db.Exec(`UPDATE dns_cluster_health_poll SET next_poll_at = next_poll_at - interval '4 minutes 59 seconds'`)
	require.NoError(t, err)
	require.NoError(t, h.svc.Pass(t.Context(), "test"))
	assert.Equal(t, reads, h.readCount())

	_, err = h.db.Exec(`UPDATE dns_cluster_health_poll SET next_poll_at = next_poll_at - interval '1 second'`)
	require.NoError(t, err)
	require.NoError(t, h.svc.Pass(t.Context(), "test"))
	assert.Equal(t, reads+2, h.readCount(), "polled once five minutes passed")

	// While one replica holds the lease, another does not poll.
	h.makePollDue(t)
	other := h.newHealthService()
	held := make(chan struct{})
	release := make(chan struct{})
	h.set(func() {
		h.onRead = func(uuid.UUID) {
			select {
			case <-held:
			default:
				close(held)
				<-release
			}
		}
	})
	done := make(chan error, 1)
	go func() { done <- h.svc.Pass(t.Context(), "first") }()
	<-held
	require.NoError(t, other.Pass(t.Context(), "second"))
	close(release)
	require.NoError(t, <-done)
	assert.Equal(t, reads+4, h.readCount(), "only the lease holder read the inventories")
}

// A paginated inventory is compared only once its last page arrived; a
// failed later page discards the earlier ones and nothing reads absent.
func TestDNSClusterHealthPaginatedInventory(t *testing.T) {
	h := newHealthHarness(t)
	h.svc.inventory = h.cluster.r.agent.ReadZoneInventory
	stub := func(id uuid.UUID) *clusterStub { return h.cluster.stubs[id] }
	h.cluster.stubs[h.p1].set(func(s *clusterStub) {
		s.onHealth = func(*agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
			return &agentv1.ZoneHealthResponse{Zones: []*agentv1.ZoneHealthStatus{
				{Zone: h.zone1 + ".", Type: "master", Serial: 5},
				{Zone: h.zone2 + ".", Type: "slave", Serial: 7, ExpiresIn: 600000},
			}, InventoryGeneration: 1}, nil
		}
	})
	// p2 serves three pages: its secondary zone1 first, filler, then its
	// own zone2. Page 3 fails while failPage3 is set.
	var (
		mu        sync.Mutex
		failPage3 bool
		failOnce  bool
	)
	pages := map[string]int{"": 0, "c2": 1, "c3": 2}
	h.cluster.stubs[h.p2].set(func(s *clusterStub) {
		s.onHealth = func(req *agentv1.ZoneHealthRequest) (*agentv1.ZoneHealthResponse, error) {
			mu.Lock()
			defer mu.Unlock()
			page, ok := pages[req.GetCursor()]
			if !ok {
				return nil, status.Error(codes.InvalidArgument, "bad cursor")
			}
			switch {
			case page == 2 && failPage3:
				return nil, status.Error(codes.Internal, "knotc failed")
			case page == 1 && failOnce:
				failOnce = false
				return nil, status.Error(codes.FailedPrecondition, "inventory changed; restart the read")
			}
			resp := &agentv1.ZoneHealthResponse{InventoryGeneration: 9}
			switch page {
			case 0:
				resp.Zones, resp.NextCursor = []*agentv1.ZoneHealthStatus{{Zone: h.zone1 + ".", Type: "slave", Serial: 5, ExpiresIn: 500000}}, "c2"
			case 1:
				resp.Zones, resp.NextCursor = []*agentv1.ZoneHealthStatus{{Zone: "unmanaged.example.org.", Type: "master", Serial: 1}}, "c3"
			case 2:
				resp.Zones = []*agentv1.ZoneHealthStatus{{Zone: h.zone2 + ".", Type: "master", Serial: 7}}
			}
			return resp, nil
		}
	})

	h.poll(t)
	assert.Len(t, stub(h.p2).healthReqs, 3)
	for _, req := range stub(h.p2).healthReqs {
		assert.Equal(t, uint32(500), req.GetPageSize())
	}
	assert.Equal(t, DNSZoneHealthEqual, h.row(t, h.p2, h.zone1).State, "zone1 from page 1 compared after the last page")
	assert.Equal(t, DNSZoneHealthEqual, h.row(t, h.p2, h.zone2).State, "zone2 from page 3 is not missing")
	assert.Nil(t, h.row(t, h.p2, "unmanaged.example.org"), "zones the panel does not manage are not tracked")

	t.Run("cursor invalidated restarts the read", func(t *testing.T) {
		mu.Lock()
		failOnce = true
		mu.Unlock()
		before := len(stub(h.p2).healthReqs)
		h.poll(t)
		assert.Len(t, stub(h.p2).healthReqs, before+5, "page 2 failed once, then the read started over")
		assert.Equal(t, DNSZoneHealthEqual, h.row(t, h.p2, h.zone2).State, "a restarted read never marks zones missing")
		assert.Equal(t, DNSZoneHealthEqual, h.row(t, h.p2, h.zone1).State)
	})

	t.Run("a failed last page discards the earlier pages", func(t *testing.T) {
		mu.Lock()
		failPage3 = true
		mu.Unlock()
		h.poll(t)
		for _, zone := range []string{h.zone1, h.zone2} {
			r := h.row(t, h.p2, zone)
			assert.Equal(t, DNSZoneHealthUnknown, r.State, "%s: page 1 alone is not a sample", zone)
			assert.Contains(t, r.Reason, "knotc failed")
			assert.False(t, r.Serial.Valid, "no serial from a partial read")
			assert.Equal(t, int64(5), h.row(t, h.p2, h.zone1).LastOKSerial.Int64, "the last successful sample is kept")
		}
		assert.Empty(t, h.facts(t, &alerts.DNSClusterZoneMissingRule{Health: alerts.NewDNSClusterAdapter(h.db)}, time.Now()))
	})
}

// An unreachable primary makes its zones unknown on the publishers, not
// missing, and raises no zone alert.
func TestDNSClusterHealthUnreachablePrimary(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)
	h.set(func() { h.errs[h.p1] = status.Error(codes.Unavailable, "connection refused") })
	h.poll(t)

	sec := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthUnknown, sec.State)
	assert.Contains(t, sec.Reason, "primary")
	assert.Equal(t, int64(1), sec.Serial.Int64, "the publisher's own reading is kept")
	assert.Equal(t, int64(1), sec.LastOKSerial.Int64)
	prim := h.row(t, h.p1, h.zone1)
	assert.Equal(t, DNSZoneHealthUnknown, prim.State)
	assert.Contains(t, prim.Reason, "connection refused")
	assert.Equal(t, DNSZoneHealthUnknown, h.row(t, h.p1, h.zone2).State, "the unreachable node's own copies are unknown too")
	assert.Equal(t, DNSZoneHealthEqual, h.row(t, h.p2, h.zone2).State)

	adapter := alerts.NewDNSClusterAdapter(h.db)
	assert.Empty(t, h.facts(t, &alerts.DNSClusterZoneMissingRule{Health: adapter}, time.Now()))
	assert.Empty(t, h.facts(t, &alerts.DNSClusterZoneLagRule{Health: adapter, Threshold: 15 * time.Minute}, time.Now().Add(time.Hour)))
}

// An unreachable publisher's copies are unknown; their history stays.
func TestDNSClusterHealthUnreachablePublisher(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)
	okAt := h.row(t, h.p2, h.zone1).LastOKAt.Time
	h.set(func() { h.errs[h.p2] = errors.New("dial agent: no route to host") })
	h.poll(t)

	r := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthUnknown, r.State)
	assert.Contains(t, r.Reason, "no route to host")
	assert.False(t, r.Serial.Valid)
	assert.False(t, r.ExpiresIn.Valid)
	assert.Equal(t, int64(1), r.LastOKSerial.Int64, "history is not overwritten with zeroes")
	assert.Equal(t, int64(600000), r.LastOKExpiresIn.Int64)
	assert.True(t, r.LastOKAt.Time.Equal(okAt))
	other := h.row(t, h.p1, h.zone2)
	assert.Equal(t, DNSZoneHealthUnknown, other.State, "p1's copy of p2's zone cannot be compared either")
	assert.Contains(t, other.Reason, "primary")
}

// A publisher missing a confirmed zone it applied is missing at once, and
// the missing alert fires on the evaluation after that same poll.
func TestDNSClusterHealthMissingAlertsSamePoll(t *testing.T) {
	h := newHealthHarness(t)
	h.set(func() { delete(h.zones[h.p2], h.zone1) })
	h.poll(t)

	r := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthMissing, r.State)
	assert.False(t, r.Serial.Valid)
	assert.Equal(t, int64(1), r.PrimarySerial.Int64)
	facts := h.facts(t, &alerts.DNSClusterZoneMissingRule{Health: alerts.NewDNSClusterAdapter(h.db)}, time.Now())
	f, ok := facts[clusterScope(h.p2, h.zone1, "missing")]
	require.True(t, ok, "missing alerts on the same poll")
	assert.Equal(t, "error", f.Severity)
	assert.Contains(t, f.Message, h.zone1)

	// A confirmed zone the node has not applied yet is not missing.
	_, err := h.db.Exec(`UPDATE dns_cluster_node_state SET applied_request_enc = NULL WHERE node_id = $1`, h.p2)
	require.NoError(t, err)
	h.poll(t)
	r = h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthUnknown, r.State)
	assert.Contains(t, r.Reason, "not applied")
}

// The primary missing its own confirmed zone is missing too.
func TestDNSClusterHealthPrimaryMissingZone(t *testing.T) {
	h := newHealthHarness(t)
	h.set(func() { delete(h.zones[h.p1], h.zone1) })
	h.poll(t)
	assert.Equal(t, DNSZoneHealthMissing, h.row(t, h.p1, h.zone1).State)
	sec := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthUnknown, sec.State, "the copy cannot be compared without the primary's")
}

// An explicitly expired copy is expired on the same poll, even while its
// primary is unreachable.
func TestDNSClusterHealthExpired(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)
	require.Equal(t, DNSZoneHealthEqual, h.row(t, h.p2, h.zone1).State)
	// Knot drops an expired copy's contents: it comes back empty.
	h.set(func() {
		h.zones[h.p2][h.zone1] = secondary(0, 0)
		h.errs[h.p1] = status.Error(codes.Unavailable, "connection refused")
	})
	h.poll(t)
	r := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthExpired, r.State, "a once equal copy that is empty expired, primary reachable or not")
	assert.Contains(t, r.Reason, "expired")
	assert.False(t, r.Serial.Valid, "an empty copy has no serial")
	assert.Equal(t, int64(1), r.LastOKSerial.Int64)
	facts := h.facts(t, &alerts.DNSClusterZoneMissingRule{Health: alerts.NewDNSClusterAdapter(h.db)}, time.Now())
	f, ok := facts[clusterScope(h.p2, h.zone1, "expired")]
	require.True(t, ok)
	assert.Equal(t, "error", f.Severity)
}

func TestDNSClusterHealthExpiresAfterUnequalSample(t *testing.T) {
	h := newHealthHarness(t)
	h.set(func() { h.zones[h.p1][h.zone1] = master(2) })
	h.poll(t)
	require.Equal(t, DNSZoneHealthBehind, h.row(t, h.p2, h.zone1).State)
	h.set(func() { h.errs[h.p2] = errors.New("connection refused") })
	h.poll(t)
	r := h.row(t, h.p2, h.zone1)
	require.Equal(t, DNSZoneHealthUnknown, r.State)
	assert.Equal(t, int64(1), r.LastOKSerial.Int64, "retain the last complete reading, even when behind")
	h.set(func() {
		delete(h.errs, h.p2)
		h.errs[h.p1] = errors.New("connection refused")
		h.zones[h.p2][h.zone1] = secondary(0, 0)
	})
	h.poll(t)
	assert.Equal(t, DNSZoneHealthExpired, h.row(t, h.p2, h.zone1).State)
}

func TestDNSClusterHealthPendingTransferSurvivesFailedRead(t *testing.T) {
	h := newHealthHarness(t)
	h.set(func() { h.zones[h.p2][h.zone1] = secondary(0, 0) })
	h.poll(t)
	_, err := h.db.Exec(`UPDATE dns_cluster_zone_health SET first_pending_at = NOW() - interval '16 minutes'
		WHERE node_id = $1 AND zone = $2`, h.p2, h.zone1)
	require.NoError(t, err)
	h.set(func() { h.errs[h.p2] = errors.New("connection refused") })
	h.poll(t)
	require.Equal(t, DNSZoneHealthUnknown, h.row(t, h.p2, h.zone1).State)
	h.set(func() { delete(h.errs, h.p2) })
	h.poll(t)
	assert.Equal(t, DNSZoneHealthMissing, h.row(t, h.p2, h.zone1).State, "a failed read must not restart the first transfer window")
}

// A copy that never held contents waits for its first transfer:
// unknown without an alert, missing only once that lasted 15 minutes.
func TestDNSClusterHealthFirstTransferPending(t *testing.T) {
	h := newHealthHarness(t)
	h.startStage(t)
	h.settle(t)
	h.set(func() {
		h.zones[h.c] = map[string]*agentv1.ZoneHealthStatus{h.zone1: secondary(0, 0), h.zone2: secondary(0, 0)}
	})
	h.poll(t)
	adapter := alerts.NewDNSClusterAdapter(h.db)
	for _, zone := range []string{h.zone1, h.zone2} {
		r := h.row(t, h.c, zone)
		require.NotNil(t, r, zone)
		assert.Equal(t, DNSZoneHealthUnknown, r.State, zone)
		assert.Contains(t, r.Reason, "first transfer pending")
		assert.False(t, r.Serial.Valid)
	}
	assert.Empty(t, h.facts(t, &alerts.DNSClusterZoneMissingRule{Health: adapter}, time.Now()), "staging raises no error")

	var first time.Time
	require.NoError(t, h.db.QueryRow(`SELECT first_pending_at FROM dns_cluster_zone_health WHERE node_id = $1 AND zone = $2`,
		h.c, h.zone1).Scan(&first))
	h.poll(t)
	var again time.Time
	require.NoError(t, h.db.QueryRow(`SELECT first_pending_at FROM dns_cluster_zone_health WHERE node_id = $1 AND zone = $2`,
		h.c, h.zone1).Scan(&again))
	assert.True(t, first.Equal(again), "the first pending observation is kept")
	assert.Equal(t, DNSZoneHealthUnknown, h.row(t, h.c, h.zone1).State)

	// 14 minutes in: still pending.
	_, err := h.db.Exec(`UPDATE dns_cluster_zone_health SET first_pending_at = first_pending_at - interval '14 minutes' WHERE node_id = $1`, h.c)
	require.NoError(t, err)
	h.poll(t)
	assert.Equal(t, DNSZoneHealthUnknown, h.row(t, h.c, h.zone1).State)

	// 15 minutes in: the first transfer never completed.
	_, err = h.db.Exec(`UPDATE dns_cluster_zone_health SET first_pending_at = first_pending_at - interval '1 minute' WHERE node_id = $1`, h.c)
	require.NoError(t, err)
	h.poll(t)
	r := h.row(t, h.c, h.zone1)
	assert.Equal(t, DNSZoneHealthMissing, r.State)
	assert.Contains(t, r.Reason, "first transfer")
	_, ok := h.facts(t, &alerts.DNSClusterZoneMissingRule{Health: adapter}, time.Now())[clusterScope(h.c, h.zone1, "missing")]
	assert.True(t, ok)
	h.poll(t)
	assert.Equal(t, DNSZoneHealthMissing, h.row(t, h.c, h.zone1).State, "it stays missing, it does not restart the wait")

	h.set(func() { h.zones[h.c][h.zone1] = secondary(1, 600000) })
	h.poll(t)
	r = h.row(t, h.c, h.zone1)
	assert.Equal(t, DNSZoneHealthEqual, r.State)
	var pending sql.NullTime
	require.NoError(t, h.db.QueryRow(`SELECT first_pending_at FROM dns_cluster_zone_health WHERE node_id = $1 AND zone = $2`,
		h.c, h.zone1).Scan(&pending))
	assert.False(t, pending.Valid)
}

// A copy with contents whose expiry is not scheduled reports expires_in 0;
// it is compared by serial, never expired.
func TestDNSClusterHealthUnscheduledExpiryComparesSerial(t *testing.T) {
	h := newHealthHarness(t)
	h.set(func() { h.zones[h.p2][h.zone1] = secondary(1, 0) })
	h.poll(t)
	assert.Equal(t, DNSZoneHealthEqual, h.row(t, h.p2, h.zone1).State)
	h.set(func() { h.zones[h.p1][h.zone1] = master(2) })
	h.poll(t)
	r := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthBehind, r.State)
	assert.Equal(t, int64(1), r.Serial.Int64)
}

// A lag seen before an outage does not carry over: the lag window starts
// again once the copy can be compared.
func TestDNSClusterHealthLagClearedWhileUnknown(t *testing.T) {
	h := newHealthHarness(t)
	h.set(func() { h.zones[h.p1][h.zone1] = master(2) })
	h.poll(t)
	require.True(t, h.row(t, h.p2, h.zone1).FirstLagAt.Valid)
	h.set(func() { h.errs[h.p2] = errors.New("no route to host") })
	h.poll(t)
	r := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthUnknown, r.State)
	assert.False(t, r.FirstLagAt.Valid)
	h.set(func() { delete(h.errs, h.p2); delete(h.zones[h.p2], h.zone1) })
	h.poll(t)
	assert.False(t, h.row(t, h.p2, h.zone1).FirstLagAt.Valid, "missing clears it too")
}

// A primary whose zones cannot be read keeps the time it was first seen
// unknown across polls. After 15 minutes it alerts once per node: an
// error on the primary, a warning on the node that only holds copies.
// Both clear and resolve once the primary answers again.
func TestDNSClusterHealthUnknownWindowAndRecovery(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)
	require.False(t, h.row(t, h.p1, h.zone1).FirstUnknownAt.Valid)

	h.set(func() { h.errs[h.p1] = errors.New("knotc: connection refused") })
	h.poll(t)
	r := h.row(t, h.p1, h.zone1)
	assert.Equal(t, DNSZoneHealthUnknown, r.State)
	require.True(t, r.FirstUnknownAt.Valid)
	first := r.FirstUnknownAt.Time
	assert.True(t, h.row(t, h.p2, h.zone1).FirstUnknownAt.Valid)
	assert.False(t, h.row(t, h.p2, h.zone2).FirstUnknownAt.Valid, "a readable copy is not unknown")

	h.poll(t)
	assert.True(t, h.row(t, h.p1, h.zone1).FirstUnknownAt.Time.Equal(first), "a later poll keeps the first observation")

	adapter := alerts.NewDNSClusterAdapter(h.db)
	missing, err := adapter.DNSClusterZoneProblems(t.Context(), "missing", "expired")
	require.NoError(t, err)
	assert.Empty(t, missing, "unknown copies must not be loaded for the missing rule")

	// Move the stored sample back in time so the next poll can span
	// the window without making the test wait for it.
	_, err = h.db.Exec(`UPDATE dns_cluster_zone_health
		SET first_unknown_at = first_unknown_at - interval '15 minutes', checked_at = checked_at - interval '15 minutes'
		WHERE node_id IN ($1, $2) AND state = 'unknown'`, h.p1, h.p2)
	require.NoError(t, err)
	first = first.Add(-15 * time.Minute)
	clearAlerts(t, h.db, alerts.RuleDNSClusterZoneUnknown)
	var now time.Time
	ev, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
		Rules:    []alerts.Rule{&alerts.DNSClusterZoneUnknownRule{Health: adapter, After: 15 * time.Minute}},
		Alerts:   repo.NewAlertRepo(h.db),
		Interval: time.Minute,
		NowFn:    func() time.Time { return now },
	})
	require.NoError(t, err)
	primary, copies := clusterScope(h.p1, "node", "unknown"), clusterScope(h.p2, "node", "unknown")

	now = first.Add(15*time.Minute - time.Second)
	require.NoError(t, ev.Tick(t.Context()))
	assert.Equal(t, 0, openAlerts(t, h.db, alerts.RuleDNSClusterZoneUnknown, primary), "no alert before 15 minutes")

	now = first.Add(15 * time.Minute)
	require.NoError(t, ev.Tick(t.Context()))
	assert.Equal(t, 0, openAlerts(t, h.db, alerts.RuleDNSClusterZoneUnknown, primary), "a stalled poll cannot mature an unknown sample")

	h.poll(t)
	now = h.row(t, h.p1, h.zone1).CheckedAt
	require.NoError(t, ev.Tick(t.Context()))
	require.NoError(t, ev.Tick(t.Context()))
	assert.Equal(t, 1, openAlerts(t, h.db, alerts.RuleDNSClusterZoneUnknown, primary), "one deduplicated alert")
	assert.Equal(t, 1, openAlerts(t, h.db, alerts.RuleDNSClusterZoneUnknown, copies))
	var severity string
	require.NoError(t, h.db.QueryRow(`SELECT severity FROM alerts WHERE rule = $1 AND scope_key = $2 AND resolved_at IS NULL`,
		alerts.RuleDNSClusterZoneUnknown, primary).Scan(&severity))
	assert.Equal(t, "error", severity, "the node holds a primary copy")
	require.NoError(t, h.db.QueryRow(`SELECT severity FROM alerts WHERE rule = $1 AND scope_key = $2 AND resolved_at IS NULL`,
		alerts.RuleDNSClusterZoneUnknown, copies).Scan(&severity))
	assert.Equal(t, "warn", severity, "secondary copies keep answering")

	h.set(func() { delete(h.errs, h.p1) })
	h.poll(t)
	assert.False(t, h.row(t, h.p1, h.zone1).FirstUnknownAt.Valid)
	assert.False(t, h.row(t, h.p2, h.zone1).FirstUnknownAt.Valid)
	now = now.Add(5 * time.Minute)
	require.NoError(t, ev.Tick(t.Context()))
	assert.Equal(t, 0, openAlerts(t, h.db, alerts.RuleDNSClusterZoneUnknown, primary), "resolved on recovery")
	assert.Equal(t, 1, resolvedAlerts(t, h.db, alerts.RuleDNSClusterZoneUnknown, primary))
	assert.Equal(t, 0, openAlerts(t, h.db, alerts.RuleDNSClusterZoneUnknown, copies))
}

// During a rolling upgrade the lease can pass to a poller that only
// writes state and checked_at. Its polls must advance the same window.
func TestDNSClusterHealthUnknownWindowAcrossPollerVersions(t *testing.T) {
	h := newHealthHarness(t)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	record := func(state string, minutes int) sql.NullTime {
		t.Helper()
		var since sql.NullTime
		err := h.db.QueryRow(`INSERT INTO dns_cluster_zone_health (node_id, zone, state, checked_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (node_id, zone) DO UPDATE SET state = EXCLUDED.state, checked_at = EXCLUDED.checked_at
			RETURNING first_unknown_at`, h.p1, h.zone1, state, at.Add(time.Duration(minutes)*time.Minute)).Scan(&since)
		require.NoError(t, err)
		return since
	}
	assert.True(t, record(DNSZoneHealthUnknown, 0).Time.Equal(at), "first poll starts the window")
	assert.True(t, record(DNSZoneHealthUnknown, 5).Time.Equal(at), "a second poll retains the start")
	assert.False(t, record(DNSZoneHealthEqual, 10).Valid, "recovery clears the window")
	assert.True(t, record(DNSZoneHealthUnknown, 15).Time.Equal(at.Add(15*time.Minute)), "a recurrence starts a new window")
}

func TestDNSClusterHealthAheadAndInconsistent(t *testing.T) {
	h := newHealthHarness(t)
	h.set(func() {
		h.zones[h.p1][h.zone1] = master(2)
		h.zones[h.p2][h.zone1] = secondary(3, 600000)
		h.zones[h.p2][h.zone2] = master(1)
		h.zones[h.p1][h.zone2] = secondary(1+1<<31, 600000)
	})
	h.poll(t)
	ahead := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthAhead, ahead.State)
	assert.Contains(t, ahead.Reason, "ahead")
	assert.True(t, ahead.FirstLagAt.Valid)
	half := h.row(t, h.p1, h.zone2)
	assert.Equal(t, DNSZoneHealthAhead, half.State, "an undefined RFC 1982 order is reported as ahead")
	assert.Contains(t, half.Reason, "inconsistent")
}

// Lag is persisted from its first observation, alerts only after 15
// minutes, and resolves once the copy is equal again.
func TestDNSClusterHealthLagWindowAndRecovery(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)
	h.set(func() { h.zones[h.p1][h.zone1] = master(2) })
	h.poll(t)
	r := h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthBehind, r.State)
	assert.Contains(t, r.Reason, "behind")
	require.True(t, r.FirstLagAt.Valid)
	first := r.FirstLagAt.Time

	h.poll(t)
	r = h.row(t, h.p2, h.zone1)
	assert.True(t, r.FirstLagAt.Time.Equal(first), "a later poll keeps the first observation")
	assert.Equal(t, int64(1), r.LastOKSerial.Int64)

	alertRepo := repo.NewAlertRepo(h.db)
	clearAlerts(t, h.db, alerts.RuleDNSClusterZoneLag)
	var now time.Time
	ev, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
		Rules:    []alerts.Rule{&alerts.DNSClusterZoneLagRule{Health: alerts.NewDNSClusterAdapter(h.db), Threshold: 15 * time.Minute}},
		Alerts:   alertRepo,
		Interval: time.Minute,
		NowFn:    func() time.Time { return now },
	})
	require.NoError(t, err)
	scope := clusterScope(h.p2, h.zone1, "lag")

	now = first.Add(15*time.Minute - time.Second)
	require.NoError(t, ev.Tick(t.Context()))
	assert.Equal(t, 0, openAlerts(t, h.db, alerts.RuleDNSClusterZoneLag, scope), "no alert before 15 minutes")

	now = first.Add(15 * time.Minute)
	require.NoError(t, ev.Tick(t.Context()))
	require.NoError(t, ev.Tick(t.Context()))
	assert.Equal(t, 1, openAlerts(t, h.db, alerts.RuleDNSClusterZoneLag, scope), "one deduplicated warning")

	h.set(func() { h.zones[h.p2][h.zone1] = secondary(2, 600000) })
	h.poll(t)
	r = h.row(t, h.p2, h.zone1)
	assert.Equal(t, DNSZoneHealthEqual, r.State)
	assert.False(t, r.FirstLagAt.Valid)
	assert.Equal(t, int64(2), r.LastOKSerial.Int64)
	now = now.Add(5 * time.Minute)
	require.NoError(t, ev.Tick(t.Context()))
	assert.Equal(t, 0, openAlerts(t, h.db, alerts.RuleDNSClusterZoneLag, scope), "resolved on recovery")
	assert.Equal(t, 1, resolvedAlerts(t, h.db, alerts.RuleDNSClusterZoneLag, scope))
}

// A missing zone keeps one alert across polls and resolves on recovery.
func TestDNSClusterHealthMissingAlertDedupAndRecovery(t *testing.T) {
	h := newHealthHarness(t)
	clearAlerts(t, h.db, alerts.RuleDNSClusterZoneMissing)
	ev, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
		Rules:    []alerts.Rule{&alerts.DNSClusterZoneMissingRule{Health: alerts.NewDNSClusterAdapter(h.db)}},
		Alerts:   repo.NewAlertRepo(h.db),
		Interval: time.Minute,
	})
	require.NoError(t, err)
	scope := clusterScope(h.p2, h.zone1, "missing")

	h.set(func() { delete(h.zones[h.p2], h.zone1) })
	for range 2 {
		h.poll(t)
		require.NoError(t, ev.Tick(t.Context()))
	}
	assert.Equal(t, 1, openAlerts(t, h.db, alerts.RuleDNSClusterZoneMissing, scope))

	h.set(func() { h.zones[h.p2][h.zone1] = secondary(1, 600000) })
	h.poll(t)
	require.NoError(t, ev.Tick(t.Context()))
	assert.Equal(t, 0, openAlerts(t, h.db, alerts.RuleDNSClusterZoneMissing, scope))
	assert.Equal(t, 1, resolvedAlerts(t, h.db, alerts.RuleDNSClusterZoneMissing, scope))
}

func clearAlerts(t *testing.T, db *sql.DB, rule string) {
	t.Helper()
	clear := func() { _, _ = db.Exec(`DELETE FROM alerts WHERE rule = $1`, rule) }
	clear()
	t.Cleanup(clear)
}

func openAlerts(t *testing.T, db *sql.DB, rule, scope string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM alerts WHERE rule = $1 AND scope_key = $2 AND resolved_at IS NULL`, rule, scope).Scan(&n))
	return n
}

func resolvedAlerts(t *testing.T, db *sql.DB, rule, scope string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM alerts WHERE rule = $1 AND scope_key = $2 AND resolved_at IS NOT NULL`, rule, scope).Scan(&n))
	return n
}

// A failed apply is recorded on each zone row and raises the apply alert
// once it persisted for a poll interval; it clears after a success.
func TestDNSClusterHealthFailedApply(t *testing.T) {
	h := newHealthHarness(t)
	_, err := h.db.Exec(`UPDATE dns_cluster_node_state SET last_state = 'failed', last_reason = 'knotc commit failed', attempts = 2
		WHERE node_id = $1`, h.p1)
	require.NoError(t, err)
	h.poll(t)
	assert.Equal(t, "failed", h.row(t, h.p1, h.zone1).ApplyState.String)
	assert.Equal(t, "failed", h.row(t, h.p1, h.zone2).ApplyState.String)

	rule := &alerts.DNSClusterApplyFailedRule{Health: alerts.NewDNSClusterAdapter(h.db), After: 5 * time.Minute}
	scope := clusterScope(h.p1, "node", "apply_failed")
	assert.NotContains(t, h.facts(t, rule, time.Now()), scope, "not on the first observation")
	f, ok := h.facts(t, rule, time.Now().Add(5*time.Minute+time.Second))[scope]
	require.True(t, ok, "alerts once it lasted a poll interval")
	assert.Contains(t, f.Message, "knotc commit failed")

	_, err = h.db.Exec(`UPDATE dns_cluster_node_state SET last_state = 'applied', last_reason = '', attempts = 0 WHERE node_id = $1`, h.p1)
	require.NoError(t, err)
	assert.NotContains(t, h.facts(t, rule, time.Now().Add(time.Hour)), scope, "a success clears it")
}

func TestDNSClusterHealthPendingPin(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)
	ids := repo.NewNodeDNSIdentityRepo(h.db).WithReconcileTrigger(repo.MarkDNSClusterPinChanged)
	report := func(node uuid.UUID, pin []byte) {
		t.Helper()
		_, err := ids.ReplaceFromHeartbeat(t.Context(), node, &panelv1.DNSClusterIdentity{
			State: panelv1.DNSClusterNodeState_DNS_CLUSTER_NODE_STATE_READY, TlsPin: pin,
		})
		require.NoError(t, err)
	}
	rule := &alerts.DNSClusterBlockedRule{Health: alerts.NewDNSClusterAdapter(h.db), After: 5 * time.Minute}
	scope := clusterScope(h.p1, "node", "pin_pending")
	next := seqBytes(0x7a)
	id, err := ids.Get(t.Context(), h.p1)
	require.NoError(t, err)
	require.NotNil(t, id)
	report(h.p1, next)
	f, ok := h.facts(t, rule, time.Now())[scope]
	require.True(t, ok, "a pending key alerts at once")
	assert.Equal(t, "error", f.Severity)

	report(h.p1, id.ApprovedPin)
	assert.NotContains(t, h.facts(t, rule, time.Now()), scope, "reporting the approved key clears it")
	report(h.p1, next)
	assert.Contains(t, h.facts(t, rule, time.Now()), scope, "another mismatch reopens it")
	require.NoError(t, ids.ApprovePendingPin(t.Context(), h.p1, h.admin, next))
	assert.NotContains(t, h.facts(t, rule, time.Now()), scope, "approval clears it")

	// The health poll can see a candidate before its first reconcile.
	h.startStage(t)
	_, err = h.db.Exec(`DELETE FROM dns_cluster_node_state WHERE node_id = $1`, h.c)
	require.NoError(t, err)
	report(h.c, next)
	h.poll(t)
	scope = clusterScope(h.c, "node", "pin_pending")
	assert.Contains(t, h.facts(t, rule, time.Now()), scope, "a participant without an apply row alerts")
	require.NoError(t, repo.NewDNSClusterStateRepo(h.db, clusterTestKeyringStatic()).FoldMarks(t.Context()))
	assert.Contains(t, h.facts(t, rule, time.Now()), scope, "an idle first apply row still alerts")
}

// An agent reporting blocked (for example the CSM port 853 rule) raises
// the blocked alert with its reason once it lasted a poll interval; one
// heartbeat right after start does not.
func TestDNSClusterHealthBlockedAgent(t *testing.T) {
	h := newHealthHarness(t)
	const reason = "port 853 open to everyone: set firewall.tcp_in (and tcp6_in if used) explicitly without 853"
	h.poll(t)
	_, err := h.db.Exec(`UPDATE node_dns_identity SET state = 'blocked', reason = $2 WHERE node_id = $1`, h.p2, reason)
	require.NoError(t, err)
	rule := &alerts.DNSClusterBlockedRule{Health: alerts.NewDNSClusterAdapter(h.db), After: 5 * time.Minute}
	scope := clusterScope(h.p2, "node", "prerequisites")
	assert.NotContains(t, h.facts(t, rule, time.Now()), scope)
	f, ok := h.facts(t, rule, time.Now().Add(5*time.Minute+time.Second))[scope]
	require.True(t, ok)
	assert.Contains(t, f.Message, reason)

	// The same state on the next heartbeat keeps its start time.
	var since time.Time
	require.NoError(t, h.db.QueryRow(`SELECT state_changed_at FROM node_dns_identity WHERE node_id = $1`, h.p2).Scan(&since))
	_, err = h.db.Exec(`UPDATE node_dns_identity SET state = 'blocked', reported_at = NOW() WHERE node_id = $1`, h.p2)
	require.NoError(t, err)
	var again time.Time
	require.NoError(t, h.db.QueryRow(`SELECT state_changed_at FROM node_dns_identity WHERE node_id = $1`, h.p2).Scan(&again))
	assert.True(t, since.Equal(again))

	_, err = h.db.Exec(`UPDATE node_dns_identity SET state = 'ready', reason = '' WHERE node_id = $1`, h.p2)
	require.NoError(t, err)
	assert.NotContains(t, h.facts(t, rule, time.Now().Add(time.Hour)), scope, "recovery clears it")
}

// A deletion a node has not confirmed, with an error, raises a cleanup
// alert for that zone once it lasted a poll interval and is reported.
func TestDNSClusterHealthPendingCleanup(t *testing.T) {
	h := newHealthHarness(t)
	zone := uniqueZoneName("gone")
	deletion := uuid.New()
	_, err := h.db.Exec(`INSERT INTO dns_cluster_tombstones (deletion_id, zone, node_id, account_id, is_primary, tenant_deleted,
		primary_delete, attempts, last_error) VALUES ($1, $2, $3, $4, false, false, 'none', 3, 'the node still answers for the zone')`,
		deletion, zone, h.p2, uuid.New())
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM dns_cluster_tombstones WHERE deletion_id = $1`, deletion) })

	rule := &alerts.DNSClusterApplyFailedRule{Health: alerts.NewDNSClusterAdapter(h.db), After: 5 * time.Minute}
	scope := clusterScope(h.p2, zone, "cleanup")
	assert.NotContains(t, h.facts(t, rule, time.Now()), scope)
	f, ok := h.facts(t, rule, time.Now().Add(5*time.Minute+time.Second))[scope]
	require.True(t, ok)
	assert.Contains(t, f.Message, "the node still answers for the zone")

	rep, err := h.svc.Report(t.Context())
	require.NoError(t, err)
	require.Len(t, rep.Deletions[h.p2], 1)
	assert.Equal(t, zone, rep.Deletions[h.p2][0].Zone)
	assert.Equal(t, "the node still answers for the zone", rep.Deletions[h.p2][0].LastError)
}

// A change of publishers or zone primaries during a sample discards the
// whole sample; after three invalidations the poll waits for the next one.
func TestDNSClusterHealthOwnershipChangeInvalidatesSample(t *testing.T) {
	t.Run("publisher set changes once", func(t *testing.T) {
		h := newHealthHarness(t)
		var once sync.Once
		h.set(func() {
			h.onRead = func(uuid.UUID) {
				once.Do(func() { useClusterFleet(t, h.db, 2, h.p1, h.p2) })
			}
		})
		h.poll(t)
		assert.Equal(t, 4, h.readCount(), "the first sample was discarded and read again")
		assert.Equal(t, 4, h.rowCount(t))
		assert.Empty(t, h.pollState(t).LastError)
	})

	t.Run("zone primary changes every sample", func(t *testing.T) {
		h := newHealthHarness(t)
		h.poll(t)
		before := h.row(t, h.p2, h.zone1)
		// An unconfirmed zone whose account moves between nodes on every read.
		extra := uniqueZoneName("moving")
		seedClusterZone(t, h.db, h.p1, extra, "active")
		var account uuid.UUID
		require.NoError(t, h.db.QueryRow(`SELECT account_id FROM domains WHERE name = $1`, extra).Scan(&account))
		target := []uuid.UUID{h.p2, h.p1}
		moves := 0
		h.set(func() {
			h.onRead = func(id uuid.UUID) {
				if id != h.p1 {
					return
				}
				_, err := h.db.Exec(`UPDATE accounts SET node_id = $2 WHERE id = $1`, account, target[moves%2])
				require.NoError(t, err)
				moves++
			}
			h.zones[h.p2][h.zone1] = secondary(9, 600000)
		})
		start := time.Now()
		h.makePollDue(t)
		require.ErrorContains(t, h.svc.Pass(t.Context(), "test"), "ownership changed")
		assert.Equal(t, 3, moves, "three samples were read")
		after := h.row(t, h.p2, h.zone1)
		assert.Equal(t, before.State, after.State, "no sample was written")
		assert.True(t, before.CheckedAt.Equal(after.CheckedAt))
		assert.Nil(t, h.row(t, h.p1, extra))
		p := h.pollState(t)
		assert.Contains(t, p.LastError, "ownership changed")
		assert.False(t, p.Claimed)
		assert.WithinDuration(t, start.Add(dnsHealthInterval), p.NextPollAt, time.Minute, "retried at the next poll")
	})
}

// The report carries the persisted rows, apply results, pending
// publications and which peers have not applied an approved pin yet.
func TestDNSClusterHealthReport(t *testing.T) {
	h := newHealthHarness(t)
	h.poll(t)
	_, err := h.db.Exec(`UPDATE dns_zones SET publication_wait_reason = 'waiting for primary', publication_last_error = 'probe failed'
		WHERE id = $1`, h.z1)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = h.db.Exec(`UPDATE dns_zones SET publication_wait_reason = '', publication_last_error = '' WHERE id = $1`, h.z1)
	})

	rep, err := h.svc.Report(t.Context())
	require.NoError(t, err)
	require.NotNil(t, rep.LastPollAt)
	require.NotNil(t, rep.NextPollAt)
	byKey := map[string]DNSClusterZoneHealth{}
	for _, z := range rep.Zones {
		byKey[z.NodeID.String()+"/"+z.Zone] = z
	}
	sec := byKey[h.p2.String()+"/"+h.zone1]
	assert.Equal(t, DNSZoneHealthEqual, sec.State)
	assert.Equal(t, "slave", sec.Type)
	assert.Equal(t, "master", byKey[h.p1.String()+"/"+h.zone1].Type)
	require.NotNil(t, sec.LastOKAt)
	require.NotNil(t, sec.ExpiresIn)
	assert.Equal(t, int64(600000), *sec.ExpiresIn)
	assert.False(t, sec.CheckedAt.IsZero())
	apply := rep.Apply[h.p1]
	assert.Equal(t, "applied", apply.State)
	assert.Equal(t, clusterState(t, h.db, h.p1).AppliedGeneration, apply.AppliedGeneration)
	var pub *DNSClusterPublicationStatus
	for i := range rep.Publications {
		if rep.Publications[i].Zone == h.zone1 {
			pub = &rep.Publications[i]
		}
	}
	require.NotNil(t, pub)
	assert.Equal(t, "waiting for primary", pub.WaitReason)
	assert.Equal(t, "probe failed", pub.LastError)
	assert.Empty(t, rep.Interrupted[h.p1])
	assert.True(t, rep.Clustered, "two publishers serve the fleet now")

	// Trusting p1's first pin at enrollment is no approval: nothing was
	// interrupted.
	_, err = h.db.Exec(`UPDATE node_dns_identity SET pin_approved_at = NOW() + interval '1 second', pin_approved_by = NULL
		WHERE node_id = $1`, h.p1)
	require.NoError(t, err)
	rep, err = h.svc.Report(t.Context())
	require.NoError(t, err)
	assert.Empty(t, rep.Interrupted[h.p1], "first trust interrupts nothing")

	// An operator approved p1's new pin after p2 last applied: transfers
	// between them are interrupted until p2 applies a snapshot carrying it.
	_, err = h.db.Exec(`UPDATE node_dns_identity SET pin_approved_by = $2 WHERE node_id = $1`, h.p1, seedPinApprover(t, h.db))
	require.NoError(t, err)
	rep, err = h.svc.Report(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []uuid.UUID{h.p2}, rep.Interrupted[h.p1])
	_, err = h.db.Exec(`UPDATE dns_cluster_node_state SET applied_at = NOW() + interval '2 seconds' WHERE node_id = $1`, h.p2)
	require.NoError(t, err)
	rep, err = h.svc.Report(t.Context())
	require.NoError(t, err)
	assert.Empty(t, rep.Interrupted[h.p1])
	assert.Empty(t, rep.Interrupted[h.c], "a node outside the cluster has no peers")
}

func TestDNSClusterHealthPinApprovalDuringApply(t *testing.T) {
	h := newHealthHarness(t)
	newPin := bytes.Repeat([]byte{0x77}, 32)
	_, err := h.db.Exec(`UPDATE node_dns_identity SET approved_pin = $2, pin_approved_at = NOW(), pin_approved_by = $3
		WHERE node_id = $1`, h.p1, newPin, seedPinApprover(t, h.db))
	require.NoError(t, err)
	// An in-flight request still carries the old pin even if it completes
	// after approval. Its timestamp is not evidence of pin convergence.
	_, err = h.db.Exec(`UPDATE dns_cluster_node_state SET applied_at = NOW() + interval '1 second' WHERE node_id = $1`, h.p2)
	require.NoError(t, err)
	rep, err := h.svc.Report(t.Context())
	require.NoError(t, err)
	require.Empty(t, rep.ClusterError)
	assert.Equal(t, []uuid.UUID{h.p2}, rep.Interrupted[h.p1])
	st := clusterState(t, h.db, h.p2)
	req, err := appliedRequest(st)
	require.NoError(t, err)
	found := false
	for _, peer := range req.GetPeers() {
		if peer.GetNodeId() == h.p1.String() {
			peer.Pins = [][]byte{newPin}
			found = true
		}
	}
	require.True(t, found)
	raw, err := proto.Marshal(req)
	require.NoError(t, err)
	sealed, err := clusterTestKeyringStatic().Encrypt(raw)
	require.NoError(t, err)
	_, err = h.db.Exec(`UPDATE dns_cluster_node_state SET applied_request_enc = $2 WHERE node_id = $1`, h.p2, sealed)
	require.NoError(t, err)
	rep, err = h.svc.Report(t.Context())
	require.NoError(t, err)
	require.Empty(t, rep.ClusterError)
	assert.Empty(t, rep.Interrupted[h.p1], "an applied snapshot with the approved pin clears the interruption")
}

// Node alerts cover only the nodes the latest poll found in the cluster:
// a canceled candidate and a former participant that keep reporting the
// port 853 prerequisite stop alerting; a current participant still does.
func TestDNSClusterHealthNodeAlertsOnlyForParticipants(t *testing.T) {
	h := newHealthHarness(t)
	ctx := t.Context()
	const reason = "port 853 open to everyone: set firewall.tcp_in (and tcp6_in if used) explicitly without 853"
	adapter := alerts.NewDNSClusterAdapter(h.db)
	blocked := &alerts.DNSClusterBlockedRule{Health: adapter, After: 5 * time.Minute}
	later := func() time.Time { return time.Now().Add(5*time.Minute + time.Second) }
	prereq := func(ids ...uuid.UUID) {
		for _, id := range ids {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET state = 'prerequisites_missing', reason = $2 WHERE node_id = $1`, id, reason)
			require.NoError(t, err)
		}
	}

	// A former participant: cluster state from an earlier membership.
	former := seedReadyClusterNode(t, h.db, "198.51.100.64", "", 0x64)
	sealed, err := clusterTestKeyringStatic().Encrypt([]byte{})
	require.NoError(t, err)
	_, err = h.db.Exec(`INSERT INTO dns_cluster_node_state (node_id, desired_generation, desired_digest, desired_request_enc,
		applied_generation, last_state, last_reason, attempts) VALUES ($1, 3, $2, $3, 3, 'waiting', $4, 2)`,
		former, bytes.Repeat([]byte{7}, 32), sealed, reason)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM dns_cluster_node_state WHERE node_id = $1`, former) })

	h.startStage(t)
	h.settle(t)
	prereq(h.c, former)
	h.poll(t)
	facts := h.facts(t, blocked, later())
	assert.Contains(t, facts, clusterScope(h.c, "node", "prerequisites"), "a staged candidate is a participant")
	got, err := blocked.Evaluate(ctx, later())
	require.NoError(t, err)
	for _, f := range got {
		assert.NotEqual(t, former, *f.NodeID, "a former participant does not alert: %s", f.ScopeKey)
	}

	require.NoError(t, h.stage.Cancel(ctx, h.admin))
	h.settle(t)
	h.heartbeat(t, "standalone", h.c)
	require.NoError(t, h.stage.Pass(ctx))
	require.Equal(t, "canceled", h.job(t).Phase)
	prereq(h.c) // real CSM keeps 853 in tcp_in
	_, err = h.db.Exec(`UPDATE dns_cluster_node_state SET attempts = 1, last_state = 'waiting', last_reason = $2 WHERE node_id = $1`, h.c, reason)
	require.NoError(t, err)
	prereq(h.p2)
	h.poll(t)
	facts = h.facts(t, blocked, later())
	assert.NotContains(t, facts, clusterScope(h.c, "node", "prerequisites"), "the canceled candidate stopped alerting")
	assert.NotContains(t, facts, clusterScope(h.c, "node", "waiting"))
	assert.Contains(t, facts, clusterScope(h.p2, "node", "prerequisites"), "a current participant still alerts")
	applyRule := &alerts.DNSClusterApplyFailedRule{Health: adapter, After: 5 * time.Minute}
	applyFacts := h.facts(t, applyRule, later())
	assert.NotContains(t, applyFacts, clusterScope(h.c, "node", "apply_failed"), "waiting is not a failed cleanup")

	// Its withdrawal is a cleanup the cluster still owes: a rejected one
	// raises apply_failed, while its missing prerequisites stay quiet.
	_, err = h.db.Exec(`UPDATE dns_cluster_node_state SET attempts = 0, last_state = 'rejected',
		last_reason = 'agent rejected the snapshot: bad peer' WHERE node_id = $1`, h.c)
	require.NoError(t, err)
	applyFacts = h.facts(t, applyRule, later())
	f, ok := applyFacts[clusterScope(h.c, "node", "apply_failed")]
	require.True(t, ok, "a rejected withdrawal alerts")
	assert.Contains(t, f.Message, "bad peer")
	assert.NotContains(t, h.facts(t, blocked, later()), clusterScope(h.c, "node", "prerequisites"))
}

// Without a cluster (one publisher, standalone or after a cluster
// dissolved) the poll still succeeds: rows follow the zones, the
// participant set empties and node alerts of former members resolve.
func TestDNSClusterHealthStandaloneAndDissolvedCluster(t *testing.T) {
	h := newHealthHarness(t)
	adapter := alerts.NewDNSClusterAdapter(h.db)
	blocked := &alerts.DNSClusterBlockedRule{Health: adapter, After: 5 * time.Minute}
	later := time.Now().Add(5*time.Minute + time.Second)
	h.poll(t)
	assert.Equal(t, 4, h.rowCount(t))
	_, err := h.db.Exec(`UPDATE node_dns_identity SET state = 'prerequisites_missing', reason = 'CSM firewall is not enabled'
		WHERE node_id = $1`, h.p2)
	require.NoError(t, err)
	assert.Contains(t, h.facts(t, blocked, later), clusterScope(h.p2, "node", "prerequisites"))

	useClusterFleet(t, h.db, 2, h.p1)
	h.makePollDue(t)
	require.NoError(t, h.svc.Pass(t.Context(), "test"), "a poll without a cluster succeeds")
	p := h.pollState(t)
	assert.Empty(t, p.LastError)
	assert.True(t, p.LastPollAt.Valid)
	var members []string
	require.NoError(t, h.db.QueryRow(`SELECT participants::text[] FROM dns_cluster_health_poll`).Scan(pq.Array(&members)))
	assert.Empty(t, members)
	assert.Equal(t, 2, h.rowCount(t), "only each zone on its primary")
	assert.Equal(t, DNSZoneHealthEqual, h.row(t, h.p1, h.zone1).State)
	assert.Nil(t, h.row(t, h.p2, h.zone1), "the copy on the former publisher is gone")
	assert.NotContains(t, h.facts(t, blocked, later), clusterScope(h.p2, "node", "prerequisites"), "the former member's alert resolves")
}

// A node that takes no part settles with no retry state left, so a wait
// recorded while it was a candidate cannot keep alerting.
func TestDNSClusterNonParticipantSettlesIdle(t *testing.T) {
	db := clusterTestDB(t)
	p1, p2, m := twoPublishers(t, db)
	n := seedReadyClusterNode(t, db, "198.51.100.13", "", 0x43)
	h := newClusterHarness(t, db, m, p1, p2, n)
	_, err := db.Exec(`INSERT INTO dns_cluster_node_state (node_id, last_state, last_reason, attempts, dirty_revision,
		reconciled_revision, next_attempt_at) VALUES ($1, 'waiting', 'CSM firewall is not enabled', 3, 1, 0, NOW())`, n)
	require.NoError(t, err)
	require.NoError(t, h.r.ReconcileNode(t.Context(), n))
	st := clusterState(t, db, n)
	assert.False(t, st.Dirty())
	assert.Equal(t, repo.DNSClusterStateIdle, st.LastState)
	assert.Empty(t, st.LastReason)
	assert.Zero(t, st.Attempts)
	var since sql.NullTime
	require.NoError(t, db.QueryRow(`SELECT problem_since FROM dns_cluster_node_state WHERE node_id = $1`, n).Scan(&since))
	assert.False(t, since.Valid)
}

// seedPinApprover adds an operator who approves a replacement pin.
func seedPinApprover(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $2, 'x', 'owner')`, id, id.String())
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, id) })
	return id
}

// A zone primary that cannot take part is not silently skipped: its zones
// count as missing on every publisher with the cause, and the node itself
// alerts with the reason it is left out.
func TestDNSClusterHealthIneligiblePrimary(t *testing.T) {
	h := newHealthHarness(t)
	zone := uniqueZoneName("left-out")
	seedClusterZone(t, h.db, h.c, zone, "active")
	setClusterHealth(t, h.db, h.c, "1.1.0", false)
	h.settle(t)
	h.set(func() { h.zones[h.c] = map[string]*agentv1.ZoneHealthStatus{zone: master(7)} })
	h.poll(t)

	prim := h.row(t, h.c, zone)
	require.NotNil(t, prim)
	assert.Equal(t, DNSZoneHealthEqual, prim.State)
	for _, p := range []uuid.UUID{h.p1, h.p2} {
		r := h.row(t, p, zone)
		require.NotNil(t, r, "publisher %s has a row for the zone", p)
		assert.Equal(t, DNSZoneHealthMissing, r.State)
		assert.Contains(t, r.Reason, "does not report dns_cluster_v1")
	}
	adapter := alerts.NewDNSClusterAdapter(h.db)
	later := time.Now().Add(5*time.Minute + time.Second)
	missing := h.facts(t, &alerts.DNSClusterZoneMissingRule{Health: adapter}, later)
	assert.Contains(t, missing, clusterScope(h.p2, zone, DNSZoneHealthMissing))
	f, ok := h.facts(t, &alerts.DNSClusterBlockedRule{Health: adapter, After: 5 * time.Minute}, later)[clusterScope(h.c, "node", "waiting")]
	require.True(t, ok, "the node shows as blocked")
	assert.Contains(t, f.Message, "does not report dns_cluster_v1")
}
