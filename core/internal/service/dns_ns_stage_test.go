package service

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/alerts"
	"github.com/pidginhost/phpanel/core/internal/dnsprobe"
	mw "github.com/pidginhost/phpanel/core/internal/middleware"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// ---------------------------------------------------------------------------
// Activation readiness and the address gate (no database)
// ---------------------------------------------------------------------------

func readyIdentity() *models.NodeDNSIdentity {
	pin := seqBytes(1)
	return &models.NodeDNSIdentity{ReportedPin: pin, ApprovedPin: pin, KnotVersion: "3.4.2", KnotTLS: true,
		CSMTCPInAllow: true, CSMFirewallActive: true, CSMIPv6Filtering: true, State: models.DNSIdentityStateReady,
		DesiredGeneration: 4, AppliedGeneration: 4, ReportedAt: time.Now()}
}

func appliedState() *repo.DNSClusterNodeState {
	return &repo.DNSClusterNodeState{DesiredGeneration: 4, AppliedGeneration: 4, DesiredDigest: seqBytes(9),
		LastState: repo.DNSClusterStateApplied}
}

func TestActivationReady(t *testing.T) {
	now := time.Now()
	node := &models.Node{IPAddress: "192.0.2.5"}
	health := &models.NodeHealth{ReceivedAt: now, Capabilities: []string{models.DNSClusterCapability}}
	ok, reasons := ActivationReady(readyIdentity(), node, health, appliedState(), seqBytes(9), now, time.Minute)
	require.True(t, ok, reasons)

	cases := map[string]struct {
		identity func(*models.NodeDNSIdentity)
		state    func(*repo.DNSClusterNodeState)
		digest   []byte
		want     string
	}{
		"blocked": {identity: func(i *models.NodeDNSIdentity) {
			i.State, i.Reason = models.DNSIdentityStateBlocked, "port 853 open to everyone"
		}, want: "agent reports blocked: port 853 open to everyone"},
		"degraded": {identity: func(i *models.NodeDNSIdentity) {
			i.State, i.Reason = models.DNSIdentityStateDegraded, "peer probe failed"
		}, want: "agent reports degraded: peer probe failed"},
		"configuring": {identity: func(i *models.NodeDNSIdentity) { i.State = models.DNSIdentityStateConfiguring }, want: "agent reports configuring"},
		"prerequisites missing": {identity: func(i *models.NodeDNSIdentity) {
			i.State, i.Reason = models.DNSIdentityStatePrerequisitesMissing, "knot too old"
		}, want: "knot too old"},
		"invalid identity": {identity: func(i *models.NodeDNSIdentity) { i.State, i.Reason = models.DNSIdentityStateInvalid, "bad pin" }, want: "invalid identity: bad pin"},
		"standalone":       {identity: func(i *models.NodeDNSIdentity) { i.State = models.DNSIdentityStateStandalone }, want: "agent reports standalone"},
		"pending pin":      {identity: func(i *models.NodeDNSIdentity) { i.PendingPin = seqBytes(7) }, want: "a new transfer identity is waiting for approval"},
		"firewall off":     {identity: func(i *models.NodeDNSIdentity) { i.CSMFirewallActive = false }, want: "CSM firewall is not enabled"},
		"old knot":         {identity: func(i *models.NodeDNSIdentity) { i.KnotVersion = "3.3.5" }, want: "Knot 3.4 or newer"},
		"heartbeat behind": {identity: func(i *models.NodeDNSIdentity) { i.AppliedGeneration = 3 }, want: "agent heartbeat reports applied generation 3, expected 4"},
		"nothing sent":     {state: func(s *repo.DNSClusterNodeState) { s.DesiredGeneration = 0 }, want: "no cluster snapshot sent yet"},
		"newer snapshot":   {digest: seqBytes(10), want: "a newer cluster snapshot is pending"},
		"dirty":            {state: func(s *repo.DNSClusterNodeState) { s.DirtyRevision = 1 }, want: "a newer cluster snapshot is pending"},
		"not applied": {state: func(s *repo.DNSClusterNodeState) {
			s.AppliedGeneration, s.LastState, s.LastReason = 3, repo.DNSClusterStateFailed, "knotc failed"
		}, want: "cluster snapshot 4 is not applied (failed: knotc failed)"},
		"conflicts":    {state: func(s *repo.DNSClusterNodeState) { s.ConflictCount = 2 }, want: "2 conflicts"},
		"failed zones": {state: func(s *repo.DNSClusterNodeState) { s.FailedZones = 1 }, want: "1 failed zones"},
		"incompatible": {state: func(s *repo.DNSClusterNodeState) { s.Incompatible, s.IncompatibleVersion = true, "1.1.0" }, want: "agent 1.1.0 does not implement"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			id, st, digest := readyIdentity(), appliedState(), seqBytes(9)
			if tc.identity != nil {
				tc.identity(id)
			}
			if tc.state != nil {
				tc.state(st)
			}
			if tc.digest != nil {
				digest = tc.digest
			}
			ok, reasons := ActivationReady(id, node, health, st, digest, now, time.Minute)
			assert.False(t, ok)
			assert.Contains(t, strings.Join(reasons, "; "), tc.want)
		})
	}
	ok, reasons = ActivationReady(nil, node, health, appliedState(), seqBytes(9), now, time.Minute)
	assert.False(t, ok, "no identity never activates")
	assert.Contains(t, strings.Join(reasons, "; "), "no DNS cluster identity reported")
}

func TestNSAddressGate(t *testing.T) {
	v4, v6 := netip.MustParseAddr("192.0.2.30"), netip.MustParseAddr("2001:db8::30")
	both := []netip.Addr{v4, v6}
	good := dnsprobe.NameserverResult{A: []netip.Addr{v4}, AAAA: []netip.Addr{v6}, GlueRequired: true, Glue: both}
	cases := map[string]struct {
		res   dnsprobe.NameserverResult
		probe map[netip.Addr]error
		want  []string
	}{
		"matching":            {res: good},
		"glue not needed":     {res: dnsprobe.NameserverResult{A: []netip.Addr{v4}, AAAA: []netip.Addr{v6}}},
		"A/AAAA mismatch":     {res: dnsprobe.NameserverResult{A: []netip.Addr{netip.MustParseAddr("192.0.2.31")}, AAAA: []netip.Addr{v6}}, want: []string{"ns3.example.com resolves to 192.0.2.31, 2001:db8::30, expected 192.0.2.30, 2001:db8::30"}},
		"extra address":       {res: dnsprobe.NameserverResult{A: []netip.Addr{v4, netip.MustParseAddr("192.0.2.31")}, AAAA: []netip.Addr{v6}}, want: []string{"resolves to"}},
		"missing AAAA":        {res: dnsprobe.NameserverResult{A: []netip.Addr{v4}}, want: []string{"resolves to 192.0.2.30, expected"}},
		"CNAME":               {res: dnsprobe.NameserverResult{CNAME: true}, want: []string{"ns3.example.com is a CNAME"}},
		"missing glue":        {res: dnsprobe.NameserverResult{A: []netip.Addr{v4}, AAAA: []netip.Addr{v6}, GlueRequired: true}, want: []string{"registrar glue for ns3.example.com is nothing"}},
		"wrong glue":          {res: dnsprobe.NameserverResult{A: []netip.Addr{v4}, AAAA: []netip.Addr{v6}, GlueRequired: true, Glue: []netip.Addr{v4}}, want: []string{"registrar glue for ns3.example.com is 192.0.2.30, expected"}},
		"DNS timeout":         {res: dnsprobe.NameserverResult{Error: "timed out"}, want: []string{"public DNS could not be checked: timed out"}},
		"failed IPv6 probe":   {res: good, probe: map[netip.Addr]error{v6: errors.New("no DNS answer over TCP at [2001:db8::30]:53")}, want: []string{"no DNS answer over TCP at [2001:db8::30]:53"}},
		"probe after timeout": {res: dnsprobe.NameserverResult{Error: "timed out"}, probe: map[netip.Addr]error{v4: errors.New("udp dead")}, want: []string{"timed out", "udp dead"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var probed []netip.AddrPort
			g := &dnsAddressGate{
				lookup: func(_ context.Context, n string) dnsprobe.NameserverResult {
					assert.Equal(t, "ns3.example.com", n)
					return tc.res
				},
				probe: func(_ context.Context, s netip.AddrPort) error {
					probed = append(probed, s)
					return tc.probe[s.Addr()]
				},
			}
			reasons := g.Check(t.Context(), "ns3.example.com", both)
			assert.Equal(t, []netip.AddrPort{netip.AddrPortFrom(v4, 53), netip.AddrPortFrom(v6, 53)}, probed,
				"only the operator-entered addresses are probed, on port 53")
			if len(tc.want) == 0 {
				assert.Empty(t, reasons)
				return
			}
			joined := strings.Join(reasons, "; ")
			for _, w := range tc.want {
				assert.Contains(t, joined, w)
			}
		})
	}
	assert.Equal(t, []string{"ns3.example.com: its node has no usable IPv4 or IPv6 address"},
		(&dnsAddressGate{}).Check(t.Context(), "ns3.example.com", nil))
}

// ---------------------------------------------------------------------------
// Database harness
// ---------------------------------------------------------------------------

// fakeGate records the names it checked and fails the ones told to.
type fakeGate struct {
	mu      sync.Mutex
	checked []string
	fail    map[string][]string
	// onCheck runs once, on the next check: the last evidence a pass reads.
	onCheck func()
}

func (g *fakeGate) Check(_ context.Context, name string, want []netip.Addr) []string {
	g.mu.Lock()
	hook := g.onCheck
	g.onCheck = nil
	g.mu.Unlock()
	if hook != nil {
		hook()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checked = append(g.checked, name)
	if len(want) == 0 {
		return []string{name + ": no address"}
	}
	return g.fail[name]
}

func (g *fakeGate) names() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.checked)
}

type stageHarness struct {
	db         *sql.DB
	cluster    *clusterHarness
	fleet      *FleetNameserverService
	stage      *NSStageService
	gate       *fakeGate
	p1, p2, c  uuid.UUID
	nodes      []uuid.UUID
	z1, z2     uuid.UUID
	zone1      string
	zone2      string
	admin      uuid.UUID
	inventoryM sync.Mutex
	missing    map[uuid.UUID]string // node -> zone it does not report
	serial     map[uuid.UUID]uint32 // node -> serial it reports for every zone
	invErr     map[uuid.UUID]error
}

func clearStages(t *testing.T, db *sql.DB) {
	t.Helper()
	clear := func() { _, _ = db.Exec(`DELETE FROM dns_ns_stage_jobs`) }
	clear()
	t.Cleanup(clear)
}

func seedAdmin(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role) VALUES ($1, $2, $2, 'x', 'owner')`, id, "adm-"+id.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE user_id = $1`, id)
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

// newStageHarness builds a two-publisher fleet (p1, p2, each the primary
// of one confirmed zone) and a third ready node c, with real reconciler,
// fleet and stage services over agent stubs, a fake address gate and a
// fake zone inventory where every node holds every zone at serial 1.
func newStageHarness(t *testing.T) *stageHarness {
	t.Helper()
	db := clusterTestDB(t)
	clearStages(t, db)
	h := &stageHarness{db: db, gate: &fakeGate{fail: map[string][]string{}}, missing: map[uuid.UUID]string{}, serial: map[uuid.UUID]uint32{}, invErr: map[uuid.UUID]error{}}
	h.p1 = seedReadyClusterNode(t, db, "198.51.100.61", "", 0x61)
	h.p2 = seedReadyClusterNode(t, db, "198.51.100.62", "", 0x62)
	h.c = seedReadyClusterNode(t, db, "198.51.100.63", "2001:db8::63", 0x63)
	h.nodes = []uuid.UUID{h.p1, h.p2, h.c}
	useClusterFleet(t, db, 1, h.p1, h.p2)
	h.zone1, h.zone2 = uniqueZoneName("stage-a"), uniqueZoneName("stage-b")
	h.z1 = seedClusterZone(t, db, h.p1, h.zone1, "active")
	h.z2 = seedClusterZone(t, db, h.p2, h.zone2, "active")
	confirmClusterZone(t, db, h.z1, 1, h.p1)
	confirmClusterZone(t, db, h.z2, 1, h.p2)
	h.admin = seedAdmin(t, db)

	h.cluster = newClusterHarness(t, db, ClusterMembership{}, h.nodes...)
	h.cluster.r.membership = LoadClusterMembership
	h.fleet = NewFleetNameserverService(repo.NewSystemSettingsRepo(db), repo.NewNodeRepo(db), nil).WithCapacityCheck(db)
	h.fleet.staging, h.fleet.addresses = true, h.gate
	h.stage = h.newStageService()
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE resource_type IN ('dns_nameservers', 'dns_nameserver_stage') AND user_id = $1`, h.admin)
	})
	return h
}

// newStageService is another replica (or a restarted process).
func (h *stageHarness) newStageService() *NSStageService {
	s := NewNSStageService(h.db, clusterTestKeyringStatic(), NewApplyChangePusher(h.db, nil, nil), h.fleet, time.Minute, nil)
	s.inventory, s.addresses = h.inventory, h.gate
	return s
}

func (h *stageHarness) inventory(ctx context.Context, id uuid.UUID) ([]*agentv1.ZoneHealthStatus, uint64, error) {
	h.inventoryM.Lock()
	missing, fail, serial := h.missing[id], h.invErr[id], h.serial[id]
	h.inventoryM.Unlock()
	if serial == 0 {
		serial = 1
	}
	if fail != nil {
		return nil, 0, fail
	}
	rows, err := h.db.QueryContext(ctx, `SELECT d.name FROM dns_zones z JOIN domains d ON d.id = z.domain_id ORDER BY d.name`)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck
	var out []*agentv1.ZoneHealthStatus
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, 0, err
		}
		if name != missing {
			out = append(out, &agentv1.ZoneHealthStatus{Zone: name + ".", Serial: serial})
		}
	}
	return out, 1, rows.Err()
}

func (h *stageHarness) entries(names ...string) []FleetNameserver {
	ids := []uuid.UUID{h.p1, h.p2, h.c}
	out := make([]FleetNameserver, len(names))
	for i, n := range names {
		out[i] = FleetNameserver{Name: n, NodeID: ids[i]}
	}
	return out
}

func (h *stageHarness) adminCtx(t *testing.T) context.Context {
	return context.WithValue(t.Context(), mw.CtxUserID, h.admin)
}

// startStage stages ns3 on c.
func (h *stageHarness) startStage(t *testing.T) *StageJob {
	t.Helper()
	cur, job, err := h.fleet.Save(h.adminCtx(t), h.entries("ns1.example.com", "ns2.example.com", "ns3.example.com"))
	require.NoError(t, err)
	require.NotNil(t, job)
	assert.Equal(t, int64(1), cur.Revision, "the active list is returned unchanged")
	return job
}

// heartbeat makes each node's agent report what the panel recorded as
// applied, in state.
func (h *stageHarness) heartbeat(t *testing.T, state string, ids ...uuid.UUID) {
	t.Helper()
	_, err := h.db.Exec(`UPDATE node_dns_identity i SET applied_generation = s.applied_generation,
		desired_generation = s.desired_generation, state = $2, reported_at = NOW()
		FROM dns_cluster_node_state s WHERE s.node_id = i.node_id AND i.node_id = ANY($1)`, pq.Array(ids), state)
	require.NoError(t, err)
	_, err = h.db.Exec(`UPDATE node_health SET received_at = NOW() WHERE node_id = ANY($1)`, pq.Array(ids))
	require.NoError(t, err)
}

// settle reconciles every node until its agent applied the current
// snapshot and heartbeats READY.
func (h *stageHarness) settle(t *testing.T) {
	t.Helper()
	for range 3 {
		for _, id := range h.nodes {
			if err := h.cluster.r.ReconcileNode(t.Context(), id); !errors.Is(err, ErrDNSClusterNodeBusy) {
				require.NoError(t, err)
			}
		}
		h.heartbeat(t, models.DNSIdentityStateReady, h.nodes...)
	}
}

func (h *stageHarness) job(t *testing.T) *StageJob {
	t.Helper()
	j, err := h.stage.Status(t.Context())
	require.NoError(t, err)
	require.NotNil(t, j)
	return j
}

func (h *stageHarness) fleetRevision(t *testing.T) FleetNameservers {
	t.Helper()
	f, err := h.fleet.Load(t.Context())
	require.NoError(t, err)
	return f
}

func (h *stageHarness) applied(t *testing.T, id uuid.UUID) *agentv1.ApplyDNSClusterRequest {
	t.Helper()
	req, err := appliedRequest(clusterState(t, h.db, id))
	require.NoError(t, err)
	require.NotNil(t, req)
	return req
}

func (h *stageHarness) auditCount(t *testing.T, stageID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE details->>'stage_id' = $1`, stageID.String()).Scan(&n))
	return n
}

func zoneNames(req *agentv1.ApplyDNSClusterRequest) []string {
	var out []string
	for _, s := range req.GetSecondaries() {
		out = append(out, s.GetZone())
	}
	return out
}

// ---------------------------------------------------------------------------
// Staging and activation
// ---------------------------------------------------------------------------

func TestNSStageAddKeepsCustomerNamesUntilActivation(t *testing.T) {
	h := newStageHarness(t)
	ctx := t.Context()
	job := h.startStage(t)
	assert.Equal(t, models.NSStagePhaseStaging, job.Phase)
	assert.Equal(t, []uuid.UUID{h.c}, job.Candidates)
	require.NotNil(t, job.CreatedBy)
	assert.Equal(t, h.admin, *job.CreatedBy)

	// Customers and new zones keep the committed names while staging.
	assert.Equal(t, int64(1), h.fleetRevision(t).Revision)
	assert.Equal(t, []string{"ns1.example.com.", "ns2.example.com."}, h.fleetRevision(t).AbsoluteNames())
	dom := seedClusterDomain(t, h.db, h.p1, uniqueZoneName("stage-new"), "active")
	zone, err := NewZoneCreator(h.db).EnsureZone(ctx, dom)
	require.NoError(t, err)
	assert.Equal(t, []string{"ns1.example.com.", "ns2.example.com."}, []string(zone.Nameservers))
	_, err = h.db.Exec(`DELETE FROM dns_zones WHERE id = $1`, zone.ID)
	require.NoError(t, err)

	// The candidate copies every confirmed zone but is never named for ACME.
	h.settle(t)
	cand := h.applied(t, h.c)
	assert.ElementsMatch(t, []string{h.zone1, h.zone2}, zoneNames(cand))
	assert.Equal(t, []string{"198.51.100.61", "198.51.100.62"}, cand.GetPublisherAddresses())
	p1 := h.applied(t, h.p1)
	assert.Contains(t, p1.GetPrimary().GetPublisherNodeIds(), h.c.String(), "primaries let the candidate transfer")
	assert.NotContains(t, p1.GetPublisherAddresses(), "198.51.100.63")
	gens := map[uuid.UUID]int64{}
	for _, id := range h.nodes {
		gens[id] = clusterState(t, h.db, id).AppliedGeneration
	}

	// Ready everywhere: one pass activates.
	require.NoError(t, h.stage.Pass(ctx))
	j := h.job(t)
	require.Equal(t, models.NSStagePhaseActivated, j.Phase, j.BlockedReason)
	require.NotNil(t, j.ActivatedRevision)
	assert.Equal(t, int64(2), *j.ActivatedRevision)
	assert.Equal(t, 2, j.ZonesTotal)
	assert.Equal(t, 2, j.ZonesReady)
	assert.Nil(t, j.ConvergedAt, "not converged before every node applied the new set")
	saved := h.fleetRevision(t)
	assert.Equal(t, int64(2), saved.Revision)
	assert.Equal(t, []string{"ns1.example.com.", "ns2.example.com.", "ns3.example.com."}, saved.AbsoluteNames())
	assert.Equal(t, 1, h.auditCount(t, job.ID), "activation is audited with the write")
	assert.ElementsMatch(t, []string{"ns1.example.com", "ns2.example.com", "ns3.example.com"}, h.gate.names(),
		"every selected name passed the address gate")

	// The active address set is a second generation everywhere; the stage
	// stays visible until every participant acknowledged it.
	require.NoError(t, h.stage.Pass(ctx))
	j = h.job(t)
	assert.Nil(t, j.ConvergedAt)
	assert.Contains(t, j.BlockedReason, "waiting for nodes to apply the new nameserver set")
	h.settle(t)
	want := []string{"198.51.100.61", "198.51.100.62", "198.51.100.63", "2001:db8::63"}
	for _, id := range h.nodes {
		st := clusterState(t, h.db, id)
		assert.Greater(t, st.AppliedGeneration, gens[id], "node %s got a new generation", id)
		assert.Equal(t, want, h.applied(t, id).GetPublisherAddresses())
	}
	require.NoError(t, h.stage.Pass(ctx))
	j = h.job(t)
	assert.NotNil(t, j.ConvergedAt)
	assert.Empty(t, j.BlockedReason)
}

func TestNSStageFirstMultiNodeConfigurationStages(t *testing.T) {
	h := newStageHarness(t)
	ctx := h.adminCtx(t)
	_, err := h.db.Exec(`DELETE FROM system_settings WHERE key = $1`, FleetNameserversKey)
	require.NoError(t, err)

	cur, job, err := h.fleet.Save(ctx, h.entries("ns1.example.com", "ns2.example.com"))
	require.NoError(t, err)
	require.NotNil(t, job)
	assert.Zero(t, cur.Revision)
	assert.Zero(t, job.BaseRevision)
	assert.ElementsMatch(t, []uuid.UUID{h.p1, h.p2}, job.Candidates)
	_, err = h.fleet.Load(ctx)
	require.ErrorIs(t, err, ErrFleetNameserversUnset, "no active names until verified")

	tx, err := h.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	m, err := LoadClusterMembership(ctx, tx)
	require.NoError(t, tx.Rollback())
	require.NoError(t, err)
	assert.Empty(t, m.Active)
	assert.ElementsMatch(t, []uuid.UUID{h.p1, h.p2}, m.Candidate)
	cands, err := h.stage.CandidatePublishers(ctx, mustTx(t, h.db))
	require.NoError(t, err)
	assert.ElementsMatch(t, []uuid.UUID{h.p1, h.p2}, cands)

	h.nodes = []uuid.UUID{h.p1, h.p2}
	h.settle(t)
	assert.Empty(t, h.applied(t, h.p1).GetPublisherAddresses(), "candidates are never ACME publishers")
	require.NoError(t, h.stage.Pass(ctx))
	j := h.job(t)
	require.Equal(t, models.NSStagePhaseActivated, j.Phase, j.BlockedReason)
	saved := h.fleetRevision(t)
	assert.Equal(t, int64(1), saved.Revision)
	assert.Len(t, saved.Entries, 2)
}

func mustTx(t *testing.T, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func TestNSStageFirstSinglePublisherWritesDirectly(t *testing.T) {
	h := newStageHarness(t)
	_, err := h.db.Exec(`DELETE FROM system_settings WHERE key = $1`, FleetNameserversKey)
	require.NoError(t, err)
	saved, job, err := h.fleet.Save(t.Context(), h.entries("ns1.example.com"))
	require.NoError(t, err)
	assert.Nil(t, job, "a single publisher stays phase 1 standalone")
	assert.Equal(t, int64(1), saved.Revision)
	assert.Empty(t, h.gate.names(), "standalone names are not gated")
}

func TestNSStageRenameKeepsDataAndReorderWorks(t *testing.T) {
	h := newStageHarness(t)
	h.nodes = []uuid.UUID{h.p1, h.p2}
	h.settle(t)
	digests := map[uuid.UUID][]byte{}
	for _, id := range h.nodes {
		digests[id] = clusterState(t, h.db, id).AppliedDigest
	}

	saved, job, err := h.fleet.Save(t.Context(), []FleetNameserver{{Name: "ns1.example.com", NodeID: h.p1}, {Name: "dns-b.example.com", NodeID: h.p2}})
	require.NoError(t, err)
	assert.Nil(t, job)
	assert.Equal(t, int64(2), saved.Revision)
	assert.Equal(t, []string{"dns-b.example.com"}, h.gate.names(), "only the new name is checked")

	saved, job, err = h.fleet.Save(t.Context(), []FleetNameserver{{Name: "dns-b.example.com", NodeID: h.p2}, {Name: "ns1.example.com", NodeID: h.p1}})
	require.NoError(t, err)
	assert.Nil(t, job)
	assert.Equal(t, int64(3), saved.Revision)
	assert.Equal(t, []string{"dns-b.example.com"}, h.gate.names(), "a reorder checks nothing")

	h.settle(t)
	for _, id := range h.nodes {
		assert.Equal(t, digests[id], clusterState(t, h.db, id).AppliedDigest, "names are not in snapshots: data stays")
	}

	h.gate.fail["dns-c.example.com"] = []string{"dns-c.example.com is a CNAME; a nameserver needs its own A/AAAA records"}
	_, _, err = h.fleet.Save(t.Context(), []FleetNameserver{{Name: "dns-c.example.com", NodeID: h.p2}, {Name: "ns1.example.com", NodeID: h.p1}})
	require.ErrorIs(t, err, ErrNameserverAddresses)
	assert.Contains(t, err.Error(), "is a CNAME")
	assert.Equal(t, int64(3), h.fleetRevision(t).Revision)
}

func TestNSStageRefusesRemovalAndConcurrentEdits(t *testing.T) {
	h := newStageHarness(t)
	ctx := t.Context()
	_, _, err := h.fleet.Save(ctx, h.entries("ns1.example.com"))
	require.ErrorIs(t, err, ErrPublisherRetirementUnavailable)
	_, _, err = h.fleet.Save(ctx, []FleetNameserver{{Name: "ns1.example.com", NodeID: h.p1}, {Name: "ns2.example.com", NodeID: h.c}})
	require.ErrorIs(t, err, ErrPublisherRetirementUnavailable, "replacing a publisher under its name is retirement")
	assert.EqualError(t, ErrPublisherRetirementUnavailable, "removing a nameserver requires the later publisher retirement feature")

	h.startStage(t)
	_, _, err = h.fleet.Save(ctx, h.entries("ns1.example.com"))
	require.ErrorIs(t, err, ErrPublisherRetirementUnavailable, "removal is refused whatever else is going on")
	_, _, err = h.fleet.Save(ctx, []FleetNameserver{{Name: "dns-b.example.com", NodeID: h.p2}, {Name: "ns1.example.com", NodeID: h.p1}})
	require.ErrorIs(t, err, ErrNSStageInProgress, "another edit during staging is refused")
	_, _, err = h.fleet.Save(ctx, h.entries("ns1.example.com", "ns2.example.com", "ns3.example.com"))
	require.ErrorIs(t, err, ErrNSStageInProgress)

	require.NoError(t, h.stage.Cancel(ctx, h.admin))
	_, _, err = h.fleet.Save(ctx, []FleetNameserver{{Name: "dns-b.example.com", NodeID: h.p2}, {Name: "ns1.example.com", NodeID: h.p1}})
	require.ErrorIs(t, err, ErrNSStageInProgress, "and during canceling")
	assert.Equal(t, int64(1), h.fleetRevision(t).Revision)
}

func TestNSStageStaleRevisionConflicts(t *testing.T) {
	h := newStageHarness(t)
	_, _, err := h.fleet.SaveAtRevision(t.Context(), 0, h.entries("ns1.example.com", "ns2.example.com", "ns3.example.com"))
	require.ErrorIs(t, err, ErrFleetNameserversConflict)
	latest, err := h.stage.Status(t.Context())
	require.NoError(t, err)
	assert.Nil(t, latest)
}

func TestNSStageBlocksUntilEveryParticipantIsReady(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, h *stageHarness)
		want  string
	}{
		{"unsupported active primary", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET knot_version = '3.3.5' WHERE node_id = $1`, h.p1)
			require.NoError(t, err)
		}, "Knot 3.4 or newer with TLS support is required"},
		{"pending pin", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET pending_pin = $2 WHERE node_id = $1`, h.p2, seqBytes(0x77))
			require.NoError(t, err)
		}, "a new transfer identity is waiting for approval"},
		{"candidate firewall failure", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET state = 'blocked', csm_firewall_active = false,
				reason = 'port 853 open to everyone: set firewall.tcp_in (and tcp6_in if used) explicitly without 853' WHERE node_id = $1`, h.c)
			require.NoError(t, err)
		}, "agent reports blocked: port 853 open to everyone"},
		{"degraded publisher", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET state = 'degraded', reason = 'peer probe failed' WHERE node_id = $1`, h.p2)
			require.NoError(t, err)
		}, "agent reports degraded: peer probe failed"},
		{"one missing zone on the candidate", func(t *testing.T, h *stageHarness) {
			h.missing[h.c] = h.zone2
		}, "1 of 2 zones copied to the new nameservers"},
		{"candidate behind the primary serial", func(t *testing.T, h *stageHarness) {
			h.serial[h.c] = 0xFFFFFFFF // one behind serial 1 in RFC 1982 arithmetic
		}, "0 of 2 zones copied to the new nameservers"},
		{"candidate zone health unreadable", func(t *testing.T, h *stageHarness) {
			h.invErr[h.c] = status.Error(codes.Unavailable, "agent down")
		}, "zone health could not be read"},
		{"paused unconfirmed zone", func(t *testing.T, h *stageHarness) {
			seedClusterZone(t, h.db, h.p1, uniqueZoneName("stage-paused"), "suspended")
		}, "zones not yet published by their primary"},
		{"unverified zone update", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE dns_zones SET serial = serial + 1 WHERE id = $1`, h.z1)
			require.NoError(t, err)
		}, "zones not yet published by their primary"},
		{"address gate", func(t *testing.T, h *stageHarness) {
			h.gate.fail["ns3.example.com"] = []string{"registrar glue for ns3.example.com is nothing, expected 198.51.100.63, 2001:db8::63"}
		}, "registrar glue for ns3.example.com is nothing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newStageHarness(t)
			h.startStage(t)
			h.settle(t)
			tc.setup(t, h)
			require.NoError(t, h.stage.Pass(t.Context()))
			j := h.job(t)
			assert.Equal(t, models.NSStagePhaseStaging, j.Phase)
			assert.Contains(t, j.BlockedReason, tc.want)
			assert.NotNil(t, j.CheckedAt)
			assert.Len(t, j.Fingerprint, 32)
			assert.Equal(t, int64(1), h.fleetRevision(t).Revision, "nothing was activated")
		})
	}
}

func TestNSStageCopyProgress(t *testing.T) {
	h := newStageHarness(t)
	h.startStage(t)
	h.settle(t)
	h.missing[h.c] = h.zone1
	require.NoError(t, h.stage.Pass(t.Context()))
	j := h.job(t)
	assert.Equal(t, 2, j.ZonesTotal)
	assert.Equal(t, 1, j.ZonesReady)
	assert.Contains(t, j.BlockedReason, h.zone1+" on "+h.c.String())
	assert.Len(t, j.TargetGenerations, 3, "the pass records each participant's generation")
}

func TestNSStageEvidenceInvalidatedByConcurrentChange(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, h *stageHarness)
		// want is the readiness reason a recheck under the lock must find.
		want string
	}{
		{"zone creation", func(t *testing.T, h *stageHarness) {
			dom := seedClusterDomain(t, h.db, h.p2, uniqueZoneName("stage-race"), "active")
			_, err := NewZoneCreator(h.db).EnsureZone(context.Background(), dom)
			require.NoError(t, err)
		}, ""},
		{"zone deletion", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`DELETE FROM dns_zones WHERE id = $1`, h.z2)
			require.NoError(t, err)
		}, ""},
		{"zone update", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE dns_zones SET serial = serial + 1 WHERE id = $1`, h.z1)
			require.NoError(t, err)
		}, ""},
		{"zone update confirmed before activation", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE dns_zones SET serial = serial + 1 WHERE id = $1`, h.z1)
			require.NoError(t, err)
			confirmClusterZone(t, h.db, h.z1, 2, h.p1)
		}, ""},
		{"pin approval", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET pending_pin = $2 WHERE node_id = $1`, h.p2, seqBytes(0x90))
			require.NoError(t, err)
			require.NoError(t, repo.NewNodeDNSIdentityRepo(h.db).ApprovePendingPin(context.Background(), h.p2, h.admin, seqBytes(0x90)))
		}, ""},
		{"node address change", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE nodes SET ipv6_address = '2001:db8::62' WHERE id = $1`, h.p2)
			require.NoError(t, err)
		}, ""},
		{"participant turns degraded", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET state = 'degraded', reason = 'peer probe failed' WHERE node_id = $1`, h.p2)
			require.NoError(t, err)
		}, "agent reports degraded: peer probe failed"},
		{"participant turns blocked", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE node_dns_identity SET state = 'blocked', reason = 'port 853 open to everyone' WHERE node_id = $1`, h.c)
			require.NoError(t, err)
		}, "agent reports blocked: port 853 open to everyone"},
		{"heartbeat goes stale", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE node_health SET received_at = NOW() - interval '1 hour' WHERE node_id = $1`, h.c)
			require.NoError(t, err)
		}, "heartbeat is stale"},
		{"apply fails", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE dns_cluster_node_state SET last_state = 'failed', last_reason = 'knotc failed' WHERE node_id = $1`, h.p1)
			require.NoError(t, err)
		}, "(failed: knotc failed)"},
		{"apply reports conflicts", func(t *testing.T, h *stageHarness) {
			_, err := h.db.Exec(`UPDATE dns_cluster_node_state SET last_state = 'conflicts', conflict_count = 1 WHERE node_id = $1`, h.p1)
			require.NoError(t, err)
		}, "(conflicts"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newStageHarness(t)
			h.startStage(t)
			h.settle(t)
			h.gate.onCheck = func() { tc.change(t, h) }
			require.NoError(t, h.stage.Pass(t.Context()))
			j := h.job(t)
			assert.Equal(t, models.NSStagePhaseStaging, j.Phase, "evidence from before the change is discarded")
			assert.Contains(t, j.BlockedReason, "cluster state changed during verification")
			assert.Contains(t, j.BlockedReason, tc.want)
			assert.Equal(t, int64(1), h.fleetRevision(t).Revision)
			assert.Zero(t, h.auditCount(t, j.ID))
		})
	}
}

// fleetLockWaiters counts sessions waiting for an advisory lock.
func fleetLockWaiters(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&n))
	return n
}

func TestNSStageActivationSerializesWithZoneWork(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(t *testing.T, h *stageHarness) func() error
		// want is the work's error once it ran after the activation.
		want error
	}{
		{"confirmation", func(t *testing.T, h *stageHarness) func() error {
			return func() error {
				_, err := h.cluster.r.confirmPublication(context.Background(), h.z1, 1, h.p1)
				return err
			}
		}, nil},
		{"bulk apply start", func(t *testing.T, h *stageHarness) func() error {
			t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM dns_ns_apply_jobs`) })
			return func() error {
				_, err := repo.NewDnsNSApplyRepo(h.db).Create(context.Background(), FleetNameserversKey, 1, []string{"ns1.example.com.", "ns2.example.com."})
				return err
			}
		}, repo.ErrNSApplyRevisionChanged},
		{"bulk apply batch", func(t *testing.T, h *stageHarness) func() error {
			jobs := repo.NewDnsNSApplyRepo(h.db)
			_, err := jobs.Create(t.Context(), FleetNameserversKey, 1, []string{"ns1.example.com.", "ns2.example.com."})
			require.NoError(t, err)
			t.Cleanup(func() { _, _ = h.db.Exec(`DELETE FROM dns_ns_apply_jobs`) })
			job, err := jobs.ClaimNext(t.Context(), "bulk", time.Minute)
			require.NoError(t, err)
			require.NotNil(t, job)
			return func() error {
				_, err := jobs.ApplyZone(context.Background(), job, "bulk", h.z1)
				return err
			}
		}, nil},
		{"zone creation", func(t *testing.T, h *stageHarness) func() error {
			dom := seedClusterDomain(t, h.db, h.p1, uniqueZoneName("stage-lock"), "active")
			return func() error {
				_, err := NewZoneCreator(h.db).EnsureZone(context.Background(), dom)
				return err
			}
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newStageHarness(t)
			h.startStage(t)
			h.settle(t)
			work := tc.prepare(t, h)
			var done sync.WaitGroup
			var workErr error
			finished := make(chan struct{})
			h.stage.afterSettingsWrite = func(context.Context, *sql.Tx) error {
				done.Go(func() {
					workErr = work()
					close(finished)
				})
				require.Eventually(t, func() bool { return fleetLockWaiters(t, h.db) >= 1 }, 5*time.Second, 10*time.Millisecond,
					"%s must wait for the activation's fleet lock", tc.name)
				select {
				case <-finished:
					t.Errorf("%s finished while activation held the lock", tc.name)
				default:
				}
				return nil
			}
			require.NoError(t, h.stage.Pass(t.Context()))
			done.Wait()
			if tc.want != nil {
				require.ErrorIs(t, workErr, tc.want, "it ran after the activation and saw the new revision")
			} else {
				require.NoError(t, workErr)
			}
			assert.Equal(t, models.NSStagePhaseActivated, h.job(t).Phase)
		})
	}
}

func TestNSStageActivationFailureCommitsNothing(t *testing.T) {
	h := newStageHarness(t)
	job := h.startStage(t)
	h.settle(t)
	var marks int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM dns_cluster_dirty_marks`).Scan(&marks))
	h.stage.afterSettingsWrite = func(context.Context, *sql.Tx) error { return errors.New("injected after the settings write") }
	require.Error(t, h.stage.Pass(t.Context()))
	j := h.job(t)
	assert.Equal(t, models.NSStagePhaseStaging, j.Phase, "the stage is not activated")
	assert.Nil(t, j.ActivatedRevision)
	assert.Contains(t, j.BlockedReason, "injected after the settings write")
	assert.Equal(t, int64(1), h.fleetRevision(t).Revision, "the settings write rolled back")
	assert.Zero(t, h.auditCount(t, job.ID), "no audit entry for an activation that did not happen")

	h.stage.afterSettingsWrite = nil
	require.NoError(t, h.stage.Pass(t.Context()))
	assert.Equal(t, models.NSStagePhaseActivated, h.job(t).Phase, "the next pass activates")
	assert.Equal(t, 1, h.auditCount(t, job.ID))
}

func TestNSStageActivationLocksVerifiedZoneRevision(t *testing.T) {
	h := newStageHarness(t)
	h.startStage(t)
	h.settle(t)
	finished := make(chan error, 1)
	h.stage.afterSettingsWrite = func(context.Context, *sql.Tx) error {
		go func() {
			finished <- repo.NewDnsZoneRepo(h.db).IncrementSerial(context.Background(), h.z1)
		}()
		deadline := time.NewTimer(time.Second)
		defer deadline.Stop()
		select {
		case err := <-finished:
			finished <- err
			t.Error("a zone revision changed before activation committed")
		case <-deadline.C:
			var waiting int
			require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype = 'transactionid' AND NOT granted`).Scan(&waiting))
			assert.Positive(t, waiting, "the writer must wait for the verified zone row")
		}
		return nil
	}
	require.NoError(t, h.stage.Pass(t.Context()))
	require.NoError(t, <-finished)
	assert.Equal(t, models.NSStagePhaseActivated, h.job(t).Phase)
	var revision int64
	require.NoError(t, h.db.QueryRow(`SELECT serial FROM dns_zones WHERE id = $1`, h.z1).Scan(&revision))
	assert.Equal(t, int64(2), revision, "the edit proceeds after activation")
}

func TestNSStageTwoReplicasActivateOnce(t *testing.T) {
	h := newStageHarness(t)
	job := h.startStage(t)
	h.settle(t)
	other := h.newStageService()
	var wg sync.WaitGroup
	for _, s := range []*NSStageService{h.stage, other} {
		wg.Go(func() { assert.NoError(t, s.Pass(context.Background())) })
	}
	wg.Wait()
	assert.Equal(t, models.NSStagePhaseActivated, h.job(t).Phase)
	assert.Equal(t, int64(2), h.fleetRevision(t).Revision)
	assert.Equal(t, 1, h.auditCount(t, job.ID))
}

// A replica that crashed while holding a stage blocks others only until
// its lease runs out.
func TestNSStageRestartResumesAfterLease(t *testing.T) {
	h2 := newStageHarness(t)
	h2.startStage(t)
	h2.settle(t)
	crashed, err := repo.NewNSStageRepo(h2.db).ClaimDue(t.Context(), time.Minute)
	require.NoError(t, err)
	require.Len(t, crashed, 1)
	require.NoError(t, h2.stage.Pass(t.Context()))
	assert.Equal(t, models.NSStagePhaseStaging, h2.job(t).Phase, "the held lease is respected")
	_, err = h2.db.Exec(`UPDATE dns_ns_stage_jobs SET claim_expires_at = NOW() - interval '1 second'`)
	require.NoError(t, err)
	require.NoError(t, h2.newStageService().Pass(t.Context()))
	assert.Equal(t, models.NSStagePhaseActivated, h2.job(t).Phase, "a restarted worker resumes the stage")
}

// ---------------------------------------------------------------------------
// Cancellation
// ---------------------------------------------------------------------------

func TestNSStageCancelWaitsForCandidateCleanup(t *testing.T) {
	h := newStageHarness(t)
	ctx := t.Context()
	require.ErrorIs(t, h.stage.Cancel(ctx, h.admin), ErrNSStageNotFound)
	job := h.startStage(t)
	h.settle(t)
	require.NotEmpty(t, zoneNames(h.applied(t, h.c)), "the candidate holds copies")

	require.NoError(t, h.stage.Cancel(ctx, h.admin))
	require.NoError(t, h.stage.Cancel(ctx, h.admin), "canceling again succeeds")
	j := h.job(t)
	assert.Equal(t, models.NSStagePhaseCanceling, j.Phase)
	require.NotNil(t, j.CanceledBy)
	assert.Equal(t, h.admin, *j.CanceledBy)
	var audits int
	require.NoError(t, h.db.QueryRow(`SELECT count(*) FROM audit_logs WHERE resource_type = 'dns_nameserver_stage'
		AND resource_id = $1 AND user_id = $2`, job.ID.String(), h.admin).Scan(&audits))
	assert.Equal(t, 1, audits, "the cancel request is audited once")

	// The candidate is offline: cancellation stays pending, also across a
	// restarted worker.
	h.cluster.stubs[h.c].set(func(s *clusterStub) {
		s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unavailable, "node offline")
		}
		s.onResult = func(uint64, string) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unavailable, "node offline")
		}
	})
	h.settle(t)
	require.NoError(t, h.stage.Pass(ctx))
	require.NoError(t, h.newStageService().Pass(ctx))
	j = h.job(t)
	assert.Equal(t, models.NSStagePhaseCanceling, j.Phase)
	assert.Contains(t, j.BlockedReason, "pending cancellation: "+h.c.String()+" has not applied its cleanup")
	assert.Equal(t, int64(1), h.fleetRevision(t).Revision, "the active setting is unchanged")
	for _, id := range []uuid.UUID{h.p1, h.p2} {
		assert.NotContains(t, h.applied(t, id).GetPrimary().GetPublisherNodeIds(), h.c.String(), "peers revoked the candidate")
	}

	// Back online: it applies the empty withdrawal, but completion waits
	// for the agent to report standalone.
	h.cluster.stubs[h.c].set(func(s *clusterStub) { s.onApply, s.onResult = nil, nil })
	_, err := h.db.Exec(`UPDATE dns_cluster_node_state SET next_attempt_at = NOW() WHERE node_id = $1`, h.c)
	require.NoError(t, err)
	h.settle(t)
	cleanup := h.applied(t, h.c)
	assert.Nil(t, cleanup.GetPrimary())
	assert.Empty(t, cleanup.GetSecondaries(), "the withdrawal removes every copy")
	require.NoError(t, h.stage.Pass(ctx))
	assert.Contains(t, h.job(t).BlockedReason, h.c.String()+" has not reported standalone yet")
	h.heartbeat(t, models.DNSIdentityStateStandalone, h.c)
	require.NoError(t, h.stage.Pass(ctx))
	j = h.job(t)
	assert.Equal(t, models.NSStagePhaseCanceled, j.Phase)
	assert.NotNil(t, j.CanceledAt)
	require.NoError(t, h.stage.Cancel(ctx, h.admin), "canceling a canceled stage succeeds")

	// A new stage may start once the old one finished.
	_, job2, err := h.fleet.Save(h.adminCtx(t), h.entries("ns1.example.com", "ns2.example.com", "ns3.example.com"))
	require.NoError(t, err)
	require.NotNil(t, job2)
}

// A peer that still allows the candidate keeps the cancellation pending
// even after the candidate itself withdrew.
func TestNSStageCancelWaitsForPeerRevocation(t *testing.T) {
	h := newStageHarness(t)
	ctx := t.Context()
	h.startStage(t)
	h.settle(t)
	require.Contains(t, h.applied(t, h.p1).GetPrimary().GetPublisherNodeIds(), h.c.String())

	offline := func(s *clusterStub) {
		s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unavailable, "node offline")
		}
		s.onResult = func(uint64, string) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unavailable, "node offline")
		}
	}
	h.cluster.stubs[h.p1].set(offline)
	require.NoError(t, h.stage.Cancel(ctx, h.admin))
	h.settle(t)
	h.heartbeat(t, models.DNSIdentityStateStandalone, h.c)
	assert.Empty(t, h.applied(t, h.c).GetSecondaries(), "the candidate withdrew")
	require.Contains(t, h.applied(t, h.p1).GetPrimary().GetPublisherNodeIds(), h.c.String(), "p1 never got the revocation")

	require.NoError(t, h.stage.Pass(ctx))
	j := h.job(t)
	assert.Equal(t, models.NSStagePhaseCanceling, j.Phase)
	assert.Contains(t, j.BlockedReason, h.p1.String()+" still trusts "+h.c.String())

	h.cluster.stubs[h.p1].set(func(s *clusterStub) { s.onApply, s.onResult = nil, nil })
	makeDue(t, h.db, h.p1)
	h.settle(t)
	h.heartbeat(t, models.DNSIdentityStateStandalone, h.c)
	assert.NotContains(t, h.applied(t, h.p1).GetPrimary().GetPublisherNodeIds(), h.c.String())
	require.NoError(t, h.stage.Pass(ctx))
	assert.Equal(t, models.NSStagePhaseCanceled, h.job(t).Phase)
}

func TestNSStageCancelWaitsForUnknownPeerApply(t *testing.T) {
	h := newStageHarness(t)
	h.settle(t)
	h.startStage(t)
	h.cluster.stubs[h.p1].set(func(s *clusterStub) {
		s.onApply = func(*agentv1.ApplyDNSClusterRequest) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unavailable, "reply lost after apply")
		}
		s.onResult = func(uint64, string) (*agentv1.ApplyDNSClusterResponse, error) {
			return nil, status.Error(codes.Unavailable, "node offline")
		}
	})
	h.settle(t)
	require.NotContains(t, h.applied(t, h.p1).GetPrimary().GetPublisherNodeIds(), h.c.String())
	require.Equal(t, repo.DNSClusterStateInProgress, clusterState(t, h.db, h.p1).LastState)
	require.NoError(t, h.stage.Cancel(t.Context(), h.admin))
	h.settle(t)
	h.heartbeat(t, models.DNSIdentityStateStandalone, h.c)
	require.NoError(t, h.stage.Pass(t.Context()))
	assert.Equal(t, models.NSStagePhaseCanceling, h.job(t).Phase,
		"an unacknowledged peer apply may already have granted the candidate access")
	assert.Contains(t, h.job(t).BlockedReason, h.p1.String())

	h.cluster.stubs[h.p1].set(func(s *clusterStub) { s.onApply, s.onResult = nil, nil })
	makeDue(t, h.db, h.p1)
	h.settle(t)
	h.heartbeat(t, models.DNSIdentityStateStandalone, h.c)
	require.NoError(t, h.stage.Pass(t.Context()))
	assert.Equal(t, models.NSStagePhaseCanceled, h.job(t).Phase)
}

func TestNSStageCanceledViewCannotEnrollCandidate(t *testing.T) {
	h := newStageHarness(t)
	h.startStage(t)
	ctx := t.Context()
	r := h.cluster.r
	require.NoError(t, r.state.FoldMarks(ctx))
	claim, err := r.state.Claim(ctx, h.c, time.Minute)
	require.NoError(t, err)
	require.NotNil(t, claim)
	view, err := r.loadView(ctx)
	require.NoError(t, err)
	require.Contains(t, view.Membership.Candidate, h.c)

	require.NoError(t, h.stage.Cancel(ctx, h.admin))
	require.NoError(t, h.stage.Pass(ctx))
	require.Equal(t, models.NSStagePhaseCanceled, h.job(t).Phase)
	require.NoError(t, r.runClaim(ctx, claim, view, nil))
	assert.Zero(t, clusterState(t, h.db, h.c).DesiredGeneration,
		"a view captured before cancellation must not enroll the withdrawn candidate")
}

// A setting written outside the stage since it started cannot be
// overwritten: the stage says to cancel and save again.
func TestNSStageActivationRevisionConflict(t *testing.T) {
	h := newStageHarness(t)
	h.startStage(t)
	useClusterFleet(t, h.db, 2, h.p1, h.p2)
	h.settle(t)
	require.NoError(t, h.stage.Pass(t.Context()))
	j := h.job(t)
	assert.Equal(t, models.NSStagePhaseStaging, j.Phase)
	assert.Equal(t, "the active nameserver list changed; cancel this stage and save again", j.BlockedReason)
	assert.Equal(t, int64(2), h.fleetRevision(t).Revision)
}

func TestNSStageActivatedCannotBeCanceled(t *testing.T) {
	h := newStageHarness(t)
	h.startStage(t)
	h.settle(t)
	require.NoError(t, h.stage.Pass(t.Context()))
	require.Equal(t, models.NSStagePhaseActivated, h.job(t).Phase)
	require.ErrorIs(t, h.stage.Cancel(t.Context(), h.admin), ErrNSStageActivated)
	assert.Equal(t, int64(2), h.fleetRevision(t).Revision)
}

func TestNSStageCancelBeatsActivation(t *testing.T) {
	h := newStageHarness(t)
	h.startStage(t)
	h.settle(t)
	h.gate.onCheck = func() { require.NoError(t, h.stage.Cancel(context.Background(), h.admin)) }
	err := h.stage.Pass(t.Context())
	require.Error(t, err, "the worker lost its stage to the cancel")
	assert.Equal(t, models.NSStagePhaseCanceling, h.job(t).Phase)
	assert.Equal(t, int64(1), h.fleetRevision(t).Revision, "a canceled stage never activates")
}

func TestDNSClusterReconcilerUsesStagedMembership(t *testing.T) {
	h := newStageHarness(t)
	h.startStage(t)
	r := NewDNSClusterReconciler(h.db, clusterTestKeyringStatic(), nil, nil, time.Minute, nil)
	m, err := r.membership(t.Context(), mustTx(t, h.db))
	require.NoError(t, err)
	assert.ElementsMatch(t, []uuid.UUID{h.p1, h.p2}, m.Active)
	assert.Equal(t, []uuid.UUID{h.c}, m.Candidate, "the default reader includes staged candidates")
}

func TestNSStageCapacityCountsCandidates(t *testing.T) {
	h := newStageHarness(t)
	ctx := h.adminCtx(t)
	active := ClusterMembership{Revision: 1, Active: []uuid.UUID{h.p1, h.p2}}
	staged := ClusterMembership{Revision: 1, Active: active.Active, Candidate: []uuid.UUID{h.c}}
	b := NewClusterSnapshotBuilder(nil)

	// Starting the stage reserves the candidate's share.
	h.fleet.capacity.maxBytes = largestWith(t, h.db, b, active, nil)
	require.Greater(t, largestWith(t, h.db, b, staged, nil), h.fleet.capacity.maxBytes, "fixture: the candidate must add bytes")
	_, job, err := h.fleet.Save(ctx, h.entries("ns1.example.com", "ns2.example.com", "ns3.example.com"))
	require.ErrorIs(t, err, ErrDNSClusterCapacity)
	assert.Nil(t, job)
	latest, err := h.stage.Status(ctx)
	require.NoError(t, err)
	assert.Nil(t, latest, "a refused stage writes nothing")
	h.fleet.capacity.maxBytes = 0
	h.startStage(t)

	// A zone created while staging must fit the candidate's snapshot too.
	dom := seedClusterDomain(t, h.db, h.p1, uniqueZoneName("stage-cap"), "active")
	extra := &ClusterZone{Name: dom.Name, PrimaryNodeID: h.p1, Confirmed: true}
	creator := NewZoneCreator(h.db)
	creator.snapshots.maxBytes = largestWith(t, h.db, b, active, extra)
	require.Greater(t, largestWith(t, h.db, b, staged, extra), creator.snapshots.maxBytes, "fixture")
	_, err = creator.EnsureZone(ctx, dom)
	require.ErrorIs(t, err, ErrDNSClusterCapacity)
	assert.Zero(t, zoneCount(t, h.db, dom.ID))

	// So must a node address edit.
	b.maxBytes = largestWith(t, h.db, b, active, nil)
	before, err := repo.NewNodeRepo(h.db).FindByID(ctx, h.p2)
	require.NoError(t, err)
	after := *before
	after.IPv6Address = "2001:db8::62"
	require.ErrorIs(t, b.CheckNodeDNSUpdate(ctx, mustTx(t, h.db), before, &after), ErrDNSClusterCapacity)
}

// A staged candidate whose agent lacks the cluster capability, such as
// 1.1.0, is blocked with that cause first, not only with the missing
// transfer identity that follows from it.
func TestNSStageCandidateWithoutCapabilityNamesIt(t *testing.T) {
	h := newStageHarness(t)
	setClusterHealth(t, h.db, h.c, "1.1.0", false)
	_, err := h.db.Exec(`UPDATE node_dns_identity SET approved_pin = NULL, reported_pin = NULL, state = 'unavailable'
		WHERE node_id = $1`, h.c)
	require.NoError(t, err)
	h.startStage(t)
	require.NoError(t, h.stage.Pass(t.Context()))
	j := h.job(t)
	assert.Equal(t, models.NSStagePhaseStaging, j.Phase)
	node := "DNS cluster node " + h.c.String() + " "
	assert.Contains(t, j.BlockedReason, node+"does not report "+models.DNSClusterCapability)
	assert.NotContains(t, j.BlockedReason, node+"has no approved DNS transfer identity")
}

// A publisher that waited on a candidate it could not trust settles as
// applied once the stage is canceled and its snapshot is back to the one
// it holds: no leftover reason, no retry run, no blocked alert.
func TestNSStageCanceledCandidateWaitLeavesNoReason(t *testing.T) {
	h := newStageHarness(t)
	ctx := t.Context()
	h.settle(t)
	_, err := h.db.Exec(`UPDATE node_dns_identity SET approved_pin = NULL, reported_pin = NULL WHERE node_id = $1`, h.c)
	require.NoError(t, err)
	h.startStage(t)
	h.settle(t)
	waiting := clusterState(t, h.db, h.p1)
	require.Equal(t, repo.DNSClusterStateApplied, waiting.LastState)
	require.Contains(t, waiting.LastReason, h.c.String(), "the publisher waits on the candidate")
	require.Positive(t, waiting.Attempts)

	require.NoError(t, h.stage.Cancel(ctx, h.admin))
	h.settle(t)
	for _, id := range []uuid.UUID{h.p1, h.p2} {
		st := clusterState(t, h.db, id)
		assert.Equal(t, repo.DNSClusterStateApplied, st.LastState)
		assert.Equal(t, st.DesiredGeneration, st.AppliedGeneration)
		assert.Empty(t, st.LastReason, "the candidate wait reason is gone")
		assert.Zero(t, st.Attempts)
	}
	problems, err := alerts.NewDNSClusterAdapter(h.db).DNSClusterNodeProblems(ctx)
	require.NoError(t, err)
	for _, p := range problems {
		assert.NotContains(t, []uuid.UUID{h.p1, h.p2}, p.NodeID, "no dns_cluster_blocked input for a settled publisher: %+v", p)
	}
}

// Old or manually installed copies cannot make an excluded primary's
// zones count as replicated during nameserver staging.
func TestNSStageCopiesExcludeIneligiblePrimary(t *testing.T) {
	v := topologyAView(t)
	v.Membership.Candidate = []uuid.UUID{snapD}
	n := snapNode(snapX, 0x30, "203.0.113.3")
	n.AgentProblem = "does not report dns_cluster_v1"
	v.Nodes[snapX] = n
	v.Zones = append(v.Zones, ClusterZone{Name: "pending.example.net", PrimaryNodeID: snapX})
	s := &NSStageService{inventory: func(context.Context, uuid.UUID) ([]*agentv1.ZoneHealthStatus, uint64, error) {
		var zones []*agentv1.ZoneHealthStatus
		for _, z := range v.Zones {
			zones = append(zones, &agentv1.ZoneHealthStatus{Zone: z.Name, Serial: 1})
		}
		return zones, 1, nil
	}}
	ready, reasons := s.zoneCopies(t.Context(), v)
	assert.Equal(t, len(v.Zones)-1, ready)
	assert.Contains(t, strings.Join(reasons, "; "), "pending.example.net")
	assert.Contains(t, strings.Join(reasons, "; "), n.AgentProblem)

	v.Zones[len(v.Zones)-1].Confirmed = true
	ready, reasons = s.zoneCopies(t.Context(), v)
	assert.Equal(t, len(v.Zones), ready, "already published zones keep their copies")
	assert.Empty(t, reasons)
}
