package service

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/crypto"
	"github.com/pidginhost/phpanel/core/internal/dnsprobe"
	mw "github.com/pidginhost/phpanel/core/internal/middleware"
	"github.com/pidginhost/phpanel/core/internal/models"
	"github.com/pidginhost/phpanel/core/internal/netguard"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

var (
	// ErrNSStageInProgress refuses a fleet nameserver edit while a stage is
	// staging or canceling.
	ErrNSStageInProgress = repo.ErrNSStageUnfinished
	// ErrNSStageNotFound means there is no stage to act on.
	ErrNSStageNotFound = errors.New("no nameserver stage exists")
	// ErrNSStageActivated refuses canceling a stage whose names are live.
	ErrNSStageActivated = errors.New("the nameserver stage is already active; removing nameservers requires the later publisher retirement feature")
	// ErrPublisherRetirementUnavailable refuses removing or replacing a
	// publisher until publisher retirement exists.
	ErrPublisherRetirementUnavailable = errors.New("removing a nameserver requires the later publisher retirement feature")
	// ErrNameserverAddresses means a nameserver name's public DNS does not
	// match its node; the error carries every reason.
	ErrNameserverAddresses = errors.New("nameserver DNS records do not match their nodes")
)

// StageJob is a staged fleet nameserver edit.
type StageJob = models.NSStageJob

const (
	nsStageInterval     = 15 * time.Second
	nsStageLease        = 2 * time.Minute
	nsStageLeaseRefresh = 20 * time.Second
	// nsStageListed bounds how many zones or nodes one reason names.
	nsStageListed = 5
	nsStageAudit  = "dns_nameserver_stage"
)

// errStageEvidenceStale means the cluster changed between collecting
// evidence and activating; the evidence is discarded.
var errStageEvidenceStale = errors.New("cluster state changed during verification; checking again")

// LoadClusterMembership reads, in tx, the committed fleet nameserver
// setting as active publishers plus the candidates of the staging job.
// An unset list is no active publishers.
func LoadClusterMembership(ctx context.Context, tx *sql.Tx) (ClusterMembership, error) {
	m, err := LoadActiveMembership(ctx, tx)
	if err != nil {
		return ClusterMembership{}, err
	}
	return withCandidates(ctx, tx, m)
}

// withCandidates adds the staging job's candidates, read through q, that
// m does not already list as active.
func withCandidates(ctx context.Context, q repo.DBTX, m ClusterMembership) (ClusterMembership, error) {
	candidates, err := repo.StagingCandidates(ctx, q)
	if err != nil {
		return ClusterMembership{}, err
	}
	m.Candidate = nil
	for _, id := range candidates {
		if !slices.Contains(m.Active, id) {
			m.Candidate = append(m.Candidate, id)
		}
	}
	return m, nil
}

// ActivationReady reports whether a node may take part in activating a new
// publisher set, and every reason it may not. PrerequisitesMet alone only
// allows dispatch; activation also needs the agent READY and the node's
// latest snapshot (desiredDigest, as the current view builds it) applied
// without conflicts or failures and confirmed by the agent's heartbeat.
func ActivationReady(id *models.NodeDNSIdentity, n *models.Node, h *models.NodeHealth, st *repo.DNSClusterNodeState, desiredDigest []byte, now time.Time, staleAfter time.Duration) (bool, []string) {
	_, reasons := id.PrerequisitesMet(n, h, now, staleAfter)
	// PrerequisitesMet already explains unavailable and invalid identities.
	if id != nil && id.State != models.DNSIdentityStateReady && id.State != models.DNSIdentityStateUnavailable &&
		id.State != models.DNSIdentityStateInvalid {
		r := "agent reports " + id.State
		if id.Reason != "" {
			r += ": " + id.Reason
		}
		reasons = append(reasons, r)
	}
	switch {
	case st == nil || st.DesiredGeneration == 0:
		reasons = append(reasons, "no cluster snapshot sent yet")
	case st.Incompatible:
		reasons = append(reasons, "agent "+cmp.Or(st.IncompatibleVersion, "unknown")+" does not implement DNS cluster configuration")
	case st.Dirty() || !bytes.Equal(st.DesiredDigest, desiredDigest):
		reasons = append(reasons, "a newer cluster snapshot is pending")
	case st.LastState != repo.DNSClusterStateApplied || st.AppliedGeneration != st.DesiredGeneration:
		r := fmt.Sprintf("cluster snapshot %d is not applied (%s", st.DesiredGeneration, st.LastState)
		if st.LastReason != "" {
			r += ": " + st.LastReason
		}
		reasons = append(reasons, r+")")
	case st.ConflictCount > 0 || st.FailedZones > 0:
		reasons = append(reasons, fmt.Sprintf("cluster snapshot applied with %d conflicts and %d failed zones", st.ConflictCount, st.FailedZones))
	case id != nil && id.AppliedGeneration != st.DesiredGeneration:
		reasons = append(reasons, fmt.Sprintf("agent heartbeat reports applied generation %d, expected %d", id.AppliedGeneration, st.DesiredGeneration))
	}
	return len(reasons) == 0, reasons
}

// nsAddressGate checks a nameserver name against its node's
// operator-entered addresses and returns every problem, or none.
type nsAddressGate interface {
	Check(ctx context.Context, name string, want []netip.Addr) []string
}

// dnsAddressGate checks public DNS: the name's A/AAAA must equal the
// node's addresses exactly (no CNAME), required parent glue must carry the
// same addresses, and each address must answer DNS over UDP and TCP on
// port 53. Parent servers are reached through netguard; the probed
// addresses are operator-entered literals.
type dnsAddressGate struct {
	lookup func(ctx context.Context, name string) dnsprobe.NameserverResult
	probe  func(ctx context.Context, server netip.AddrPort) error
}

func newDNSAddressGate() *dnsAddressGate {
	return &dnsAddressGate{
		lookup: dnsprobe.NewDelegationChecker(nil, netguard.New(netguard.Options{}), nil).Nameserver,
		probe:  dnsprobe.ProbeTransports,
	}
}

func (g *dnsAddressGate) Check(ctx context.Context, name string, want []netip.Addr) []string {
	if len(want) == 0 {
		return []string{name + ": its node has no usable IPv4 or IPv6 address"}
	}
	res := g.lookup(ctx, name)
	var reasons []string
	switch {
	case res.Error != "":
		reasons = append(reasons, name+": public DNS could not be checked: "+res.Error)
	case res.CNAME:
		reasons = append(reasons, name+" is a CNAME; a nameserver needs its own A/AAAA records")
	default:
		got := append(slices.Clone(res.A), res.AAAA...)
		if !sameAddrs(got, want) {
			reasons = append(reasons, fmt.Sprintf("%s resolves to %s, expected %s", name, addrList(got), addrList(want)))
		}
		if res.GlueRequired && !sameAddrs(res.Glue, want) {
			reasons = append(reasons, fmt.Sprintf("registrar glue for %s is %s, expected %s", name, addrList(res.Glue), addrList(want)))
		}
	}
	for _, a := range want {
		if err := g.probe(ctx, netip.AddrPortFrom(a, 53)); err != nil {
			reasons = append(reasons, name+": "+err.Error())
		}
	}
	return reasons
}

func sameAddrs(a, b []netip.Addr) bool {
	norm := func(in []netip.Addr) []netip.Addr {
		out := make([]netip.Addr, 0, len(in))
		for _, x := range in {
			out = append(out, x.Unmap())
		}
		slices.SortFunc(out, func(x, y netip.Addr) int { return x.Compare(y) })
		return slices.Compact(out)
	}
	return slices.Equal(norm(a), norm(b))
}

func addrList(addrs []netip.Addr) string {
	if len(addrs) == 0 {
		return "nothing"
	}
	return strings.Join(addrStrings(addrs), ", ")
}

// nodeAddresses returns the node's operator-entered literal addresses,
// or none when either entered address is not a usable literal.
func nodeAddresses(n *models.Node) []netip.Addr {
	if n == nil {
		return nil
	}
	v4, err4 := models.ValidateNodeIPv4(n.IPAddress)
	v6, err6 := models.ValidateNodeIPv6(n.IPv6Address)
	if err4 != nil || err6 != nil {
		return nil
	}
	var out []netip.Addr
	for _, s := range []string{v4, v6} {
		if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, a)
		}
	}
	return out
}

// checkNameserverAddresses runs the address gate on every entry.
func checkNameserverAddresses(ctx context.Context, gate nsAddressGate, nodes fleetNameserverNodes, entries []FleetNameserver) ([]string, error) {
	var reasons []string
	for _, e := range entries {
		node, err := nodes.FindByID(ctx, e.NodeID)
		if err != nil {
			return nil, fmt.Errorf("load node %s: %w", e.NodeID, err)
		}
		reasons = append(reasons, gate.Check(ctx, e.Name, nodeAddresses(node))...)
	}
	return reasons, nil
}

// saveStaged is SaveAtRevision with staging enabled. It removes nothing:
// a removal or replacement is refused. The same node set (rename or
// reorder) and the first single publisher are written directly; any
// added publisher becomes a stage job. Every edit waits for an
// unfinished stage.
func (s *FleetNameserverService) saveStaged(ctx context.Context, expected int64, entries []FleetNameserver) (FleetNameservers, *StageJob, error) {
	next, _, err := s.encode(ctx, expected+1, entries)
	if err != nil {
		return FleetNameservers{}, nil, err
	}
	cur, err := s.Load(ctx)
	if err != nil && !errors.Is(err, ErrFleetNameserversUnset) {
		return FleetNameservers{}, nil, err
	}
	if cur.Revision != expected {
		return FleetNameservers{}, nil, ErrFleetNameserversConflict
	}
	curNodes, added := map[uuid.UUID]bool{}, []uuid.UUID{}
	for _, e := range cur.Entries {
		curNodes[e.NodeID] = true
	}
	for _, e := range next.Entries {
		if !curNodes[e.NodeID] {
			added = append(added, e.NodeID)
		}
		delete(curNodes, e.NodeID)
	}
	if len(curNodes) > 0 {
		return FleetNameservers{}, nil, ErrPublisherRetirementUnavailable
	}

	if len(added) == 0 || (expected == 0 && len(next.Entries) == 1) {
		if len(next.Entries) >= 2 {
			if err := s.checkRenamed(ctx, cur, next); err != nil {
				return FleetNameservers{}, nil, err
			}
		}
		var saved FleetNameservers
		err := repo.WithDNSFleetActivationLock(ctx, s.db, func(tx *sql.Tx) error {
			job, err := repo.UnfinishedNSStageJob(ctx, tx, false)
			if err != nil {
				return err
			}
			if job != nil {
				return ErrNSStageInProgress
			}
			saved, err = s.saveIfRevisionTx(ctx, tx, expected, next.Entries)
			return err
		})
		if err != nil {
			return FleetNameservers{}, nil, err
		}
		s.emitSaved(ctx)
		return saved, nil, nil
	}

	job := &StageJob{BaseRevision: expected, Candidates: added}
	for _, e := range next.Entries {
		job.Entries = append(job.Entries, models.NSStageEntry{Name: e.Name, NodeID: e.NodeID})
	}
	if actor := mw.UserIDFromCtx(ctx); actor != uuid.Nil {
		job.CreatedBy = &actor
	}
	err = repo.WithDNSFleetActivationLock(ctx, s.db, func(tx *sql.Tx) error {
		stored, err := loadFleetNameserversTx(ctx, tx)
		if err != nil && !errors.Is(err, ErrFleetNameserversUnset) {
			return err
		}
		if stored.Revision != expected {
			return ErrFleetNameserversConflict
		}
		if s.capacity != nil {
			staged := ClusterMembership{Revision: expected, Active: cur.membership().Active, Candidate: added}
			if err := s.capacity.CheckCapacity(ctx, tx, staged, "", uuid.Nil); err != nil {
				return err
			}
		}
		return repo.CreateNSStageJob(ctx, tx, job)
	})
	if err != nil {
		return FleetNameservers{}, nil, err
	}
	return cur, job, nil
}

// checkRenamed runs the address gate on names the edit introduces, so a
// rename in a cluster never publishes a name that does not point at its
// node. A pure reorder checks nothing.
func (s *FleetNameserverService) checkRenamed(ctx context.Context, cur, next FleetNameservers) error {
	known := map[FleetNameserver]bool{}
	for _, e := range cur.Entries {
		known[e] = true
	}
	var renamed []FleetNameserver
	for _, e := range next.Entries {
		if !known[e] {
			renamed = append(renamed, e)
		}
	}
	if len(renamed) == 0 {
		return nil
	}
	gate := s.addresses
	if gate == nil {
		gate = newDNSAddressGate()
	}
	reasons, err := checkNameserverAddresses(ctx, gate, s.nodes, renamed)
	if err != nil {
		return err
	}
	if len(reasons) > 0 {
		return fmt.Errorf("%w: %s", ErrNameserverAddresses, strings.Join(reasons, "; "))
	}
	return nil
}

// NSStageService verifies staged publishers and activates or cancels the
// stage. One replica works a stage at a time under a database lease.
type NSStageService struct {
	db         *sql.DB
	stages     *repo.NSStageRepo
	state      *repo.DNSClusterStateRepo
	builder    *ClusterSnapshotBuilder
	fleet      *FleetNameserverService
	nodes      *repo.NodeRepo
	health     *repo.NodeHealthRepo
	identities *repo.NodeDNSIdentityRepo
	staleAfter time.Duration
	logger     *slog.Logger

	// Seams the tests replace.
	inventory          func(ctx context.Context, nodeID uuid.UUID) ([]*agentv1.ZoneHealthStatus, uint64, error)
	addresses          nsAddressGate
	interval           time.Duration
	lease              time.Duration
	leaseRefresh       time.Duration
	afterSettingsWrite func(ctx context.Context, tx *sql.Tx) error
}

// NewNSStageService builds the stage worker. fleet writes the setting on
// activation and emits its events; agent reads zone health.
func NewNSStageService(db *sql.DB, keyring *crypto.Keyring, agent *ApplyChangePusher, fleet *FleetNameserverService, staleAfter time.Duration, logger *slog.Logger) *NSStageService {
	if logger == nil {
		logger = slog.Default()
	}
	return &NSStageService{
		db:           db,
		stages:       repo.NewNSStageRepo(db),
		state:        repo.NewDNSClusterStateRepo(db, keyring),
		builder:      NewClusterSnapshotBuilder(keyring),
		fleet:        fleet,
		nodes:        repo.NewNodeRepo(db),
		health:       repo.NewNodeHealthRepo(db),
		identities:   repo.NewNodeDNSIdentityRepo(db),
		staleAfter:   staleAfter,
		logger:       logger,
		inventory:    agent.ReadZoneInventory,
		addresses:    newDNSAddressGate(),
		interval:     nsStageInterval,
		lease:        nsStageLease,
		leaseRefresh: nsStageLeaseRefresh,
	}
}

// CandidatePublishers lists the staging job's candidates that are not yet
// active publishers, read in the caller's transaction.
func (s *NSStageService) CandidatePublishers(ctx context.Context, tx *sql.Tx) ([]uuid.UUID, error) {
	m, err := LoadClusterMembership(ctx, tx)
	if err != nil {
		return nil, err
	}
	return m.Candidate, nil
}

// Status returns the latest stage, or nil when none ran.
func (s *NSStageService) Status(ctx context.Context) (*StageJob, error) {
	return s.stages.LatestNSStageJob(ctx)
}

// Cancel withdraws the staging job: candidates lose their role through
// newer snapshots and the job is canceled once each acknowledged. The
// active setting is unchanged. Canceling a stage that is already
// canceling or canceled succeeds again; an activated stage cannot be
// canceled. The request and its audit entry commit together.
func (s *NSStageService) Cancel(ctx context.Context, adminID uuid.UUID) error {
	return repo.WithDNSFleetActivationLock(ctx, s.db, func(tx *sql.Tx) error {
		job, err := repo.UnfinishedNSStageJob(ctx, tx, true)
		if err != nil {
			return err
		}
		if job == nil {
			latest, err := repo.LatestNSStageJobTx(ctx, tx)
			switch {
			case err != nil:
				return err
			case latest == nil:
				return ErrNSStageNotFound
			case latest.Phase == models.NSStagePhaseActivated:
				return ErrNSStageActivated
			}
			return nil // already canceled
		}
		if job.Phase == models.NSStagePhaseCanceling {
			return nil
		}
		if err := repo.MarkNSStageCanceling(ctx, tx, job.ID, adminID); err != nil {
			return err
		}
		return auditStage(ctx, tx, adminID, models.AuditUpdate, nsStageAudit, job.ID.String(), map[string]any{
			"phase": models.NSStagePhaseCanceling, "candidates": job.Candidates})
	})
}

func auditStage(ctx context.Context, tx *sql.Tx, actor uuid.UUID, action, resourceType, resourceID string, details any) error {
	raw, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode audit details: %w", err)
	}
	entry := &models.AuditLog{Role: models.RoleOwner, Action: action, ResourceType: resourceType, ResourceID: resourceID, Details: raw}
	if actor != uuid.Nil {
		entry.UserID = &actor
	}
	if err := repo.InsertAuditLog(ctx, tx, entry); err != nil {
		return fmt.Errorf("audit %s: %w", resourceType, err)
	}
	return nil
}

// Run checks stages until ctx ends, every 15 seconds.
func (s *NSStageService) Run(ctx context.Context, claimant string) {
	logger := s.logger.With("claimant", claimant)
	tick := time.NewTicker(s.interval)
	defer tick.Stop()
	for {
		if err := s.Pass(ctx); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "nameserver stage pass failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Pass claims every stage with work left and advances each once.
func (s *NSStageService) Pass(ctx context.Context) error {
	claims, err := s.stages.ClaimDue(ctx, s.lease)
	if err != nil {
		return err
	}
	var errs []error
	for i := range claims {
		errs = append(errs, s.runClaim(ctx, &claims[i]))
	}
	return errors.Join(errs...)
}

func (s *NSStageService) runClaim(ctx context.Context, c *repo.NSStageClaim) error {
	workCtx, cancel := context.WithCancel(ctx)
	stop := keepAlive(workCtx, s.leaseRefresh, func(beat context.Context) error {
		return s.stages.RefreshLease(beat, c, s.lease)
	}, cancel, s.logger)
	var err error
	switch c.Job.Phase {
	case models.NSStagePhaseStaging:
		err = s.verify(workCtx, c)
	case models.NSStagePhaseCanceling:
		err = s.checkCanceled(workCtx, c)
	case models.NSStagePhaseActivated:
		err = s.checkConverged(workCtx, c)
	}
	cancel()
	stop()
	releaseCtx, releaseCancel := finalizeContext(ctx)
	defer releaseCancel()
	if rerr := s.stages.Release(releaseCtx, c); rerr != nil {
		err = errors.Join(err, rerr)
	}
	if err != nil {
		return fmt.Errorf("nameserver stage %s: %w", c.Job.ID, err)
	}
	return nil
}

// stageState is one consistent read of what activation depends on.
type stageState struct {
	view    *ClusterView
	desired map[uuid.UUID]int64 // desired generation per participant
	// inFlight lists running account moves and restores; one that started
	// before the stage must finish before the new publishers activate.
	inFlight    []string
	fingerprint [32]byte
}

// participants are the nodes with a cluster role: publishers (active and
// candidate) and primaries. Nil while standalone.
func participants(v *ClusterView) []uuid.UUID {
	if !v.clustered() {
		return nil
	}
	ids := v.Membership.publishers()
	for id := range v.primaries() {
		ids = append(ids, id)
	}
	return sortedNodeIDs(ids)
}

// readState reads the membership, view, node desired generations and
// pins in tx and fingerprints them. With lock set the identity rows are
// held FOR SHARE, so a pin approval waits for the caller's commit.
func (s *NSStageService) readState(ctx context.Context, tx *sql.Tx, lock bool) (*stageState, error) {
	if lock {
		// Ordinary record edits lock the zone row, not the fleet. Hold those
		// rows before reading revisions so verification lasts until commit.
		if _, err := tx.ExecContext(ctx, `SELECT id FROM dns_zones ORDER BY id FOR SHARE`); err != nil {
			return nil, fmt.Errorf("lock nameserver stage zone revisions: %w", err)
		}
	}
	membership, err := LoadClusterMembership(ctx, tx)
	if err != nil {
		return nil, err
	}
	view, err := s.builder.LoadView(ctx, tx, membership)
	if err != nil {
		return nil, err
	}
	st := &stageState{view: view, desired: map[uuid.UUID]int64{}}
	h := sha256.New()
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(h, format, args...) } // hash writes never fail
	line("revision %d\nactive %v\ncandidate %v\n", membership.Revision,
		sortedNodeIDs(slices.Clone(membership.Active)), sortedNodeIDs(slices.Clone(membership.Candidate)))
	for _, z := range view.Zones {
		line("zone %s %s %t %t %d\n", z.Name, z.PrimaryNodeID, z.Confirmed, z.Verified, z.Revision)
	}
	ids := sortedNodeIDs(slicesKeys(view.Nodes))
	for _, id := range ids {
		n := view.Nodes[id]
		line("node %s %v %x %q %q %t key %s\n", id, n.Addrs, n.Pin, n.Problem, n.AgentProblem, n.Enrolled, view.Keys[id].Name)
	}
	stateQuery := `SELECT node_id, desired_generation, desired_digest FROM dns_cluster_node_state WHERE node_id = ANY($1) ORDER BY node_id`
	err = eachRow(ctx, dbQuerier(tx), "node state", stateQuery, []any{pq.Array(ids)}, func(r viewRows) error {
		var (
			id     uuid.UUID
			gen    int64
			digest []byte
		)
		if err := r.Scan(&id, &gen, &digest); err != nil {
			return err
		}
		st.desired[id] = gen
		line("state %s %d %x\n", id, gen, digest)
		return nil
	})
	if err != nil {
		return nil, err
	}
	pinQuery := `SELECT node_id, pending_pin FROM node_dns_identity WHERE node_id = ANY($1) ORDER BY node_id`
	if lock {
		pinQuery += ` FOR SHARE`
	}
	err = eachRow(ctx, dbQuerier(tx), "pins", pinQuery, []any{pq.Array(ids)}, func(r viewRows) error {
		var (
			id      uuid.UUID
			pending []byte
		)
		if err := r.Scan(&id, &pending); err != nil {
			return err
		}
		line("pending %s %x\n", id, pending)
		return nil
	})
	if err != nil {
		return nil, err
	}
	jobsQuery := `SELECT 'move ' || id FROM account_migrations WHERE status = 'running'
		UNION ALL SELECT 'restore ' || id FROM backup_restores WHERE status = 'running' ORDER BY 1`
	err = eachRow(ctx, dbQuerier(tx), "account jobs", jobsQuery, nil, func(r viewRows) error {
		var job string
		if err := r.Scan(&job); err != nil {
			return err
		}
		st.inFlight = append(st.inFlight, job)
		line("job %s\n", job)
		return nil
	})
	if err != nil {
		return nil, err
	}
	copy(st.fingerprint[:], h.Sum(nil))
	return st, nil
}

func slicesKeys[K comparable, V any](m map[K]V) []K {
	out := make([]K, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// readStateNow reads the state in its own REPEATABLE READ transaction.
func (s *NSStageService) readStateNow(ctx context.Context) (*stageState, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin nameserver stage view: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	st, err := s.readState(ctx, tx, false)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit nameserver stage view: %w", err)
	}
	return st, nil
}

// stageEvidence is what one verification pass found.
type stageEvidence struct {
	state        *stageState
	total, ready int
	reasons      []string
}

// verify collects evidence outside the fleet lock and activates when
// nothing blocks, or records why not.
func (s *NSStageService) verify(ctx context.Context, c *repo.NSStageClaim) error {
	ev, err := s.collect(ctx, &c.Job)
	if err != nil {
		return errors.Join(err, s.stages.RecordProgress(ctx, c, "verification failed: "+err.Error(), c.Job.ZonesTotal, c.Job.ZonesReady, nil, nil))
	}
	fp := ev.state.fingerprint[:]
	if len(ev.reasons) == 0 {
		err = s.activate(ctx, c, ev)
		if err == nil {
			return nil
		}
		switch {
		case errors.Is(err, errStageEvidenceStale):
			ev.reasons = []string{err.Error()}
		case errors.Is(err, ErrFleetNameserversConflict):
			// Someone wrote the setting outside this stage; only the operator
			// can decide which list wins.
			ev.reasons = []string{"the active nameserver list changed; cancel this stage and save again"}
		default:
			return errors.Join(err, s.stages.RecordProgress(ctx, c, "activation failed: "+err.Error(), ev.total, ev.ready, fp, ev.state.desired))
		}
	}
	return s.stages.RecordProgress(ctx, c, strings.Join(ev.reasons, "; "), ev.total, ev.ready, fp, ev.state.desired)
}

// collect gathers every readiness fact for job: each participant is
// activation ready at its current snapshot, every zone is confirmed on
// its primary and copied to every candidate at the primary's serial, and
// every selected name's public DNS matches its node.
func (s *NSStageService) collect(ctx context.Context, job *StageJob) (*stageEvidence, error) {
	st, err := s.readStateNow(ctx)
	if err != nil {
		return nil, err
	}
	ev := &stageEvidence{state: st, total: len(st.view.Zones)}
	v := st.view
	if missing := v.MissingKeys(); len(missing) > 0 {
		ev.reasons = append(ev.reasons, "primaries waiting for transfer keys: "+listIDs(missing))
	}
	if len(st.inFlight) > 0 {
		ev.reasons = append(ev.reasons, "account moves or restores in progress: "+listNames(st.inFlight))
	}
	now := time.Now()
	reasons, err := s.readinessReasons(ctx, s.db, v, st.desired, false, now)
	if err != nil {
		return nil, err
	}
	ev.reasons = append(ev.reasons, reasons...)
	var pending []string
	for _, z := range v.Zones {
		if !z.Verified {
			pending = append(pending, z.Name)
		}
	}
	if len(pending) > 0 {
		ev.reasons = append(ev.reasons, "zones not yet published by their primary: "+listNames(pending))
	}
	ready, copies := s.zoneCopies(ctx, v)
	ev.ready = ready
	ev.reasons = append(ev.reasons, copies...)

	entries := make([]FleetNameserver, len(job.Entries))
	for i, e := range job.Entries {
		entries[i] = FleetNameserver{Name: e.Name, NodeID: e.NodeID}
	}
	reasons, err = checkNameserverAddresses(ctx, s.addresses, s.nodes, entries)
	if err != nil {
		return nil, err
	}
	ev.reasons = append(ev.reasons, reasons...)
	return ev, nil
}

// readinessReasons judges every participant of v at now with reads
// through q; see nodeReasons.
func (s *NSStageService) readinessReasons(ctx context.Context, q repo.DBTX, v *ClusterView, desired map[uuid.UUID]int64, share bool, now time.Time) ([]string, error) {
	var out []string
	for _, id := range participants(v) {
		reasons, err := s.nodeReasons(ctx, q, v, id, desired[id], share, now)
		if err != nil {
			return nil, err
		}
		out = append(out, reasons...)
	}
	return out, nil
}

// nodeReasons returns why node id is not activation ready, prefixed with
// the node, judged against the snapshot the view builds for it and the
// desired generation the state read saw. Reads go through q; with share
// set the node's cluster state row is held until q commits, so a new
// apply outcome waits for the activation.
func (s *NSStageService) nodeReasons(ctx context.Context, q repo.DBTX, v *ClusterView, id uuid.UUID, desired int64, share bool, now time.Time) ([]string, error) {
	prefix := "node " + id.String() + ": "
	digest, problem := snapshotDigest(v, id)
	if problem != "" {
		return []string{prefix + problem}, nil
	}
	node, err := repo.FindNodeByIDTx(ctx, q, id)
	if err != nil {
		return nil, err
	}
	health, err := s.health.GetTx(ctx, q, id)
	if err != nil {
		return nil, err
	}
	identity, err := s.identities.GetTx(ctx, q, id)
	if err != nil {
		return nil, err
	}
	st, err := s.state.GetTx(ctx, q, id, share)
	if err != nil {
		return nil, err
	}
	if st != nil && st.DesiredGeneration != desired {
		return []string{prefix + "a newer cluster snapshot is pending"}, nil
	}
	if node != nil {
		prefix = "node " + node.Name + ": "
	}
	_, reasons := ActivationReady(identity, node, health, st, digest, now, s.staleAfter)
	for i := range reasons {
		reasons[i] = prefix + reasons[i]
	}
	return reasons, nil
}

// snapshotDigest is the digest of the snapshot v builds for id, or why
// none can be built; a build problem blocks activation, it is not a failure.
func snapshotDigest(v *ClusterView, id uuid.UUID) ([]byte, string) {
	req, _, err := BuildNodeSnapshot(v, id)
	if err != nil {
		return nil, err.Error()
	}
	return req.GetDigest(), ""
}

// zoneCopies reads the complete zone health of every primary and
// candidate and counts the zones every candidate holds at the primary's
// serial (RFC 1982 equal).
func (s *NSStageService) zoneCopies(ctx context.Context, v *ClusterView) (int, []string) {
	candidates := v.Membership.Candidate
	read := sortedNodeIDs(append(slices.Clone(candidates), slicesKeys(v.primaries())...))
	inventory := map[uuid.UUID]map[string]uint32{}
	var reasons []string
	for _, id := range read {
		zones, _, err := s.inventory(ctx, id)
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("node %s zone health could not be read: %v", id, err))
			continue
		}
		inventory[id] = map[string]uint32{}
		for _, z := range zones {
			inventory[id][strings.TrimSuffix(strings.ToLower(z.GetZone()), ".")] = z.GetSerial()
		}
	}
	ready := 0
	var waiting []string
	for _, z := range v.Zones {
		if reason := v.blockedPrimary(z.PrimaryNodeID); reason != "" {
			waiting = append(waiting, fmt.Sprintf("%s (primary %s %s)", z.Name, z.PrimaryNodeID, reason))
			continue
		}
		primary, ok := inventory[z.PrimaryNodeID][z.Name]
		if !ok {
			waiting = append(waiting, z.Name+" (not served by its primary)")
			continue
		}
		copied := true
		for _, c := range candidates {
			if c == z.PrimaryNodeID {
				continue
			}
			serial, ok := inventory[c][z.Name]
			if cmp, defined := SerialCompare(serial, primary); !ok || !defined || cmp != 0 {
				copied = false
				waiting = append(waiting, fmt.Sprintf("%s on %s", z.Name, c))
				break
			}
		}
		if copied {
			ready++
		}
	}
	if ready < len(v.Zones) {
		reasons = append(reasons, fmt.Sprintf("%d of %d zones copied to the new nameservers; waiting for %s",
			ready, len(v.Zones), listNames(waiting)))
	}
	return ready, reasons
}

func listNames(names []string) string {
	if len(names) <= nsStageListed {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:nsStageListed], ", "), len(names)-nsStageListed)
}

func listIDs(ids []uuid.UUID) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = id.String()
	}
	return listNames(names)
}

// activate writes the staged list under the fleet lock if nothing changed
// since the evidence was read: the setting CAS, the activated stage, the
// dirty marks for the new publisher address set and the audit entry
// commit together or not at all.
func (s *NSStageService) activate(ctx context.Context, c *repo.NSStageClaim, ev *stageEvidence) error {
	var saved FleetNameservers
	err := repo.WithDNSFleetActivationLock(ctx, s.db, func(tx *sql.Tx) error {
		job, err := repo.LockNSStageJob(ctx, tx, c.Job.ID)
		if err != nil {
			return err
		}
		if job == nil || job.Phase != models.NSStagePhaseStaging {
			return repo.ErrNSStageLeaseLost
		}
		now, err := s.readState(ctx, tx, true)
		if err != nil {
			return err
		}
		if now.fingerprint != ev.state.fingerprint {
			return errStageEvidenceStale
		}
		// Readiness may have changed while the zones and names were checked:
		// judge every participant again on what this transaction reads.
		reasons, err := s.readinessReasons(ctx, tx, now.view, now.desired, true, time.Now())
		if err != nil {
			return err
		}
		if len(reasons) > 0 {
			return fmt.Errorf("%w: %s", errStageEvidenceStale, strings.Join(reasons, "; "))
		}
		entries := make([]FleetNameserver, len(job.Entries))
		for i, e := range job.Entries {
			entries[i] = FleetNameserver{Name: e.Name, NodeID: e.NodeID}
		}
		if saved, err = s.fleet.saveIfRevisionTx(ctx, tx, job.BaseRevision, entries); err != nil {
			return err
		}
		if s.afterSettingsWrite != nil {
			if err := s.afterSettingsWrite(ctx, tx); err != nil {
				return err
			}
		}
		if err := s.stages.MarkActivated(ctx, tx, c, saved.Revision, ev.total); err != nil {
			return err
		}
		// The trigger on the setting marks too; the explicit mark keeps the
		// new publisher address set durable whatever the trigger does.
		if err := repo.MarkDNSClusterAllDirty(ctx, tx); err != nil {
			return err
		}
		actor := uuid.Nil
		if job.CreatedBy != nil {
			actor = *job.CreatedBy
		}
		return auditStage(ctx, tx, actor, models.AuditUpdate, "dns_nameservers", FleetNameserversKey, map[string]any{
			"revision": saved.Revision, "entries": saved.Entries, "stage_id": job.ID, "activated": true})
	})
	if err != nil {
		return err
	}
	s.logger.InfoContext(ctx, "staged nameservers activated", "stage_id", c.Job.ID, "revision", saved.Revision)
	s.fleet.emitSaved(ctx)
	return nil
}

// checkConverged keeps an activated stage visible until every
// participant applied a snapshot carrying the new publisher address set.
func (s *NSStageService) checkConverged(ctx context.Context, c *repo.NSStageClaim) error {
	st, err := s.readStateNow(ctx)
	if err != nil {
		return err
	}
	var pending []string
	for _, id := range participants(st.view) {
		req, _, err := BuildNodeSnapshot(st.view, id)
		if err != nil {
			pending = append(pending, id.String())
			continue
		}
		ns, err := s.state.Get(ctx, id)
		if err != nil {
			return err
		}
		applied, err := appliedRequest(ns)
		if err != nil {
			return err
		}
		if applied == nil || !slices.Equal(applied.GetPublisherAddresses(), req.GetPublisherAddresses()) {
			pending = append(pending, id.String())
		}
	}
	if len(pending) == 0 {
		return s.stages.MarkConverged(ctx, c)
	}
	return s.stages.RecordProgress(ctx, c, "waiting for nodes to apply the new nameserver set: "+listNames(pending),
		c.Job.ZonesTotal, c.Job.ZonesReady, c.Job.Fingerprint, c.Job.TargetGenerations)
}

func appliedRequest(st *repo.DNSClusterNodeState) (*agentv1.ApplyDNSClusterRequest, error) {
	if st == nil || st.AppliedRequest == nil {
		return nil, nil
	}
	req := &agentv1.ApplyDNSClusterRequest{}
	if err := proto.Unmarshal(st.AppliedRequest, req); err != nil {
		return nil, fmt.Errorf("decode applied DNS cluster request of node %s: %w", st.NodeID, err)
	}
	return req, nil
}

// checkCanceled completes a cancellation once every candidate that was
// ever sent a snapshot applied its current one (an empty withdrawal
// unless it is still a primary, and then reports standalone), and no
// other node's applied snapshot still lets a candidate transfer as a
// publisher. An offline candidate keeps the job pending.
func (s *NSStageService) checkCanceled(ctx context.Context, c *repo.NSStageClaim) error {
	st, err := s.readStateNow(ctx)
	if err != nil {
		return err
	}
	v := st.view
	stillPrimary := v.primaries()
	var pending []string
	for _, id := range c.Job.Candidates {
		ns, err := s.state.Get(ctx, id)
		if err != nil {
			return err
		}
		if ns == nil || ns.DesiredGeneration == 0 {
			continue // never received anything
		}
		req, participates, err := BuildNodeSnapshot(v, id)
		switch {
		case err != nil:
			pending = append(pending, fmt.Sprintf("%s: %v", id, err))
			continue
		case !participates:
			continue
		}
		if ns.Dirty() || !bytes.Equal(ns.DesiredDigest, req.GetDigest()) || ns.LastState != repo.DNSClusterStateApplied ||
			ns.AppliedGeneration != ns.DesiredGeneration {
			reason := ns.LastState
			if ns.LastReason != "" {
				reason += ": " + ns.LastReason
			}
			pending = append(pending, fmt.Sprintf("%s has not applied its cleanup (%s)", id, reason))
			continue
		}
		if req.GetPrimary() == nil && len(req.GetSecondaries()) == 0 {
			identity, err := s.identities.Get(ctx, id)
			if err != nil {
				return err
			}
			if identity == nil || identity.State != models.DNSIdentityStateStandalone || identity.AppliedGeneration != ns.DesiredGeneration {
				pending = append(pending, fmt.Sprintf("%s has not reported standalone yet", id))
			}
		}
	}
	trusting, err := s.trustingCandidates(ctx, slicesKeys(v.Nodes), c.Job.Candidates, stillPrimary)
	if err != nil {
		return err
	}
	pending = append(pending, trusting...)
	if len(pending) == 0 {
		return s.stages.MarkCanceled(ctx, c)
	}
	return s.stages.RecordProgress(ctx, c, "pending cancellation: "+listNames(pending),
		c.Job.ZonesTotal, c.Job.ZonesReady, c.Job.Fingerprint, c.Job.TargetGenerations)
}

// trustingCandidates checks acknowledged and desired snapshots: a lost
// apply reply can hide an access grant until a newer revocation applies.
func (s *NSStageService) trustingCandidates(ctx context.Context, nodes, candidates []uuid.UUID, primaries map[uuid.UUID]bool) ([]string, error) {
	var out []string
	for _, id := range sortedNodeIDs(nodes) {
		if slices.Contains(candidates, id) {
			continue
		}
		ns, err := s.state.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if ns == nil {
			continue
		}
		applied, err := appliedRequest(ns)
		if err != nil {
			return nil, err
		}
		desired := &agentv1.ApplyDNSClusterRequest{}
		if err := proto.Unmarshal(ns.DesiredRequest, desired); err != nil {
			return nil, fmt.Errorf("decode desired DNS cluster request of node %s: %w", id, err)
		}
		for _, cand := range candidates {
			trusted := false
			for _, req := range []*agentv1.ApplyDNSClusterRequest{applied, desired} {
				trusted = trusted || slices.Contains(req.GetPrimary().GetPublisherNodeIds(), cand.String())
				if !primaries[cand] {
					trusted = trusted || slices.ContainsFunc(req.GetPeers(), func(p *agentv1.DNSClusterPeer) bool { return p.GetNodeId() == cand.String() })
				}
			}
			if trusted {
				out = append(out, fmt.Sprintf("%s still trusts %s", id, cand))
			}
		}
	}
	return out, nil
}
