package service_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/miekg/dns"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/dnsprobe"
	"github.com/pidginhost/ph-panel/core/internal/dnsprobe/dnsprobetest"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

var nsApplyOld = []string{"old1.apply.test.", "old2.apply.test."}

// nsApplyEnv is one test's view of the shared database: the job table is
// cleared, DomainDnsChanged events are recorded per domain, and every
// zone the test did not create is left to the job but never asserted on.
type nsApplyEnv struct {
	db     *sql.DB
	jobs   *repo.DnsNSApplyRepo
	events *service.EventDispatcher

	mu      sync.Mutex
	emitted map[uuid.UUID]int
}

func newNSApplyEnv(t *testing.T) *nsApplyEnv {
	t.Helper()
	db := openPusherTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	_, err := db.Exec(`DELETE FROM dns_ns_apply_jobs`)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM dns_ns_apply_jobs`) })
	env := &nsApplyEnv{db: db, jobs: repo.NewDnsNSApplyRepo(db), events: service.NewEventDispatcher(), emitted: map[uuid.UUID]int{}}
	env.events.On(service.EventDomainDnsChanged, func(_ context.Context, e service.Event) {
		env.mu.Lock()
		defer env.mu.Unlock()
		env.emitted[e.Domain.ID]++
	})
	return env
}

func (e *nsApplyEnv) emits(domainID uuid.UUID) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.emitted[domainID]
}

func (e *nsApplyEnv) service(claimant string) *service.NSApplyService {
	return service.NewNSApplyService(e.db, e.events, claimant, nil)
}

func (e *nsApplyEnv) node(t *testing.T, ipv4, ipv6 string) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name: "nsapply-" + uuid.NewString()[:8], Hostname: "nsapply.example.test", IPAddress: ipv4, IPv6Address: ipv6,
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, AgentURL: "https://nsapply.example.test:9443",
		DNSEnabled: true,
	}
	require.NoError(t, repo.NewNodeRepo(e.db).Create(t.Context(), n))
	t.Cleanup(func() { _, _ = e.db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID) })
	return n.ID
}

// zone creates a domain on nodeID whose zone publishes ns.
func (e *nsApplyEnv) zone(t *testing.T, nodeID uuid.UUID, ns []string) (*models.Domain, *models.DnsZone) {
	t.Helper()
	domain := &models.Domain{
		AccountID:    seedBandwidthAccountOnNode(t, e.db, nodeID, 1000, nil),
		Name:         "nsapply-" + uuid.NewString()[:8] + ".example.com",
		Type:         models.DomainTypeAddon,
		DocumentRoot: "public_html",
		Status:       models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(e.db).Create(t.Context(), domain))
	t.Cleanup(func() { _, _ = e.db.Exec("DELETE FROM domains WHERE id = $1", domain.ID) })
	zone, err := repo.NewDnsZoneRepo(e.db).CreateWithApexNS(t.Context(), &models.DnsZone{
		DomainID: domain.ID, Status: models.DnsZoneStatusActive, Nameservers: ns, AdminEmail: "admin." + domain.Name + ".",
		Serial: 10, Refresh: 3600, Retry: 900, Expire: 1209600, MinimumTTL: 300,
	}, ns)
	require.NoError(t, err)
	return domain, zone
}

func (e *nsApplyEnv) zoneCount(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, e.db.QueryRow(`SELECT count(*) FROM dns_zones`).Scan(&n))
	return n
}

func (e *nsApplyEnv) latest(t *testing.T) *models.NSApplyJob {
	t.Helper()
	job, err := e.jobs.Latest(t.Context())
	require.NoError(t, err)
	require.NotNil(t, job)
	return job
}

// tickUntil ticks svc until the latest job leaves phase.
func (e *nsApplyEnv) tickUntil(t *testing.T, svc *service.NSApplyService, leave string) *models.NSApplyJob {
	t.Helper()
	for range 50 {
		require.NoError(t, svc.Tick(t.Context()))
		if job := e.latest(t); job.Phase != leave {
			return job
		}
	}
	t.Fatalf("job never left phase %s", leave)
	return nil
}

func zoneRecords(t *testing.T, db *sql.DB, zoneID uuid.UUID) []string {
	t.Helper()
	records, err := repo.NewDnsRecordRepo(db).ListByZone(t.Context(), zoneID)
	require.NoError(t, err)
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = r.Type + " " + r.Name + " " + r.Content
	}
	sort.Strings(out)
	return out
}

func loadZone(t *testing.T, db *sql.DB, id uuid.UUID) *models.DnsZone {
	t.Helper()
	zone, err := repo.NewDnsZoneRepo(db).FindByID(t.Context(), id)
	require.NoError(t, err)
	return zone
}

func addRecord(t *testing.T, db *sql.DB, zoneID uuid.UUID, typ, name, content string) {
	t.Helper()
	require.NoError(t, repo.NewDnsRecordRepo(db).Create(t.Context(), &models.DnsRecord{
		ZoneID: zoneID, Type: typ, Name: name, Content: content, TTL: 300,
	}))
}

func TestNSApplyRewritesOnlyApexNS(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	nodeID := env.node(t, "192.0.2.10", "")
	stale, staleZone := env.zone(t, nodeID, nsApplyOld)
	addRecord(t, env.db, staleZone.ID, "A", "www", "192.0.2.80")
	addRecord(t, env.db, staleZone.ID, "NS", "sub", "ns.elsewhere.test.")
	addRecord(t, env.db, staleZone.ID, "NS", stale.Name+".", "extra.apply.test.")
	current, currentZone := env.zone(t, nodeID, fleetTestNS)
	total := env.zoneCount(t)

	svc := env.service("runner-a")
	job, err := svc.Start(t.Context(), "tester")
	require.NoError(t, err)
	require.Equal(t, models.NSApplyPhaseApply, job.Phase)
	job = env.tickUntil(t, svc, models.NSApplyPhaseApply)

	require.Equal(t, models.NSApplyPhaseVerify, job.Phase)
	require.Equal(t, total, job.Changed+job.Unchanged+job.Failed)
	require.Zero(t, job.Failed)

	got := loadZone(t, env.db, staleZone.ID)
	require.Equal(t, fleetTestNS, []string(got.Nameservers))
	require.Equal(t, staleZone.Serial+1, got.Serial)
	require.Equal(t, []string{
		"A www 192.0.2.80",
		"NS @ ns1.fleet.test.",
		"NS @ ns2.fleet.test.",
		"NS sub ns.elsewhere.test.",
	}, zoneRecords(t, env.db, staleZone.ID))
	require.Equal(t, 1, env.emits(stale.ID))

	untouched := loadZone(t, env.db, currentZone.ID)
	require.Equal(t, currentZone.Serial, untouched.Serial)
	require.Equal(t, fleetTestNS, apexNS(t, env.db, currentZone.ID))
	require.Zero(t, env.emits(current.ID))
}

func TestNSApplyResumesFromCursorAfterACrash(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	nodeID := env.node(t, "192.0.2.10", "")
	var mine []*models.DnsZone
	var domains []*models.Domain
	for range 4 {
		d, z := env.zone(t, nodeID, nsApplyOld)
		domains, mine = append(domains, d), append(mine, z)
	}
	total := env.zoneCount(t)

	first := env.service("runner-a")
	_, err := first.Start(t.Context(), "tester")
	require.NoError(t, err)

	// The first committed zone's event kills the run, the way a panel
	// process dying mid-batch would. Batches of zones the shared database
	// already holds on these names change nothing and go by first.
	ctx, cancel := context.WithCancel(t.Context())
	env.events.On(service.EventDomainDnsChanged, func(context.Context, service.Event) { cancel() })
	var tickErr error
	for range 100 {
		if tickErr = first.Tick(ctx); tickErr != nil {
			break
		}
	}
	require.Error(t, tickErr)
	crashed := env.latest(t)
	require.Equal(t, 1, crashed.Changed)
	require.NotNil(t, crashed.Cursor)
	_, err = env.db.Exec(`UPDATE dns_ns_apply_jobs SET claimed_by = 'dead', claimed_at = NOW() - interval '1 hour'`)
	require.NoError(t, err)

	job := env.tickUntil(t, env.service("runner-b"), models.NSApplyPhaseApply)
	require.Equal(t, total, job.Changed+job.Unchanged+job.Failed, "no zone is counted twice")
	for i, z := range mine {
		got := loadZone(t, env.db, z.ID)
		require.Equal(t, fleetTestNS, []string(got.Nameservers))
		require.Equal(t, z.Serial+1, got.Serial, "each zone is rewritten once")
		require.Equal(t, 1, env.emits(domains[i].ID))
	}
}

func TestNSApplyKeepsConcurrentRecordEdits(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	_, zone := env.zone(t, env.node(t, "192.0.2.10", ""), nsApplyOld)
	svc := env.service("runner-a")
	_, err := svc.Start(t.Context(), "tester")
	require.NoError(t, err)

	done := make(chan error, 1)
	err = repo.NewDnsRecordRepo(env.db).WithZoneLock(t.Context(), zone.ID, func(records *repo.DnsRecordRepo) error {
		if err := records.Create(t.Context(), &models.DnsRecord{ZoneID: zone.ID, Type: "A", Name: "edit", Content: "192.0.2.81", TTL: 300}); err != nil {
			return err
		}
		if err := records.IncrementZoneSerial(t.Context()); err != nil {
			return err
		}
		// Tick until the batch holding this zone runs: the shared
		// database can hold more zones than one batch.
		go func() {
			for {
				err := svc.Tick(t.Context())
				job, lerr := env.jobs.Latest(t.Context())
				if err != nil || lerr != nil || job.Phase != models.NSApplyPhaseApply {
					done <- errors.Join(err, lerr)
					return
				}
			}
		}()
		// Hold the zone until the job is blocked on it.
		require.Eventually(t, func() bool {
			var waiting int
			_ = env.db.QueryRow(`SELECT count(*) FROM pg_stat_activity
				WHERE wait_event_type = 'Lock' AND query LIKE '%FROM dns_zones WHERE id=$1 FOR UPDATE%'`).Scan(&waiting)
			return waiting > 0
		}, 10*time.Second, 20*time.Millisecond)
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, <-done)

	got := loadZone(t, env.db, zone.ID)
	require.Equal(t, zone.Serial+2, got.Serial)
	require.Equal(t, fleetTestNS, []string(got.Nameservers))
	require.Contains(t, zoneRecords(t, env.db, zone.ID), "A edit 192.0.2.81")
	require.Equal(t, fleetTestNS, apexNS(t, env.db, zone.ID))
}

func TestNSApplyFinishesOnItsOwnRevision(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.rev1.test")
	_, zone := env.zone(t, env.node(t, "192.0.2.10", ""), nsApplyOld)
	svc := env.service("runner-a")
	job, err := svc.Start(t.Context(), "tester")
	require.NoError(t, err)
	require.Equal(t, int64(1), job.SettingsRevision)

	raw, err := json.Marshal(map[string]any{"version": 1, "revision": 2,
		"entries": []service.FleetNameserver{{Name: "ns1.rev2.test", NodeID: uuid.New()}}})
	require.NoError(t, err)
	_, err = env.db.Exec(`UPDATE system_settings SET value = $2 WHERE key = $1`, service.FleetNameserversKey, string(raw))
	require.NoError(t, err)

	_, err = svc.Start(t.Context(), "tester")
	require.ErrorIs(t, err, service.ErrNSApplyRunning)
	env.tickUntil(t, svc, models.NSApplyPhaseApply)
	require.Equal(t, []string{"ns1.rev1.test."}, []string(loadZone(t, env.db, zone.ID).Nameservers))

	canceled, err := svc.Cancel(t.Context())
	require.NoError(t, err)
	require.Equal(t, models.NSApplyPhaseCanceled, canceled.Phase)
	next, err := svc.Start(t.Context(), "tester")
	require.NoError(t, err)
	require.Equal(t, int64(2), next.SettingsRevision)
	require.Equal(t, []string{"ns1.rev2.test."}, []string(next.Nameservers))
}

func TestNSApplyExcludesZonesCreatedAfterStart(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	nodeID := env.node(t, "192.0.2.10", "")
	_, original := env.zone(t, nodeID, nsApplyOld)
	svc := env.service("runner")
	job, err := svc.Start(t.Context(), "tester")
	require.NoError(t, err)

	// A later settings save governs new zones, even while this job keeps
	// applying the revision it started with.
	newNS := []string{"ns1.new.test."}
	_, later := env.zone(t, nodeID, newNS)
	env.tickUntil(t, svc, models.NSApplyPhaseApply)
	require.Equal(t, fleetTestNS, []string(loadZone(t, env.db, original.ID).Nameservers))
	require.Equal(t, newNS, []string(loadZone(t, env.db, later.ID).Nameservers))
	var included int
	require.NoError(t, env.db.QueryRow(`SELECT count(*) FROM dns_ns_apply_zones WHERE job_id = $1 AND zone_id = $2`, job.ID, later.ID).Scan(&included))
	require.Zero(t, included, "new zones must not be verified against an older settings revision")
}

func TestNSApplyRetriesFailedRecoveryPush(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domain, zone := env.zone(t, env.node(t, "192.0.2.10", ""), fleetTestNS)
	svc := env.service("runner").WithProbe(func(context.Context, netip.AddrPort, string) (string, []string, error) {
		return nsApplyOld[0], nsApplyOld, nil
	})
	job, err := svc.Start(t.Context(), "tester")
	require.NoError(t, err)
	env.tickUntil(t, svc, models.NSApplyPhaseApply)
	_, err = env.db.Exec(`DELETE FROM dns_ns_apply_zones WHERE job_id = $1 AND zone_id <> $2`, job.ID, zone.ID)
	require.NoError(t, err)
	failed := true
	env.events.On(service.EventDomainDnsChanged, func(context.Context, service.Event) {
		if failed {
			panic("push failed before delivery")
		}
	})
	require.NoError(t, svc.Tick(t.Context()))
	require.Equal(t, 1, env.emits(domain.ID))
	failed = false
	require.NoError(t, env.service("restarted").WithProbe(func(context.Context, netip.AddrPort, string) (string, []string, error) {
		return nsApplyOld[0], nsApplyOld, nil
	}).Tick(t.Context()))
	require.Equal(t, 2, env.emits(domain.ID), "a failed delivery must remain eligible for recovery")
}

func TestNSApplyRecoversAnUnservedZone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")
	domain, zone := env.zone(t, env.node(t, "192.0.2.10", ""), fleetTestNS)
	svc := env.service("runner").WithProbe(func(context.Context, netip.AddrPort, string) (string, []string, error) {
		if env.emits(domain.ID) == 0 {
			return "", nil, errors.New("answered REFUSED")
		}
		return fleetTestNS[0], fleetTestNS, nil
	})
	job, err := svc.Start(t.Context(), "tester")
	require.NoError(t, err)
	env.tickUntil(t, svc, models.NSApplyPhaseApply)
	_, err = env.db.Exec(`DELETE FROM dns_ns_apply_zones WHERE job_id = $1 AND zone_id <> $2`, job.ID, zone.ID)
	require.NoError(t, err)
	require.NoError(t, svc.Tick(t.Context()))
	require.Equal(t, 1, env.emits(domain.ID), "a missing zone needs recovery even without a stale SOA answer")
	require.Equal(t, models.NSApplyPhaseVerify, env.latest(t).Phase, "push acceptance alone is not verification")
	require.NoError(t, svc.Tick(t.Context()))
	require.Equal(t, models.NSApplyPhaseDone, env.latest(t).Phase)
	require.Equal(t, 1, env.latest(t).Verified)
}

// servedZone answers one zone with a SOA MNAME and NS set a test can change.
type servedZone struct {
	mu    sync.Mutex
	zone  string
	mname string
	ns    []string
}

func (s *servedZone) set(mname string, ns []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mname, s.ns = mname, ns
}

func (s *servedZone) ServeDNS(w dns.ResponseWriter, req *dns.Msg) {
	s.mu.Lock()
	h := dnsprobetest.Zone(s.zone, s.mname, s.ns)
	s.mu.Unlock()
	h(w, req)
}

func TestNSApplyVerifiesWhatEachNodeServes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")

	served, _ := env.zone(t, env.node(t, "192.0.2.10", ""), nsApplyOld)
	dual, _ := env.zone(t, env.node(t, "192.0.2.11", "2001:db8::11"), nsApplyOld)
	nodeC := env.node(t, "nodec.example.test", "")
	unaddressed, _ := env.zone(t, nodeC, nsApplyOld)

	right := func(zone string) *servedZone {
		return &servedZone{zone: zone, mname: fleetTestNS[0], ns: fleetTestNS}
	}
	dualV6 := right(dual.Name)
	dualV6.set("old1.apply.test.", fleetTestNS)
	servers := map[netip.Addr]netip.AddrPort{
		netip.MustParseAddr("192.0.2.10"):   dnsprobetest.Serve(t, right(served.Name)),
		netip.MustParseAddr("192.0.2.11"):   dnsprobetest.Serve(t, right(dual.Name)),
		netip.MustParseAddr("2001:db8::11"): dnsprobetest.Serve(t, dualV6),
		netip.MustParseAddr("192.0.2.12"):   dnsprobetest.Serve(t, right(unaddressed.Name)),
	}
	var mu sync.Mutex
	probed := map[netip.Addr]int{}
	svc := env.service("runner-a").WithProbe(func(ctx context.Context, target netip.AddrPort, zone string) (string, []string, error) {
		if target.Port() != 53 {
			return "", nil, errors.New("not the DNS port")
		}
		mu.Lock()
		probed[target.Addr()]++
		mu.Unlock()
		local, ok := servers[target.Addr()]
		if !ok {
			return "", nil, errors.New("not a test node")
		}
		return dnsprobe.QuerySOAAndNS(ctx, local, zone)
	})
	probes := func(a string) int {
		mu.Lock()
		defer mu.Unlock()
		return probed[netip.MustParseAddr(a)]
	}

	_, err := svc.Start(t.Context(), "tester")
	require.NoError(t, err)
	job := env.tickUntil(t, svc, models.NSApplyPhaseApply)
	require.Equal(t, models.NSApplyPhaseVerify, job.Phase)
	// Only this test's zones are verified; the shared database's others
	// have no node serving them here.
	_, err = env.db.Exec(`DELETE FROM dns_ns_apply_zones WHERE job_id = $1
		AND zone_id NOT IN (SELECT id FROM dns_zones WHERE domain_id = ANY($2))`,
		job.ID, pq.Array([]uuid.UUID{served.ID, dual.ID, unaddressed.ID}))
	require.NoError(t, err)

	require.NoError(t, svc.Tick(t.Context()))
	job = env.latest(t)
	require.Equal(t, models.NSApplyPhaseVerify, job.Phase)
	require.Equal(t, 1, job.Verified)
	require.Equal(t, 2, job.Pending)
	pending, total, err := env.jobs.PendingZones(t.Context(), job.ID, 200)
	require.NoError(t, err)
	require.Equal(t, 2, total)
	reasons := map[string]string{}
	for _, p := range pending {
		reasons[p.Domain] = p.Served
	}
	require.Contains(t, reasons[dual.Name], "2001:db8::11")
	require.Contains(t, reasons[dual.Name], "old1.apply.test.")
	require.Equal(t, "node has no literal address", reasons[unaddressed.Name])
	require.Equal(t, 1, probes("192.0.2.11"))
	require.Equal(t, 1, probes("2001:db8::11"))
	require.Equal(t, 2, env.emits(dual.ID), "a stale zone is pushed again once")

	// Nothing fixed: pending zones are checked again and the job waits.
	require.NoError(t, svc.Tick(t.Context()))
	job = env.latest(t)
	require.Equal(t, models.NSApplyPhaseVerify, job.Phase)
	require.Equal(t, 2, job.Pending)
	require.Equal(t, 2, probes("2001:db8::11"))
	require.Equal(t, 2, env.emits(dual.ID))
	require.Equal(t, 1, probes("192.0.2.10"), "a verified zone is not checked again")

	dualV6.set(fleetTestNS[0], fleetTestNS)
	_, err = env.db.Exec(`UPDATE nodes SET ip_address = '192.0.2.12' WHERE id = $1`, nodeC)
	require.NoError(t, err)
	require.NoError(t, svc.Tick(t.Context()))
	job = env.latest(t)
	require.Equal(t, models.NSApplyPhaseDone, job.Phase)
	require.Equal(t, 3, job.Verified)
	require.Zero(t, job.Pending)
}

// Zones whose account sits on a node without DNS, or on no node, have
// nothing to ask: they are counted as not served instead of verified, so
// the job still reaches done.
func TestNSApplyCountsZonesOnNodesWithoutDNSAsNotServed(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	env := newNSApplyEnv(t)
	useFleetNameservers(t, "ns1.fleet.test", "ns2.fleet.test")

	served, _ := env.zone(t, env.node(t, "192.0.2.20", ""), nsApplyOld)
	noDNS := env.node(t, "192.0.2.21", "")
	_, err := env.db.Exec(`UPDATE nodes SET dns_enabled = false WHERE id = $1`, noDNS)
	require.NoError(t, err)
	_, offZone := env.zone(t, noDNS, nsApplyOld)
	_, unplacedZone := env.zone(t, uuid.Nil, nsApplyOld)

	server := dnsprobetest.Serve(t, &servedZone{zone: served.Name, mname: fleetTestNS[0], ns: fleetTestNS})
	svc := env.service("runner-a").WithProbe(func(ctx context.Context, target netip.AddrPort, zone string) (string, []string, error) {
		if target.Addr() != netip.MustParseAddr("192.0.2.20") {
			return "", nil, errors.New("not a test node")
		}
		return dnsprobe.QuerySOAAndNS(ctx, server, zone)
	})

	_, err = svc.Start(t.Context(), "tester")
	require.NoError(t, err)
	job := env.tickUntil(t, svc, models.NSApplyPhaseApply)
	require.Equal(t, models.NSApplyPhaseVerify, job.Phase)
	var seeded int
	require.NoError(t, env.db.QueryRow(`SELECT count(*) FROM dns_ns_apply_zones WHERE job_id = $1 AND zone_id = ANY($2)`,
		job.ID, pq.Array([]uuid.UUID{offZone.ID, unplacedZone.ID})).Scan(&seeded))
	require.Zero(t, seeded, "zones nothing serves are not verified")
	require.GreaterOrEqual(t, job.NotServed, 2)
	notServed := job.NotServed

	// Only this test's served zone is left to verify; the shared database's
	// others have no node serving them here.
	_, err = env.db.Exec(`DELETE FROM dns_ns_apply_zones WHERE job_id = $1
		AND zone_id NOT IN (SELECT id FROM dns_zones WHERE domain_id = $2)`, job.ID, served.ID)
	require.NoError(t, err)
	require.NoError(t, svc.Tick(t.Context()))
	job = env.latest(t)
	require.Equal(t, models.NSApplyPhaseDone, job.Phase)
	require.Zero(t, job.Pending)
	require.Equal(t, notServed, job.NotServed)
}
