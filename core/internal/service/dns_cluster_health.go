package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	agentv1 "github.com/pidginhost/phpanel-server-agent/gen/proto/agent/v1"
	"github.com/pidginhost/phpanel/core/internal/crypto"
	"github.com/pidginhost/phpanel/core/internal/repo"
)

// Zone copy states in dns_cluster_zone_health.
const (
	DNSZoneHealthEqual   = "equal"
	DNSZoneHealthBehind  = "behind"
	DNSZoneHealthAhead   = "ahead"
	DNSZoneHealthMissing = "missing"
	DNSZoneHealthExpired = "expired"
	DNSZoneHealthUnknown = "unknown"
)

const (
	// dnsHealthInterval is the time between two health polls fleet-wide.
	dnsHealthInterval = 5 * time.Minute
	// dnsHealthCheckEvery is how often a replica checks whether a poll is due.
	dnsHealthCheckEvery   = 30 * time.Second
	dnsHealthLease        = 2 * time.Minute
	dnsHealthLeaseRefresh = 30 * time.Second
	dnsHealthNodeTimeout  = 30 * time.Second
	// dnsHealthSamples bounds how often one poll samples again after the
	// zone ownership changed under it; then it waits for the next poll.
	dnsHealthSamples = 3
	// dnsHealthFirstTransfer is how long a copy may wait for its first
	// transfer before it counts as missing.
	dnsHealthFirstTransfer = 15 * time.Minute
)

var errDNSHealthOwnershipChanged = errors.New("DNS zone ownership changed during the health sample")

// DNSClusterHealthService polls the zone health of every DNS cluster
// publisher (active and candidate) and zone primary every five minutes
// and persists one row per zone copy. One replica polls at a time under a
// database lease.
type DNSClusterHealthService struct {
	db      *sql.DB
	state   *repo.DNSClusterStateRepo
	builder *ClusterSnapshotBuilder
	logger  *slog.Logger

	// Seams the tests replace.
	inventory    func(ctx context.Context, nodeID uuid.UUID) ([]*agentv1.ZoneHealthStatus, uint64, error)
	interval     time.Duration
	checkEvery   time.Duration
	lease        time.Duration
	leaseRefresh time.Duration
}

// NewDNSClusterHealthService builds the poller; agent reads complete zone
// inventories and keyring opens the applied snapshots.
func NewDNSClusterHealthService(db *sql.DB, keyring *crypto.Keyring, agent *ApplyChangePusher, logger *slog.Logger) *DNSClusterHealthService {
	if logger == nil {
		logger = slog.Default()
	}
	return &DNSClusterHealthService{
		db:           db,
		state:        repo.NewDNSClusterStateRepo(db, keyring),
		builder:      NewClusterSnapshotBuilder(keyring),
		logger:       logger,
		inventory:    agent.ReadZoneInventory,
		interval:     dnsHealthInterval,
		checkEvery:   dnsHealthCheckEvery,
		lease:        dnsHealthLease,
		leaseRefresh: dnsHealthLeaseRefresh,
	}
}

// Run polls whenever a poll is due until ctx ends.
func (h *DNSClusterHealthService) Run(ctx context.Context, claimant string) {
	logger := h.logger.With("claimant", claimant)
	tick := time.NewTicker(h.checkEvery)
	defer tick.Stop()
	for {
		if err := h.Pass(ctx, claimant); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "DNS cluster health poll failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Pass polls once if a poll is due and no other replica holds the lease.
// A poll that fails is retried at the next one; a lost lease or shutdown
// leaves the poll due for whoever claims it next.
func (h *DNSClusterHealthService) Pass(ctx context.Context, claimant string) error {
	token, ok, err := h.claim(ctx, claimant)
	if err != nil || !ok {
		return err
	}
	workCtx, cancel := context.WithCancel(ctx)
	stop := keepAlive(workCtx, h.leaseRefresh, func(beat context.Context) error {
		return h.refresh(beat, token)
	}, cancel, h.logger)
	err = h.poll(workCtx, token)
	cancel()
	stop()
	if err == nil {
		return nil
	}
	releaseCtx, releaseCancel := finalizeContext(ctx)
	defer releaseCancel()
	reschedule := ctx.Err() == nil && !errors.Is(err, repo.ErrJobNotRunning)
	return errors.Join(err, h.release(releaseCtx, token, reschedule, err.Error()))
}

func (h *DNSClusterHealthService) claim(ctx context.Context, claimant string) (uuid.UUID, bool, error) {
	token := uuid.New()
	res, err := h.db.ExecContext(ctx, `UPDATE dns_cluster_health_poll
		SET claim_token = $1, claimant = $2, claim_expires_at = NOW() + make_interval(secs => $3)
		WHERE next_poll_at <= NOW() AND (claim_expires_at IS NULL OR claim_expires_at <= NOW())`,
		token, claimant, h.lease.Seconds())
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("claim DNS cluster health poll: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("claim DNS cluster health poll: %w", err)
	}
	return token, n == 1, nil
}

func (h *DNSClusterHealthService) refresh(ctx context.Context, token uuid.UUID) error {
	res, err := h.db.ExecContext(ctx, `UPDATE dns_cluster_health_poll
		SET claim_expires_at = NOW() + make_interval(secs => $2)
		WHERE claim_token = $1 AND claim_expires_at > NOW()`, token, h.lease.Seconds())
	if err != nil {
		return fmt.Errorf("refresh DNS cluster health lease: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return fmt.Errorf("DNS cluster health lease lost: %w", repo.ErrJobNotRunning)
	}
	return nil
}

// release gives the lease up; with reschedule set the next poll is due
// one interval from now and lastErr says why this one failed.
func (h *DNSClusterHealthService) release(ctx context.Context, token uuid.UUID, reschedule bool, lastErr string) error {
	query := `UPDATE dns_cluster_health_poll SET claim_token = NULL, claimant = '', claim_expires_at = NULL
		WHERE claim_token = $1`
	args := []any{token}
	if reschedule {
		query = `UPDATE dns_cluster_health_poll SET claim_token = NULL, claimant = '', claim_expires_at = NULL,
			next_poll_at = NOW() + make_interval(secs => $2), last_error = $3 WHERE claim_token = $1`
		args = append(args, h.interval.Seconds(), lastErr)
	}
	if _, err := h.db.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("release DNS cluster health poll: %w", err)
	}
	return nil
}

// healthSample is what one sample read: the ownership view it was taken
// under, the applied snapshot of each node, what earlier samples recorded
// and every node's inventory.
type healthSample struct {
	view        *ClusterView
	fingerprint [32]byte
	now         time.Time // database time of the view read
	nodes       []uuid.UUID
	history     map[string]copyHistory // by node + "/" + zone
	states      map[uuid.UUID]*repo.DNSClusterNodeState
	applied     map[uuid.UUID]map[string]bool // publisher -> secondary zones it applied
	inventory   map[uuid.UUID]map[string]*agentv1.ZoneHealthStatus
	readErr     map[uuid.UUID]error
}

// poll samples until one sample is taken under an unchanged ownership
// view and writes it, or gives up after dnsHealthSamples invalidations.
func (h *DNSClusterHealthService) poll(ctx context.Context, token uuid.UUID) error {
	for try := 1; ; try++ {
		s, err := h.readView(ctx)
		if err != nil {
			return err
		}
		h.readInventories(ctx, s)
		err = h.write(ctx, token, s.fingerprint, s.judge(), participants(s.view))
		if !errors.Is(err, errDNSHealthOwnershipChanged) {
			return err
		}
		if try == dnsHealthSamples {
			return fmt.Errorf("%w %d times; sampling again at the next poll", err, try)
		}
	}
}

// readView reads the ownership view and every polled node's cluster state
// in one snapshot, before any inventory: a zone applied by then must be in
// an inventory read after.
func (h *DNSClusterHealthService) readView(ctx context.Context) (*healthSample, error) {
	tx, err := h.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin DNS cluster health view: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	v, fp, err := h.ownership(ctx, tx)
	if err != nil {
		return nil, err
	}
	s := &healthSample{view: v, fingerprint: fp, states: map[uuid.UUID]*repo.DNSClusterNodeState{},
		applied: map[uuid.UUID]map[string]bool{}, history: map[string]copyHistory{}}
	if err := tx.QueryRowContext(ctx, `SELECT NOW()`).Scan(&s.now); err != nil {
		return nil, fmt.Errorf("read DNS cluster health time: %w", err)
	}
	err = eachRow(ctx, dbQuerier(tx), "zone health history", `SELECT node_id, zone, last_ok_at IS NOT NULL, first_pending_at
		FROM dns_cluster_zone_health`, nil, func(r viewRows) error {
		var (
			id   uuid.UUID
			zone string
			h    copyHistory
		)
		if err := r.Scan(&id, &zone, &h.hadContents, &h.pendingSince); err != nil {
			return err
		}
		s.history[id.String()+"/"+zone] = h
		return nil
	})
	if err != nil {
		return nil, err
	}
	ids := v.Membership.publishers()
	for id := range v.primaries() {
		ids = append(ids, id)
	}
	s.nodes = sortedNodeIDs(ids)
	for _, id := range s.nodes {
		st, err := h.state.GetTx(ctx, tx, id, false)
		if err != nil {
			return nil, err
		}
		s.states[id] = st
		req, err := appliedRequest(st)
		if err != nil {
			return nil, err
		}
		s.applied[id] = map[string]bool{}
		for _, z := range req.GetSecondaries() {
			s.applied[id][z.GetZone()] = true
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit DNS cluster health view: %w", err)
	}
	return s, nil
}

// ownership reads the publishers and each zone's primary through tx and
// fingerprints them.
func (h *DNSClusterHealthService) ownership(ctx context.Context, tx *sql.Tx) (*ClusterView, [32]byte, error) {
	m, err := LoadClusterMembership(ctx, tx)
	if err != nil {
		return nil, [32]byte{}, err
	}
	v, err := h.builder.loadView(ctx, dbQuerier(tx), m, nil, false)
	if err != nil {
		return nil, [32]byte{}, err
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "revision %d\nactive %v\ncandidate %v\n", m.Revision, // hash writes never fail
		sortedNodeIDs(slices.Clone(m.Active)), sortedNodeIDs(slices.Clone(m.Candidate)))
	for _, z := range v.Zones {
		_, _ = fmt.Fprintf(hash, "zone %s %s %t %q\n", z.Name, z.PrimaryNodeID, z.Confirmed, v.blockedPrimary(z.PrimaryNodeID))
	}
	var fp [32]byte
	copy(fp[:], hash.Sum(nil))
	return v, fp, nil
}

// readInventories reads every polled node's complete zone inventory. A
// node that cannot be read completely has no inventory, only an error.
func (h *DNSClusterHealthService) readInventories(ctx context.Context, s *healthSample) {
	s.inventory = map[uuid.UUID]map[string]*agentv1.ZoneHealthStatus{}
	s.readErr = map[uuid.UUID]error{}
	for _, id := range s.nodes {
		callCtx, cancel := context.WithTimeout(ctx, dnsHealthNodeTimeout)
		zones, _, err := h.inventory(callCtx, id)
		cancel()
		if err != nil {
			s.readErr[id] = err
			continue
		}
		inv := map[string]*agentv1.ZoneHealthStatus{}
		for _, z := range zones {
			inv[strings.TrimSuffix(strings.ToLower(z.GetZone()), ".")] = z
		}
		s.inventory[id] = inv
	}
}

// copyHistory is what earlier samples recorded about one copy.
type copyHistory struct {
	hadContents  bool
	pendingSince *time.Time
}

// zoneHealthRow is one copy's sample as written to the table. Pending
// marks an empty copy that has never held contents: it is waiting for
// its first transfer, and first_pending_at keeps when that was first seen.
type zoneHealthRow struct {
	NodeID          uuid.UUID `json:"node_id"`
	Zone            string    `json:"zone"`
	State           string    `json:"state"`
	Serial          *int64    `json:"serial"`
	PrimarySerial   *int64    `json:"primary_serial"`
	ExpiresIn       *int64    `json:"expires_in"`
	ApplyGeneration *int64    `json:"apply_generation"`
	ApplyState      *string   `json:"apply_state"`
	Reason          string    `json:"reason"`
	Pending         bool      `json:"pending"`
}

func serialOf(z *agentv1.ZoneHealthStatus) *int64 {
	v := int64(z.GetSerial())
	return &v
}

// expiresOf is a secondary copy's remaining expiry; a primary copy has
// none. 0 means Knot has no expiry scheduled.
func expiresOf(z *agentv1.ZoneHealthStatus) *int64 {
	if z.GetType() != "slave" {
		return nil
	}
	v := min(int64(z.GetExpiresIn()), math.MaxInt32) // the column is int; Knot expiries are far below it
	return &v
}

// empty: Knot holds no contents for the copy (never transferred, or
// dropped when it expired). The agent reports serial 0 for it and never
// uses 0 for a zone with contents.
func empty(z *agentv1.ZoneHealthStatus) bool {
	return z.GetSerial() == 0
}

// judge turns the sample into one row per zone copy: each zone on its
// primary and, while the cluster is active, each confirmed zone on every
// other publisher. The zones of a primary left out of the cluster count
// as missing on every other publisher.
func (s *healthSample) judge() []zoneHealthRow {
	var rows []zoneHealthRow
	add := func(node uuid.UUID, zone string, fill func(r *zoneHealthRow)) {
		r := zoneHealthRow{NodeID: node, Zone: zone}
		if st := s.states[node]; st != nil {
			gen, state := st.AppliedGeneration, st.LastState
			r.ApplyGeneration, r.ApplyState = &gen, &state
		}
		fill(&r)
		rows = append(rows, r)
	}
	unread := func(id uuid.UUID) string {
		return fmt.Sprintf("zone health of node %s could not be read: %v", id, s.readErr[id])
	}
	clustered := s.view.clustered()
	publishers := s.view.Membership.publishers()
	for _, z := range s.view.Zones {
		p := z.PrimaryNodeID
		pz, pHas := s.inventory[p][z.Name]
		pHas = pHas && !empty(pz) // an empty primary serves nothing to copy
		add(p, z.Name, func(r *zoneHealthRow) {
			switch {
			case s.readErr[p] != nil:
				r.State, r.Reason = DNSZoneHealthUnknown, unread(p)
			case pHas:
				r.State, r.Serial, r.PrimarySerial = DNSZoneHealthEqual, serialOf(pz), serialOf(pz)
			case z.Confirmed:
				r.State, r.Reason = DNSZoneHealthMissing, "the primary does not serve this zone"
			default:
				r.State, r.Reason = DNSZoneHealthUnknown, "not yet published on its primary"
			}
		})
		if blocked := s.view.blockedPrimary(p); clustered && blocked != "" {
			// Not silently skipped: the publishers do not hold the zone.
			for _, q := range publishers {
				if q != p {
					add(q, z.Name, func(r *zoneHealthRow) {
						r.State, r.Reason = DNSZoneHealthMissing, fmt.Sprintf("not copied: its primary %s %s", p, blocked)
					})
				}
			}
			continue
		}
		if !clustered || !z.Confirmed {
			continue
		}
		for _, q := range publishers {
			if q == p {
				continue
			}
			qz, qHas := s.inventory[q][z.Name]
			hist := s.history[q.String()+"/"+z.Name]
			add(q, z.Name, func(r *zoneHealthRow) {
				if qHas && !empty(qz) {
					r.Serial, r.ExpiresIn = serialOf(qz), expiresOf(qz)
				}
				if pHas {
					r.PrimarySerial = serialOf(pz)
				}
				firstTransfer := qHas && empty(qz) && !hist.hadContents
				r.Pending = firstTransfer && s.readErr[q] == nil
				switch {
				case s.readErr[q] != nil:
					r.State, r.Reason = DNSZoneHealthUnknown, unread(q)
				case qHas && empty(qz) && hist.hadContents:
					r.State, r.Reason = DNSZoneHealthExpired, "the copy expired and holds no contents; transfers from the primary are failing"
				case s.readErr[p] != nil:
					r.State, r.Reason = DNSZoneHealthUnknown, "the primary's "+unread(p)
				case !pHas:
					r.State, r.Reason = DNSZoneHealthUnknown, "the primary does not serve this zone"
				case firstTransfer && hist.pendingSince != nil && !s.now.Before(hist.pendingSince.Add(dnsHealthFirstTransfer)):
					r.State, r.Reason = DNSZoneHealthMissing, "the first transfer has not completed in 15 minutes"
				case firstTransfer:
					r.State, r.Reason = DNSZoneHealthUnknown, "first transfer pending"
				case !qHas && !s.applied[q][z.Name]:
					r.State, r.Reason = DNSZoneHealthUnknown, "the node has not applied a configuration with this zone yet"
				case !qHas:
					r.State, r.Reason = DNSZoneHealthMissing, "the node does not serve this zone"
				default:
					r.State, r.Reason = compareSerials(qz.GetSerial(), pz.GetSerial())
				}
			})
		}
	}
	return rows
}

// compareSerials judges a copy's serial against its primary's (RFC 1982).
func compareSerials(copySerial, primary uint32) (string, string) {
	cmp, defined := SerialCompare(copySerial, primary)
	switch {
	case !defined:
		return DNSZoneHealthAhead, fmt.Sprintf("serial %d and the primary's %d are half the serial space apart; the copies are inconsistent", copySerial, primary)
	case cmp == 0:
		return DNSZoneHealthEqual, ""
	case cmp < 0:
		return DNSZoneHealthBehind, fmt.Sprintf("serial %d is behind the primary's %d", copySerial, primary)
	default:
		return DNSZoneHealthAhead, fmt.Sprintf("serial %d is ahead of the primary's %d; the copies are inconsistent", copySerial, primary)
	}
}

// write replaces the table with rows in one transaction, under the lease
// and only if the ownership view still matches fp, and schedules the next
// poll.
func (h *DNSClusterHealthService) write(ctx context.Context, token uuid.UUID, fp [32]byte, rows []zoneHealthRow, members []uuid.UUID) error {
	if rows == nil {
		rows = []zoneHealthRow{}
	}
	sample, err := json.Marshal(rows)
	if err != nil {
		return fmt.Errorf("encode DNS cluster health sample: %w", err)
	}
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin DNS cluster health write: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var held bool
	err = tx.QueryRowContext(ctx, `SELECT true FROM dns_cluster_health_poll
		WHERE claim_token = $1 AND claim_expires_at > NOW() FOR UPDATE`, token).Scan(&held)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("DNS cluster health lease lost: %w", repo.ErrJobNotRunning)
	}
	if err != nil {
		return fmt.Errorf("lock DNS cluster health poll: %w", err)
	}
	_, now, err := h.ownership(ctx, tx)
	if err != nil {
		return err
	}
	if now != fp {
		return errDNSHealthOwnershipChanged
	}
	const record = `jsonb_to_recordset($1::jsonb) AS s(node_id uuid, zone text, state text, serial bigint,
		primary_serial bigint, expires_in int, apply_generation bigint, apply_state text, reason text, pending boolean)`
	if _, err := tx.ExecContext(ctx, `DELETE FROM dns_cluster_zone_health h
		WHERE NOT EXISTS (SELECT 1 FROM `+record+` WHERE s.node_id = h.node_id AND s.zone = h.zone)`, sample); err != nil {
		return fmt.Errorf("clear DNS cluster health: %w", err)
	}
	// History survives failed samples: last_ok_* move on any complete
	// reading with contents, even when it differs from the primary.
	// first_lag_at holds while the copy stays behind or ahead and
	// first_pending_at while it waits for its first transfer.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO dns_cluster_zone_health AS h (node_id, zone, state, serial, primary_serial, expires_in,
		       last_ok_serial, last_ok_expires_in, last_ok_at, last_apply_generation, last_apply_state, reason,
		       first_lag_at, first_pending_at, checked_at)
		SELECT s.node_id, s.zone, s.state, s.serial, s.primary_serial, s.expires_in,
		       s.serial,
		       s.expires_in,
		       CASE WHEN s.serial IS NOT NULL THEN NOW() END,
		       s.apply_generation, s.apply_state, COALESCE(s.reason, ''),
		       CASE WHEN s.state IN ('behind', 'ahead') THEN NOW() END,
		       CASE WHEN s.pending THEN NOW() END, NOW()
		  FROM `+record+`
		ON CONFLICT (node_id, zone) DO UPDATE SET
		       state = EXCLUDED.state, serial = EXCLUDED.serial, primary_serial = EXCLUDED.primary_serial,
		       expires_in = EXCLUDED.expires_in,
		       last_ok_serial = COALESCE(EXCLUDED.last_ok_serial, h.last_ok_serial),
		       last_ok_expires_in = CASE WHEN EXCLUDED.serial IS NOT NULL THEN EXCLUDED.last_ok_expires_in ELSE h.last_ok_expires_in END,
		       last_ok_at = COALESCE(EXCLUDED.last_ok_at, h.last_ok_at),
		       last_apply_generation = EXCLUDED.last_apply_generation,
		       last_apply_state = EXCLUDED.last_apply_state,
		       reason = EXCLUDED.reason,
		       first_lag_at = CASE WHEN EXCLUDED.state IN ('behind', 'ahead') THEN COALESCE(h.first_lag_at, NOW()) END,
		       first_pending_at = CASE WHEN EXCLUDED.first_pending_at IS NOT NULL THEN COALESCE(h.first_pending_at, NOW())
		                              WHEN EXCLUDED.state = 'unknown' AND EXCLUDED.serial IS NULL THEN h.first_pending_at END,
		       checked_at = NOW()`, sample); err != nil {
		return fmt.Errorf("write DNS cluster health: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE dns_cluster_health_poll SET claim_token = NULL, claimant = '',
		claim_expires_at = NULL, last_poll_at = NOW(), next_poll_at = NOW() + make_interval(secs => $1), last_error = '',
		participants = $2`, h.interval.Seconds(), pq.Array(append([]uuid.UUID{}, members...))); err != nil { // never NULL: no cluster is no participants
		return fmt.Errorf("finish DNS cluster health poll: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit DNS cluster health: %w", err)
	}
	return nil
}

// DNSClusterZoneHealth is one zone copy's latest sample as the admin API
// returns it.
type DNSClusterZoneHealth struct {
	NodeID uuid.UUID `json:"node_id"`
	Zone   string    `json:"zone"`
	// Type is "master" on the zone's current primary, "slave" elsewhere.
	Type                string     `json:"type"`
	State               string     `json:"state"`
	Serial              *int64     `json:"serial"`
	PrimarySerial       *int64     `json:"primary_serial"`
	ExpiresIn           *int64     `json:"expires_in"`
	LastOKSerial        *int64     `json:"last_ok_serial"`
	LastOKExpiresIn     *int64     `json:"last_ok_expires_in"`
	LastOKAt            *time.Time `json:"last_ok_at"`
	LastApplyGeneration *int64     `json:"last_apply_generation"`
	LastApplyState      string     `json:"last_apply_state"`
	Reason              string     `json:"reason"`
	FirstLagAt          *time.Time `json:"first_lag_at"`
	CheckedAt           time.Time  `json:"checked_at"`
}

// DNSClusterApplyStatus is a node's latest cluster snapshot outcome.
type DNSClusterApplyStatus struct {
	DesiredGeneration int64                     `json:"desired_generation"`
	AppliedGeneration int64                     `json:"applied_generation"`
	AppliedAt         *time.Time                `json:"applied_at"`
	State             string                    `json:"state"`
	Reason            string                    `json:"reason"`
	ConflictCount     int64                     `json:"conflict_count"`
	FailedZones       int64                     `json:"failed_zones"`
	Conflicts         []repo.DNSClusterConflict `json:"conflicts"`
	Incompatible      bool                      `json:"incompatible"`
	Attempts          int                       `json:"attempts"`
	ProblemSince      *time.Time                `json:"problem_since"`
	LastResultAt      *time.Time                `json:"last_result_at"`
}

// DNSClusterPendingDeletion is a zone removal a node has not confirmed.
type DNSClusterPendingDeletion struct {
	Zone          string    `json:"zone"`
	PrimaryDelete string    `json:"primary_delete"`
	Attempts      int       `json:"attempts"`
	LastError     string    `json:"last_error"`
	CreatedAt     time.Time `json:"created_at"`
}

// DNSClusterPublicationStatus is a zone waiting for, or failing, its
// publication on its primary.
type DNSClusterPublicationStatus struct {
	Zone          string     `json:"zone"`
	PrimaryNodeID *uuid.UUID `json:"primary_node_id"`
	WaitReason    string     `json:"wait_reason"`
	LastError     string     `json:"last_error"`
	Attempts      int        `json:"attempts"`
}

// DNSClusterHealthReport is everything the admin health page shows.
type DNSClusterHealthReport struct {
	LastPollAt *time.Time
	NextPollAt *time.Time
	PollError  string
	// ClusterError is set when the current cluster view could not be read,
	// so interrupted transfers could not be judged.
	ClusterError string
	// Clustered is set while two or more nodes publish or are staged now.
	Clustered bool
	Zones     []DNSClusterZoneHealth
	Apply     map[uuid.UUID]DNSClusterApplyStatus
	Deletions map[uuid.UUID][]DNSClusterPendingDeletion
	// Interrupted lists, per node whose new pin was approved, the peers
	// that have not applied a configuration with that pin since; transfers
	// between them stay interrupted until they do.
	Interrupted  map[uuid.UUID][]uuid.UUID
	Publications []DNSClusterPublicationStatus
}

// Report reads the persisted health and the cluster state around it.
func (h *DNSClusterHealthService) Report(ctx context.Context) (*DNSClusterHealthReport, error) {
	rep := &DNSClusterHealthReport{Apply: map[uuid.UUID]DNSClusterApplyStatus{},
		Deletions: map[uuid.UUID][]DNSClusterPendingDeletion{}, Interrupted: map[uuid.UUID][]uuid.UUID{},
		Zones: []DNSClusterZoneHealth{}, Publications: []DNSClusterPublicationStatus{}}
	q := dbQuerier(h.db)
	err := eachRow(ctx, q, "health poll", `SELECT last_poll_at, NULLIF(next_poll_at, '-infinity'), last_error
		FROM dns_cluster_health_poll`, nil, func(r viewRows) error {
		return r.Scan(&rep.LastPollAt, &rep.NextPollAt, &rep.PollError)
	})
	if err != nil {
		return nil, err
	}
	err = eachRow(ctx, q, "zone health", `
		SELECT h.node_id, h.zone, h.state, h.serial, h.primary_serial, h.expires_in, h.last_ok_serial,
		       h.last_ok_expires_in, h.last_ok_at, h.last_apply_generation, COALESCE(h.last_apply_state, ''),
		       h.reason, h.first_lag_at, h.checked_at,
		       EXISTS (SELECT 1 FROM dns_zones z JOIN domains d ON d.id = z.domain_id
		               JOIN accounts a ON a.id = d.account_id
		               WHERE d.status <> 'deleted' AND lower(d.name) = lower(h.zone) AND a.node_id = h.node_id)
		  FROM dns_cluster_zone_health h ORDER BY h.node_id, h.zone`, nil, func(r viewRows) error {
		var (
			z       DNSClusterZoneHealth
			primary bool
		)
		if err := r.Scan(&z.NodeID, &z.Zone, &z.State, &z.Serial, &z.PrimarySerial, &z.ExpiresIn, &z.LastOKSerial,
			&z.LastOKExpiresIn, &z.LastOKAt, &z.LastApplyGeneration, &z.LastApplyState, &z.Reason, &z.FirstLagAt,
			&z.CheckedAt, &primary); err != nil {
			return err
		}
		z.Type = "slave"
		if primary {
			z.Type = "master"
		}
		rep.Zones = append(rep.Zones, z)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = eachRow(ctx, q, "node state", `
		SELECT node_id, desired_generation, applied_generation, applied_at, last_state, last_reason,
		       conflict_count, failed_zones, conflicts, incompatible, attempts, problem_since, last_result_at
		  FROM dns_cluster_node_state`, nil, func(r viewRows) error {
		var (
			id        uuid.UUID
			a         DNSClusterApplyStatus
			conflicts []byte
		)
		if err := r.Scan(&id, &a.DesiredGeneration, &a.AppliedGeneration, &a.AppliedAt, &a.State, &a.Reason,
			&a.ConflictCount, &a.FailedZones, &conflicts, &a.Incompatible, &a.Attempts, &a.ProblemSince, &a.LastResultAt); err != nil {
			return err
		}
		if err := json.Unmarshal(conflicts, &a.Conflicts); err != nil {
			return fmt.Errorf("decode conflicts of node %s: %w", id, err)
		}
		rep.Apply[id] = a
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = eachRow(ctx, q, "pending deletions", `
		SELECT node_id, zone, primary_delete, attempts, last_error, created_at
		  FROM dns_cluster_tombstones WHERE acked_at IS NULL ORDER BY node_id, created_at, zone`, nil,
		func(r viewRows) error {
			var (
				id uuid.UUID
				d  DNSClusterPendingDeletion
			)
			if err := r.Scan(&id, &d.Zone, &d.PrimaryDelete, &d.Attempts, &d.LastError, &d.CreatedAt); err != nil {
				return err
			}
			rep.Deletions[id] = append(rep.Deletions[id], d)
			return nil
		})
	if err != nil {
		return nil, err
	}
	err = eachRow(ctx, q, "publications", `
		SELECT lower(d.name), a.node_id, z.publication_wait_reason, z.publication_last_error, z.publication_attempts
		  FROM dns_zones z JOIN domains d ON d.id = z.domain_id JOIN accounts a ON a.id = d.account_id
		 WHERE d.status <> 'deleted' AND (z.publication_wait_reason <> '' OR z.publication_last_error <> '')
		 ORDER BY lower(d.name)`, nil, func(r viewRows) error {
		var p DNSClusterPublicationStatus
		if err := r.Scan(&p.Zone, &p.PrimaryNodeID, &p.WaitReason, &p.LastError, &p.Attempts); err != nil {
			return err
		}
		rep.Publications = append(rep.Publications, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := h.interruptedTransfers(ctx, rep); err != nil {
		rep.ClusterError = err.Error()
	}
	return rep, nil
}

// interruptedTransfers finds, for every participant whose new pin an
// operator approved, the peers whose snapshot names it and that have not
// applied a snapshot containing the approved pin since the approval. It
// also records whether the fleet is clustered now, from the same view.
func (h *DNSClusterHealthService) interruptedTransfers(ctx context.Context, rep *DNSClusterHealthReport) error {
	tx, err := h.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin DNS cluster view: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	v, _, err := h.ownership(ctx, tx)
	if err != nil {
		return err
	}
	ids := participants(v)
	approved := map[uuid.UUID]time.Time{}
	rep.Clustered = v.clustered()
	// Only an operator's approval replaces a pin peers already trusted;
	// first trust at enrollment interrupts nothing.
	err = eachRow(ctx, dbQuerier(tx), "pin approvals", `SELECT node_id, pin_approved_at FROM node_dns_identity
		WHERE node_id = ANY($1) AND pin_approved_at IS NOT NULL AND pin_approved_by IS NOT NULL`, []any{pq.Array(ids)}, func(r viewRows) error {
		var (
			id uuid.UUID
			at time.Time
		)
		if err := r.Scan(&id, &at); err != nil {
			return err
		}
		approved[id] = at
		return nil
	})
	if err != nil {
		return err
	}
	for _, peer := range ids {
		req, _, err := buildNodeSnapshot(v, peer, false)
		if err != nil {
			return err
		}
		st, err := h.state.GetTx(ctx, tx, peer, false)
		if err != nil {
			return err
		}
		applied, err := appliedRequest(st)
		if err != nil {
			return err
		}
		for _, p := range req.GetPeers() {
			id, err := uuid.Parse(p.GetNodeId())
			if err != nil {
				continue
			}
			at, ok := approved[id]
			if !ok || id == peer {
				continue
			}
			// Completion time alone cannot prove convergence: an old
			// request can finish after the operator approves a new pin.
			hasPin := slices.ContainsFunc(applied.GetPeers(), func(actual *agentv1.DNSClusterPeer) bool {
				return actual.GetNodeId() == p.GetNodeId() && slices.ContainsFunc(actual.GetPins(), func(pin []byte) bool {
					return bytes.Equal(pin, v.Nodes[id].Pin)
				})
			})
			if st == nil || st.AppliedAt == nil || !st.AppliedAt.After(at) || !hasPin {
				rep.Interrupted[id] = append(rep.Interrupted[id], peer)
			}
		}
	}
	return tx.Commit()
}
