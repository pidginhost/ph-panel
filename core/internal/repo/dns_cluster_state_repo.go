package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// ErrDNSClusterLeaseLost means the worker no longer holds the node's
// lease: it expired or another worker claimed the node. The worker must
// stop and write nothing more.
var ErrDNSClusterLeaseLost = fmt.Errorf("DNS cluster node lease lost: %w", ErrJobNotRunning)

// DNS cluster node apply states as stored in last_state.
const (
	DNSClusterStateIdle       = "idle"
	DNSClusterStateSending    = "sending"     // persisted, outcome unknown
	DNSClusterStateInProgress = "in_progress" // agent still applying, or the call timed out
	DNSClusterStateApplied    = "applied"
	DNSClusterStateConflicts  = "conflicts"
	DNSClusterStateFailed     = "failed"
	DNSClusterStateBlocked    = "blocked"
	DNSClusterStateRejected   = "rejected" // the agent refused these bytes; only new content or another agent version retries
	DNSClusterStateWaiting    = "waiting"  // nothing could be sent yet
	DNSClusterStateStale      = "stale"    // the agent holds a newer generation
)

// DNSClusterConflict is one zone the agent could not take over.
type DNSClusterConflict struct {
	Zone   string `json:"zone"`
	Reason string `json:"reason"`
}

// DNSClusterNodeState is a node's reconciliation row. DesiredRequest is
// the opened, marshalled request for DesiredGeneration.
type DNSClusterNodeState struct {
	NodeID            uuid.UUID
	DesiredGeneration int64
	DesiredDigest     []byte
	DesiredRequest    []byte
	DesiredPrimary    bool
	AppliedGeneration int64
	AppliedDigest     []byte
	// AppliedRequest is the opened request of AppliedGeneration: the access
	// the agent holds, which a snapshot may only add to when the node
	// meets its prerequisites.
	AppliedRequest []byte
	// AppliedAt is when AppliedGeneration was first reported applied.
	AppliedAt           *time.Time
	LastState           string
	LastReason          string
	AppliedZones        int64
	ConflictCount       int64
	FailedZones         int64
	Conflicts           []DNSClusterConflict
	LastResultAt        *time.Time
	DirtyRevision       int64
	ReconciledRevision  int64
	NextAttemptAt       time.Time
	Attempts            int
	Incompatible        bool
	IncompatibleVersion string
}

// Dirty reports whether a snapshot must be built for the node.
func (s *DNSClusterNodeState) Dirty() bool { return s.DirtyRevision > s.ReconciledRevision }

// DNSClusterClaim is a worker's hold on one node's row. Every write
// passes Token and fails with ErrDNSClusterLeaseLost once it is stale.
type DNSClusterClaim struct {
	Token uuid.UUID
	State DNSClusterNodeState
}

// msInterval renders d for Postgres's interval parser at millisecond
// precision, independent of IntervalStyle.
func msInterval(d time.Duration) string {
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

// DNSClusterStateRepo stores per-node DNS cluster reconciliation state.
// Desired requests carry transfer secrets and are sealed with the keyring.
type DNSClusterStateRepo struct {
	db      *sql.DB
	keyring *crypto.Keyring
}

func NewDNSClusterStateRepo(db *sql.DB, keyring *crypto.Keyring) *DNSClusterStateRepo {
	return &DNSClusterStateRepo{db: db, keyring: keyring}
}

// MarkDNSClusterNodeDirty records in q's transaction that nodeID needs a
// new snapshot. It has the ReconcileTrigger signature.
func MarkDNSClusterNodeDirty(ctx context.Context, q DBTX, nodeID uuid.UUID) error {
	if _, err := q.ExecContext(ctx, `INSERT INTO dns_cluster_dirty_marks (node_id) VALUES ($1)`, nodeID); err != nil {
		return fmt.Errorf("mark DNS cluster node %s dirty: %w", nodeID, err)
	}
	return nil
}

// MarkDNSClusterPinChanged is the identity repo's ReconcileTrigger: a
// node's approved pin is in every peer's snapshot, so every node is
// marked in the pin change's transaction.
func MarkDNSClusterPinChanged(ctx context.Context, q DBTX, _ uuid.UUID) error {
	return MarkDNSClusterAllDirty(ctx, q)
}

// MarkDNSClusterAllDirty records in q's transaction that every node needs
// a new snapshot.
func MarkDNSClusterAllDirty(ctx context.Context, q DBTX) error {
	if _, err := q.ExecContext(ctx, `INSERT INTO dns_cluster_dirty_marks (node_id) VALUES (NULL)`); err != nil {
		return fmt.Errorf("mark every DNS cluster node dirty: %w", err)
	}
	return nil
}

// FoldMarks moves the dirty marks into the node rows: each marked node's
// dirty revision goes up by one and its next attempt is due two seconds
// after its oldest mark, unless an earlier attempt is already due, so a
// burst of marks yields one build. Marks for deleted nodes are dropped.
func (r *DNSClusterStateRepo) FoldMarks(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `
		WITH taken AS (DELETE FROM dns_cluster_dirty_marks RETURNING node_id, created_at),
		due AS (
		    SELECT n.id, min(t.created_at) + interval '2 seconds' AS at
		      FROM nodes n JOIN taken t ON t.node_id IS NULL OR t.node_id = n.id
		     GROUP BY n.id)
		INSERT INTO dns_cluster_node_state AS s (node_id, dirty_revision, next_attempt_at)
		SELECT id, 1, at FROM due ORDER BY id
		ON CONFLICT (node_id) DO UPDATE SET
		    dirty_revision = s.dirty_revision + 1,
		    next_attempt_at = CASE WHEN s.dirty_revision > s.reconciled_revision
		                           THEN LEAST(s.next_attempt_at, EXCLUDED.next_attempt_at)
		                           ELSE EXCLUDED.next_attempt_at END,
		    updated_at = NOW()`)
	if err != nil {
		return fmt.Errorf("fold DNS cluster dirty marks: %w", err)
	}
	return nil
}

// ReviveIncompatible makes due every incompatible or rejected node whose
// latest heartbeat advertises the cluster capability from an agent
// version other than the one that parked it. RecordHeartbeat also revives
// a node whose agent restarted with the capability.
func (r *DNSClusterStateRepo) ReviveIncompatible(ctx context.Context) error {
	if _, err := r.db.ExecContext(ctx, reviveDNSClusterNodes+`
		   AND h.agent_version IS DISTINCT FROM s.incompatible_version`+reviveDNSClusterMark,
		models.DNSClusterCapability); err != nil {
		return fmt.Errorf("revive incompatible DNS cluster nodes: %w", err)
	}
	return nil
}

// reviveDNSClusterNodes, completed by the caller's conditions and
// reviveDNSClusterMark, makes due the incompatible or rejected nodes whose
// latest heartbeat advertises the cluster capability ($1). An
// incompatible node loses its mark; a rejected one waits to send its
// stored generation again. A revived incompatible node may be a zone
// primary the publishers left out, so every node is then marked for a new
// snapshot in the same statement (old is the row before the update).
const (
	reviveDNSClusterNodes = `
		WITH revived AS (
		UPDATE dns_cluster_node_state s
		   SET incompatible = false, incompatible_version = '', dirty_revision = s.dirty_revision + 1,
		       last_state = CASE WHEN s.incompatible THEN s.last_state ELSE 'waiting' END,
		       last_reason = CASE WHEN s.incompatible THEN s.last_reason
		                          ELSE 'agent changed or restarted since it rejected the snapshot; sending it again' END,
		       next_attempt_at = NOW(), attempts = 0, updated_at = NOW()
		  FROM node_health h, dns_cluster_node_state old
		 WHERE (s.incompatible OR s.last_state = 'rejected') AND h.node_id = s.node_id AND old.node_id = s.node_id
		   AND $1 = ANY(h.capabilities)`
	reviveDNSClusterMark = `
		RETURNING old.incompatible)
		INSERT INTO dns_cluster_dirty_marks (node_id) SELECT NULL WHERE EXISTS (SELECT 1 FROM revived WHERE incompatible)`
)

// dnsClusterWork is a row with something to do: a snapshot to build or a
// desired generation the agent has not settled.
const dnsClusterWork = `NOT s.incompatible AND (s.dirty_revision > s.reconciled_revision
	OR (s.desired_generation > 0 AND s.last_state NOT IN ('applied', 'rejected', 'idle')))`

const dnsClusterStateColumns = `s.node_id, s.desired_generation, s.desired_digest, s.desired_request_enc,
	s.desired_primary, s.applied_generation, s.applied_digest, s.applied_request_enc, s.applied_at,
	s.last_state, s.last_reason,
	s.applied_zones, s.conflict_count, s.failed_zones, s.conflicts, s.last_result_at,
	s.dirty_revision, s.reconciled_revision, s.next_attempt_at, s.attempts, s.incompatible,
	s.incompatible_version`

// ClaimDue claims up to limit nodes that have work and are due, skipping
// rows another worker holds inside its lease.
func (r *DNSClusterStateRepo) ClaimDue(ctx context.Context, lease time.Duration, limit int) ([]DNSClusterClaim, error) {
	return r.claim(ctx, lease, claimDueQuery, limit)
}

// Claim claims one node whether or not it is due, creating its row. It
// returns nil when another worker holds the node.
func (r *DNSClusterStateRepo) Claim(ctx context.Context, nodeID uuid.UUID, lease time.Duration) (*DNSClusterClaim, error) {
	if _, err := r.db.ExecContext(ctx,
		`INSERT INTO dns_cluster_node_state (node_id) VALUES ($1) ON CONFLICT (node_id) DO NOTHING`, nodeID); err != nil {
		return nil, fmt.Errorf("create DNS cluster state for node %s: %w", nodeID, err)
	}
	claims, err := r.claim(ctx, lease, claimOneQuery, nodeID)
	if err != nil || len(claims) == 0 {
		return nil, err
	}
	return &claims[0], nil
}

// Claim statements: $1 token, $2 the pick argument, $3 the lease.
const (
	claimSet = `UPDATE dns_cluster_node_state s
		SET claim_token = $1, claim_expires_at = NOW() + $3::interval, updated_at = NOW()
		WHERE s.node_id IN (`
	claimDueQuery = claimSet + `SELECT node_id FROM dns_cluster_node_state s
		WHERE ` + dnsClusterWork + ` AND s.next_attempt_at <= NOW()
		  AND (s.claim_expires_at IS NULL OR s.claim_expires_at <= NOW())
		ORDER BY s.next_attempt_at LIMIT $2 FOR UPDATE SKIP LOCKED)
		RETURNING ` + dnsClusterStateColumns
	claimOneQuery = claimSet + `SELECT node_id FROM dns_cluster_node_state s
		WHERE s.node_id = $2 AND (s.claim_expires_at IS NULL OR s.claim_expires_at <= NOW())
		FOR UPDATE SKIP LOCKED)
		RETURNING ` + dnsClusterStateColumns
)

func (r *DNSClusterStateRepo) claim(ctx context.Context, lease time.Duration, query string, arg any) ([]DNSClusterClaim, error) {
	token := uuid.New()
	rows, err := r.db.QueryContext(ctx, query, token, arg, msInterval(lease))
	if err != nil {
		return nil, fmt.Errorf("claim DNS cluster nodes: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var claims []DNSClusterClaim
	for rows.Next() {
		st, err := r.scanState(rows)
		if err != nil {
			return nil, fmt.Errorf("claim DNS cluster nodes: %w", err)
		}
		claims = append(claims, DNSClusterClaim{Token: token, State: *st})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim DNS cluster nodes: %w", err)
	}
	return claims, nil
}

func (r *DNSClusterStateRepo) scanState(row interface{ Scan(...any) error }) (*DNSClusterNodeState, error) {
	var (
		st        DNSClusterNodeState
		sealed    []byte
		applied   []byte
		appliedAt sql.NullTime
		conflicts []byte
		resultAt  sql.NullTime
	)
	if err := row.Scan(&st.NodeID, &st.DesiredGeneration, &st.DesiredDigest, &sealed, &st.DesiredPrimary,
		&st.AppliedGeneration, &st.AppliedDigest, &applied, &appliedAt, &st.LastState, &st.LastReason, &st.AppliedZones,
		&st.ConflictCount, &st.FailedZones, &conflicts, &resultAt, &st.DirtyRevision, &st.ReconciledRevision,
		&st.NextAttemptAt, &st.Attempts, &st.Incompatible, &st.IncompatibleVersion); err != nil {
		return nil, err
	}
	if resultAt.Valid {
		st.LastResultAt = &resultAt.Time
	}
	if appliedAt.Valid {
		st.AppliedAt = &appliedAt.Time
	}
	if err := json.Unmarshal(conflicts, &st.Conflicts); err != nil {
		return nil, fmt.Errorf("decode conflicts of node %s: %w", st.NodeID, err)
	}
	for _, f := range []struct {
		sealed []byte
		to     *[]byte
	}{{sealed, &st.DesiredRequest}, {applied, &st.AppliedRequest}} {
		if f.sealed == nil {
			continue
		}
		req, err := r.keyring.Decrypt(f.sealed)
		if err != nil {
			return nil, fmt.Errorf("open DNS cluster request of node %s: %w", st.NodeID, err)
		}
		*f.to = req
	}
	return &st, nil
}

// Get returns the node's state, or nil when it has none.
func (r *DNSClusterStateRepo) Get(ctx context.Context, nodeID uuid.UUID) (*DNSClusterNodeState, error) {
	return r.GetTx(ctx, r.db, nodeID, false)
}

// GetTx is Get through q; with share set the row is held FOR SHARE until
// q commits, so recorded outcomes wait for the caller.
func (r *DNSClusterStateRepo) GetTx(ctx context.Context, q DBTX, nodeID uuid.UUID, share bool) (*DNSClusterNodeState, error) {
	query := `SELECT ` + dnsClusterStateColumns + ` FROM dns_cluster_node_state s WHERE s.node_id = $1`
	if share {
		query += ` FOR SHARE`
	}
	st, err := r.scanState(q.QueryRowContext(ctx, query, nodeID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get DNS cluster state of node %s: %w", nodeID, err)
	}
	return st, nil
}

// fencedUpdate and fence bracket every write under a claim: $1 is the
// node, $2 the claim token.
const (
	fencedUpdate = `UPDATE dns_cluster_node_state SET updated_at = NOW(), `
	fence        = ` WHERE node_id = $1 AND claim_token = $2 AND claim_expires_at > NOW()`
)

// fenced runs a fencedUpdate ... fence statement and reports a lost lease.
func (r *DNSClusterStateRepo) fenced(ctx context.Context, c *DNSClusterClaim, query string, args ...any) error {
	return r.fencedTx(ctx, r.db, c, query, args...)
}

func (r *DNSClusterStateRepo) fencedTx(ctx context.Context, q DBTX, c *DNSClusterClaim, query string, args ...any) error {
	res, err := q.ExecContext(ctx, query, append([]any{c.State.NodeID, c.Token}, args...)...)
	if err != nil {
		return fmt.Errorf("update DNS cluster state of node %s: %w", c.State.NodeID, err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(ErrDNSClusterLeaseLost, err)
	}
	return nil
}

// RefreshLease extends the claim, or returns ErrDNSClusterLeaseLost.
func (r *DNSClusterStateRepo) RefreshLease(ctx context.Context, c *DNSClusterClaim, lease time.Duration) error {
	return r.fenced(ctx, c, fencedUpdate+`claim_expires_at = NOW() + $3::interval`+fence, msInterval(lease))
}

// StartSending fences dispatch and makes even a retry recoverable if the
// worker stops before recording its answer. Keep the saved bytes unchanged.
func (r *DNSClusterStateRepo) StartSending(ctx context.Context, c *DNSClusterClaim, lease time.Duration) error {
	if err := r.fenced(ctx, c, fencedUpdate+`last_state = 'sending', claim_expires_at = NOW() + $3::interval`+fence,
		msInterval(lease)); err != nil {
		return err
	}
	c.State.LastState = DNSClusterStateSending
	return nil
}

// Release gives the node up so the next pass can claim it at once.
func (r *DNSClusterStateRepo) Release(ctx context.Context, c *DNSClusterClaim) error {
	_, err := r.db.ExecContext(ctx, `UPDATE dns_cluster_node_state SET claim_token = NULL, claim_expires_at = NULL
		WHERE node_id = $1 AND claim_token = $2`, c.State.NodeID, c.Token)
	if err != nil {
		return fmt.Errorf("release DNS cluster node %s: %w", c.State.NodeID, err)
	}
	return nil
}

// SaveDesired persists a new desired generation with its sealed request
// before anything is sent, and clears the dirty revision the claim
// captured. The state becomes sending.
func (r *DNSClusterStateRepo) SaveDesired(ctx context.Context, c *DNSClusterClaim, generation int64, digest, request []byte, primary bool) error {
	return r.SaveDesiredTx(ctx, r.db, c, generation, digest, request, primary)
}

// SaveDesiredTx is SaveDesired through q. Callers using a transaction
// must discard the updated claim if the transaction does not commit.
func (r *DNSClusterStateRepo) SaveDesiredTx(ctx context.Context, q DBTX, c *DNSClusterClaim, generation int64, digest, request []byte, primary bool) error {
	sealed, err := r.keyring.Encrypt(request)
	if err != nil {
		return fmt.Errorf("seal DNS cluster request of node %s: %w", c.State.NodeID, err)
	}
	if err := r.fencedTx(ctx, q, c, fencedUpdate+`desired_generation = $3, desired_digest = $4, desired_request_enc = $5,
		desired_primary = $6, last_state = 'sending', last_reason = '', conflicts = '[]',
		applied_zones = 0, conflict_count = 0, failed_zones = 0,
		reconciled_revision = GREATEST(reconciled_revision, $7)`+fence,
		generation, digest, sealed, primary, c.State.DirtyRevision); err != nil {
		return err
	}
	c.State.DesiredGeneration, c.State.DesiredDigest, c.State.DesiredRequest = generation, digest, request
	c.State.DesiredPrimary, c.State.LastState, c.State.ReconciledRevision = primary, DNSClusterStateSending, c.State.DirtyRevision
	c.State.LastReason, c.State.AppliedZones, c.State.ConflictCount, c.State.FailedZones, c.State.Conflicts = "", 0, 0, 0, nil
	return nil
}

// ClearDirty clears the dirty revision the claim captured: a snapshot was
// built from a view read after it and needs nothing new persisted.
func (r *DNSClusterStateRepo) ClearDirty(ctx context.Context, c *DNSClusterClaim) error {
	if err := r.fenced(ctx, c, fencedUpdate+`reconciled_revision = GREATEST(reconciled_revision, $3)`+fence, c.State.DirtyRevision); err != nil {
		return err
	}
	c.State.ReconciledRevision = max(c.State.ReconciledRevision, c.State.DirtyRevision)
	return nil
}

// SettleApplied clears the captured dirty revision of a node whose
// rebuilt snapshot is the one it applied, and drops the reason and retry
// run of any wait recorded while the snapshot differed, unless its
// applied result still reports conflicts or failed zones.
func (r *DNSClusterStateRepo) SettleApplied(ctx context.Context, c *DNSClusterClaim) error {
	if c.State.ConflictCount != 0 || c.State.FailedZones != 0 {
		return r.ClearDirty(ctx, c)
	}
	if err := r.fenced(ctx, c, fencedUpdate+`reconciled_revision = GREATEST(reconciled_revision, $3),
		last_reason = '', attempts = 0`+fence, c.State.DirtyRevision); err != nil {
		return err
	}
	c.State.ReconciledRevision = max(c.State.ReconciledRevision, c.State.DirtyRevision)
	c.State.LastReason, c.State.Attempts = "", 0
	return nil
}

// SettleIdle clears the captured dirty revision of a node that takes no
// part in the cluster and drops any retry state, so a wait recorded while
// it was a candidate does not linger as a problem.
func (r *DNSClusterStateRepo) SettleIdle(ctx context.Context, c *DNSClusterClaim) error {
	if err := r.fenced(ctx, c, fencedUpdate+`reconciled_revision = GREATEST(reconciled_revision, $3),
		last_state = 'idle', last_reason = '', attempts = 0`+fence, c.State.DirtyRevision); err != nil {
		return err
	}
	c.State.ReconciledRevision = max(c.State.ReconciledRevision, c.State.DirtyRevision)
	c.State.LastState, c.State.LastReason, c.State.Attempts = DNSClusterStateIdle, "", 0
	return nil
}

// DNSClusterOutcome is what one attempt learned. Retry zero makes the
// row due at once with attempts reset; otherwise attempts goes up by one,
// unless Uncounted, and the next attempt waits Retry.
type DNSClusterOutcome struct {
	State  string
	Reason string
	// Applied records the desired generation as the applied one.
	Applied bool
	// Counts, set when the agent reported a result, replaces the zone
	// counts and the conflict list and stamps last_result_at.
	Counts    *[3]int64
	Conflicts []DNSClusterConflict
	Retry     time.Duration
	// Uncounted keeps attempts as they are: the try did not fail.
	Uncounted bool
	// Incompatible marks the node incompatible: it is tried again only
	// after a heartbeat from an agent version other than
	// IncompatibleVersion, the raw reported version (possibly empty). A
	// rejection stores the version that rejected the same way.
	Incompatible        bool
	IncompatibleVersion string
}

// Record stores an attempt's outcome under the claim. Marking a primary
// incompatible also wakes its publishers in the same transaction.
func (r *DNSClusterStateRepo) Record(ctx context.Context, c *DNSClusterClaim, o DNSClusterOutcome) error {
	conflicts := c.State.Conflicts
	counts := [3]int64{c.State.AppliedZones, c.State.ConflictCount, c.State.FailedZones}
	if o.Counts != nil {
		counts, conflicts = *o.Counts, o.Conflicts
	}
	if conflicts == nil {
		conflicts = []DNSClusterConflict{}
	}
	encoded, err := json.Marshal(conflicts)
	if err != nil {
		return fmt.Errorf("encode conflicts of node %s: %w", c.State.NodeID, err)
	}
	attempts, wait := 0, time.Duration(0)
	switch {
	case o.Retry > 0 && o.Uncounted:
		attempts, wait = c.State.Attempts, o.Retry
	case o.Retry > 0:
		attempts, wait = c.State.Attempts+1, o.Retry
	}
	err = inTx(ctx, r.db, func(tx DBTX) error {
		err := r.fencedTx(ctx, tx, c, fencedUpdate+`last_state = $3, last_reason = $4,
			applied_generation = CASE WHEN $5 THEN desired_generation ELSE applied_generation END,
			applied_digest = CASE WHEN $5 THEN desired_digest ELSE applied_digest END,
			applied_request_enc = CASE WHEN $5 THEN desired_request_enc ELSE applied_request_enc END,
			applied_at = CASE WHEN $5 AND (applied_at IS NULL OR applied_generation <> desired_generation)
			                  THEN NOW() ELSE applied_at END,
			applied_zones = $6, conflict_count = $7, failed_zones = $8, conflicts = $9,
			last_result_at = CASE WHEN $14 THEN NOW() ELSE last_result_at END,
			attempts = $10, next_attempt_at = NOW() + $11::interval,
			incompatible = $12, incompatible_version = $13`+fence,
			o.State, o.Reason, o.Applied, counts[0], counts[1], counts[2], encoded,
			attempts, msInterval(wait), o.Incompatible, o.IncompatibleVersion, o.Counts != nil)
		if err != nil {
			return err
		}
		if o.Incompatible && !c.State.Incompatible {
			return MarkDNSClusterAllDirty(ctx, tx)
		}
		return nil
	})
	if err != nil {
		return err
	}
	c.State.Incompatible, c.State.IncompatibleVersion = o.Incompatible, o.IncompatibleVersion
	c.State.LastState, c.State.LastReason, c.State.Attempts = o.State, o.Reason, attempts
	if o.Applied {
		if c.State.AppliedAt == nil || c.State.AppliedGeneration != c.State.DesiredGeneration {
			now := time.Now()
			c.State.AppliedAt = &now
		}
		c.State.AppliedGeneration, c.State.AppliedDigest = c.State.DesiredGeneration, c.State.DesiredDigest
		c.State.AppliedRequest = c.State.DesiredRequest
	}
	c.State.AppliedZones, c.State.ConflictCount, c.State.FailedZones, c.State.Conflicts = counts[0], counts[1], counts[2], conflicts
	if o.Counts != nil {
		now := time.Now()
		c.State.LastResultAt = &now
	}
	return nil
}

// DNSPublication is a zone whose latest revision is not yet confirmed on
// its primary, claimed for one publication attempt.
type DNSPublication struct {
	ZoneID    uuid.UUID
	Domain    models.Domain
	PrimaryID uuid.UUID
	IPv4      string
	IPv6      string
	Revision  int64
	Attempts  int
}

// dnsZoneVerified is true when the zone's current revision is confirmed on
// its current owner.
const dnsZoneVerified = `COALESCE(z.primary_confirmed_revision = z.serial AND z.primary_confirmed_node_id = a.node_id, false)`

// ClaimDuePublications claims up to limit due zones whose current
// revision is unconfirmed on a DNS-enabled primary, by moving their next
// attempt ahead by the lease so another worker skips them. Due zones with
// nothing to publish (verified, or without a DNS-enabled primary) are
// parked at 'infinity'. Each zone, its domain and its account are locked
// while it is judged, so an owner change either waits for this
// transaction or is seen by it; a zone whose owner is being changed is
// skipped.
func (r *DNSClusterStateRepo) ClaimDuePublications(ctx context.Context, lease time.Duration, limit int) ([]DNSPublication, error) {
	var out []DNSPublication
	err := inTx(ctx, r.db, func(tx DBTX) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT z.id, d.id, d.account_id, d.name, a.node_id, COALESCE(n.dns_enabled, false),
			       COALESCE(n.ip_address, ''), COALESCE(n.ipv6_address, ''), z.serial, z.publication_attempts,
			       `+dnsZoneVerified+`
			  FROM dns_zones z
			  JOIN domains d ON d.id = z.domain_id
			  JOIN accounts a ON a.id = d.account_id
			  LEFT JOIN nodes n ON n.id = a.node_id
			 WHERE d.status <> 'deleted' AND z.publication_next_attempt_at <= NOW()
			 ORDER BY z.publication_next_attempt_at
			 LIMIT $1
			 FOR UPDATE OF z SKIP LOCKED FOR SHARE OF d, a SKIP LOCKED`, limit)
		if err != nil {
			return err
		}
		var claim, dark, verified []uuid.UUID
		for rows.Next() {
			var (
				p                 DNSPublication
				node              uuid.NullUUID
				dnsOn, isVerified bool
			)
			if err := rows.Scan(&p.ZoneID, &p.Domain.ID, &p.Domain.AccountID, &p.Domain.Name, &node, &dnsOn,
				&p.IPv4, &p.IPv6, &p.Revision, &p.Attempts, &isVerified); err != nil {
				_ = rows.Close()
				return err
			}
			switch {
			case !node.Valid || !dnsOn:
				dark = append(dark, p.ZoneID)
			case isVerified:
				verified = append(verified, p.ZoneID)
			default:
				p.PrimaryID = node.UUID
				claim = append(claim, p.ZoneID)
				out = append(out, p)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		const park = `UPDATE dns_zones SET publication_next_attempt_at = 'infinity', publication_wait_reason = $2,
			publication_waits_primary = false
			WHERE id = ANY($1)`
		for _, u := range []struct {
			ids   []uuid.UUID
			query string
			arg   string
		}{
			{claim, `UPDATE dns_zones SET publication_next_attempt_at = NOW() + $2::interval, publication_wait_reason = '',
				publication_waits_primary = false, publication_primary_down = false
				WHERE id = ANY($1)`, msInterval(lease)},
			{verified, park, ""},
			{dark, park, "the account's node does not serve DNS"},
		} {
			if len(u.ids) == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, u.query, pq.Array(u.ids), u.arg); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("claim DNS publications: %w", err)
	}
	return out, nil
}

// ParkForPrimary parks every unverified, unparked zone of primary with
// reason: none can publish until the primary applies its cluster role for
// the current publishers. readiness was judged on appliedGeneration; the
// node's state row is held FOR SHARE while parking, and if the primary
// applied anything since, nothing is parked (parked false), so an apply
// either happened before and is seen here or wakes these zones after.
func (r *DNSClusterStateRepo) ParkForPrimary(ctx context.Context, primary uuid.UUID, appliedGeneration int64, reason string) (parked bool, err error) {
	err = inTx(ctx, r.db, func(tx DBTX) error {
		var current int64
		err := tx.QueryRowContext(ctx, `SELECT applied_generation FROM dns_cluster_node_state
			WHERE node_id = $1 FOR SHARE`, primary).Scan(&current)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if current != appliedGeneration {
			return nil
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT z.id FROM dns_zones z
			  JOIN domains d ON d.id = z.domain_id
			  JOIN accounts a ON a.id = d.account_id
			 WHERE a.node_id = $1 AND z.publication_next_attempt_at <> 'infinity' AND NOT `+dnsZoneVerified+`
			 FOR UPDATE OF z SKIP LOCKED FOR SHARE OF d, a SKIP LOCKED`, primary)
		if err != nil {
			return err
		}
		var ids []uuid.UUID
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE dns_zones SET publication_next_attempt_at = 'infinity',
			publication_wait_reason = $2, publication_waits_primary = true WHERE id = ANY($1)`, pq.Array(ids), reason)
		parked = err == nil
		return err
	})
	if err != nil {
		return false, fmt.Errorf("park DNS publications of node %s: %w", primary, err)
	}
	return parked, nil
}

// Wake statements: $1 is the ids of that kind; the fleet one wakes every
// zone waiting for its primary through a partial index. Each joins
// from the named owners to their zones through indexes and locks only zone
// rows, after reading owners unlocked.
const (
	wakeDomainsQuery = `UPDATE dns_zones SET publication_next_attempt_at = NOW()
		WHERE domain_id = ANY($1) AND publication_next_attempt_at > NOW()`
	wakeAccountsQuery = `UPDATE dns_zones z SET publication_next_attempt_at = NOW()
		  FROM domains d WHERE d.account_id = ANY($1) AND z.domain_id = d.id AND z.publication_next_attempt_at > NOW()`
	wakeNodesQuery = `UPDATE dns_zones z SET publication_next_attempt_at = NOW()
		  FROM accounts a JOIN domains d ON d.account_id = a.id
		 WHERE a.node_id = ANY($1) AND z.domain_id = d.id AND z.publication_next_attempt_at > NOW()`
	wakePrimariesQuery = `UPDATE dns_zones z SET publication_next_attempt_at = NOW()
		  FROM accounts a JOIN domains d ON d.account_id = a.id
		 WHERE a.node_id = ANY($1) AND z.domain_id = d.id
		   AND (z.publication_waits_primary OR z.publication_primary_down)
		   AND z.publication_next_attempt_at > NOW()`
	wakeWaitingQuery = `UPDATE dns_zones SET publication_next_attempt_at = NOW()
		WHERE publication_waits_primary AND publication_next_attempt_at > NOW()`
)

// FoldPublicationWakes consumes the wake inbox and makes the named zones
// due: an owner change wakes every zone of that owner, a primary apply or
// return only that primary's zones waiting for it or backing off because
// it did not answer, a fleet change every zone waiting for its primary.
// A wake changes no attempt count.
func (r *DNSClusterStateRepo) FoldPublicationWakes(ctx context.Context) error {
	var pending bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM dns_zone_publication_wakes)`).Scan(&pending); err != nil {
		return fmt.Errorf("read DNS publication wakes: %w", err)
	}
	if !pending {
		return nil
	}
	err := inTx(ctx, r.db, func(tx DBTX) error {
		rows, err := tx.QueryContext(ctx, `DELETE FROM dns_zone_publication_wakes RETURNING kind, domain_id, account_id, node_id`)
		if err != nil {
			return err
		}
		var domains, accounts, nodes, primaries []uuid.UUID
		fleet := false
		for rows.Next() {
			var (
				kind                  string
				domain, account, node uuid.NullUUID
			)
			if err := rows.Scan(&kind, &domain, &account, &node); err != nil {
				_ = rows.Close()
				return err
			}
			switch {
			case kind == "fleet":
				fleet = true
			case kind == "primary" && node.Valid:
				primaries = append(primaries, node.UUID)
			case domain.Valid:
				domains = append(domains, domain.UUID)
			case account.Valid:
				accounts = append(accounts, account.UUID)
			case node.Valid:
				nodes = append(nodes, node.UUID)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, w := range []struct {
			query string
			ids   []uuid.UUID
		}{
			{wakeDomainsQuery, domains}, {wakeAccountsQuery, accounts}, {wakeNodesQuery, nodes},
			{wakePrimariesQuery, primaries},
		} {
			if len(w.ids) == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, w.query, pq.Array(w.ids)); err != nil {
				return err
			}
		}
		if fleet {
			if _, err := tx.ExecContext(ctx, wakeWaitingQuery); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("fold DNS publication wakes: %w", err)
	}
	return nil
}

// SweepPublications un-parks every parked zone that is not verified on
// its current, DNS-enabled owner, whatever wake was lost.
func (r *DNSClusterStateRepo) SweepPublications(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE dns_zones z SET publication_next_attempt_at = NOW()
		  FROM domains d JOIN accounts a ON a.id = d.account_id JOIN nodes n ON n.id = a.node_id
		 WHERE d.id = z.domain_id AND z.publication_next_attempt_at = 'infinity' AND n.dns_enabled
		   AND NOT `+dnsZoneVerified)
	if err != nil {
		return fmt.Errorf("sweep parked DNS publications: %w", err)
	}
	return nil
}

// ConfirmPublicationTx records that the primary serves the zone at revision
// while its revision and owner still match. The caller holds the fleet
// activation lock and validates primary eligibility in the same transaction.
// The zone and owner locks serialize ownership changes; the confirmation
// trigger marks every node dirty in this transaction.
func (r *DNSClusterStateRepo) ConfirmPublicationTx(ctx context.Context, tx *sql.Tx, zoneID uuid.UUID, revision int64, primary uuid.UUID) (bool, error) {
	var (
		serial int64
		owner  uuid.NullUUID
	)
	err := tx.QueryRowContext(ctx, `
		SELECT z.serial, a.node_id FROM dns_zones z
		  JOIN domains d ON d.id = z.domain_id
		  JOIN accounts a ON a.id = d.account_id
		 WHERE z.id = $1
		 FOR UPDATE OF z FOR SHARE OF d, a`, zoneID).Scan(&serial, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if serial != revision || !owner.Valid || owner.UUID != primary {
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE dns_zones SET primary_confirmed_at = COALESCE(primary_confirmed_at, NOW()),
		       primary_confirmed_revision = $2, primary_confirmed_node_id = $3,
		       publication_attempts = 0, publication_last_error = '', publication_wait_reason = '',
		       publication_waits_primary = false, publication_primary_down = false,
		       publication_next_attempt_at = 'infinity'
		 WHERE id = $1`, zoneID, revision, primary)
	return err == nil, err
}

// FailPublication records why the attempt failed and when to retry.
// primaryDown marks a failure because the primary's agent did not answer,
// which the primary's return wakes early.
func (r *DNSClusterStateRepo) FailPublication(ctx context.Context, p DNSPublication, reason string, retry time.Duration, primaryDown bool) error {
	_, err := r.db.ExecContext(ctx, `UPDATE dns_zones SET publication_attempts = $2, publication_last_error = $3,
		publication_wait_reason = '', publication_waits_primary = false, publication_primary_down = $5,
		publication_next_attempt_at = NOW() + $4::interval WHERE id = $1`,
		p.ZoneID, p.Attempts+1, reason, msInterval(retry), primaryDown)
	if err != nil {
		return fmt.Errorf("record DNS publication failure of zone %s: %w", p.ZoneID, err)
	}
	return nil
}

// DeferPublication makes the zone due again after wait without counting a
// failure or recording an error, for an attempt overtaken by a newer
// revision or owner.
func (r *DNSClusterStateRepo) DeferPublication(ctx context.Context, zoneID uuid.UUID, wait time.Duration) error {
	_, err := r.db.ExecContext(ctx, `UPDATE dns_zones SET publication_next_attempt_at = NOW() + $2::interval WHERE id = $1`,
		zoneID, msInterval(wait))
	if err != nil {
		return fmt.Errorf("reschedule DNS publication of zone %s: %w", zoneID, err)
	}
	return nil
}
