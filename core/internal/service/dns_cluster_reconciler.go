package service

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/dnsprobe"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

var (
	// ErrDNSClusterGenerationExhausted means the node's snapshot
	// generation reached the largest value the panel stores.
	ErrDNSClusterGenerationExhausted = errors.New("DNS cluster snapshot generations exhausted for this node")
	// ErrDNSClusterNodeBusy means another worker holds the node.
	ErrDNSClusterNodeBusy = errors.New("DNS cluster node is being reconciled by another worker")
)

const (
	clusterApplyTimeout  = 30 * time.Second
	clusterSweepInterval = 5 * time.Minute
	clusterPollInterval  = time.Second
	clusterLease         = 2 * time.Minute
	clusterLeaseRefresh  = 20 * time.Second
	clusterParallel      = 8
	// clusterBatch claims no more than run at once, so no claim waits in
	// a queue while its lease runs out.
	clusterBatch = clusterParallel
	// clusterResultRestarts bounds how often a conflict read starts over
	// after the agent invalidated its cursor.
	clusterResultRestarts = 3
	// maxClusterConflictBytes and clusterConflictReads bound a whole conflict
	// read, in bytes received and in apply timeouts.
	maxClusterConflictBytes = 16 << 20
	clusterConflictReads    = 4
	// clusterViewChangedRetry is the uncounted wait before rebuilding a
	// snapshot whose view changed under the fleet lock: the dirty-mark
	// coalesce delay.
	clusterViewChangedRetry = 2 * time.Second
)

// clusterBackoff is the wait after the n-th consecutive failed attempt;
// later attempts keep the last value.
var clusterBackoff = []time.Duration{
	time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
	16 * time.Second, 32 * time.Second, 60 * time.Second,
}

func clusterRetryDelay(attempts int) time.Duration {
	return clusterBackoff[min(attempts, len(clusterBackoff)-1)]
}

// DomainDNSPusher pushes a domain's current DNS to its node and returns
// an error unless the agent applied it.
type DomainDNSPusher interface {
	PushDomainDNS(ctx context.Context, d *models.Domain) error
}

// DNSClusterReconciler keeps every node's DNS cluster configuration at
// the snapshot the panel's committed state calls for, one node at a time
// under a database lease, and publishes zones to the other nameservers
// once their primary serves them.
type DNSClusterReconciler struct {
	db         *sql.DB
	state      *repo.DNSClusterStateRepo
	tombstones *repo.DNSClusterTombstoneRepo
	builder    *ClusterSnapshotBuilder
	agent      *ApplyChangePusher
	publisher  DomainDNSPusher
	nodes      *repo.NodeRepo
	health     *repo.NodeHealthRepo
	identities *repo.NodeDNSIdentityRepo
	staleAfter time.Duration
	logger     *slog.Logger

	// Seams the tests replace.
	membership   func(ctx context.Context, tx *sql.Tx) (ClusterMembership, error)
	probe        func(ctx context.Context, server netip.AddrPort, zone string) (string, []string, error)
	absent       func(ctx context.Context, server netip.AddrPort, zone string) error
	pushChange   func(ctx context.Context, nodeID uuid.UUID, req *agentv1.ChangeRequest) (*agentv1.ChangeResult, error)
	lease        time.Duration
	leaseRefresh time.Duration
	applyTimeout time.Duration

	wake chan struct{}
}

// NewDNSClusterReconciler builds the reconciler. staleAfter is the node
// heartbeat freshness threshold; there is no DNS-specific liveness timeout.
func NewDNSClusterReconciler(db *sql.DB, keyring *crypto.Keyring, agent *ApplyChangePusher, publisher DomainDNSPusher, staleAfter time.Duration, logger *slog.Logger) *DNSClusterReconciler {
	if logger == nil {
		logger = slog.Default()
	}
	return &DNSClusterReconciler{
		db:           db,
		state:        repo.NewDNSClusterStateRepo(db, keyring),
		tombstones:   repo.NewDNSClusterTombstoneRepo(db),
		builder:      NewClusterSnapshotBuilder(keyring),
		agent:        agent,
		publisher:    publisher,
		nodes:        repo.NewNodeRepo(db),
		health:       repo.NewNodeHealthRepo(db),
		identities:   repo.NewNodeDNSIdentityRepo(db),
		staleAfter:   staleAfter,
		logger:       logger,
		membership:   LoadClusterMembership,
		probe:        dnsprobe.QuerySOAAndNS,
		absent:       dnsprobe.ZoneAbsent,
		lease:        clusterLease,
		leaseRefresh: clusterLeaseRefresh,
		applyTimeout: clusterApplyTimeout,
		wake:         make(chan struct{}, 1),
	}
}

// Trigger marks nodeIDs for a new snapshot and wakes the worker. Callers
// that change state in a transaction mark inside it instead
// (repo.MarkDNSClusterNodeDirty); this is for changes with none.
func (r *DNSClusterReconciler) Trigger(ctx context.Context, nodeIDs ...uuid.UUID) error {
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		for _, id := range nodeIDs {
			if err := repo.MarkDNSClusterNodeDirty(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		r.signal()
	}
	return err
}

// TriggerAll marks every node for a new snapshot and wakes the worker.
func (r *DNSClusterReconciler) TriggerAll(ctx context.Context) error {
	err := r.inTx(ctx, func(tx *sql.Tx) error { return repo.MarkDNSClusterAllDirty(ctx, tx) })
	if err == nil {
		r.signal()
	}
	return err
}

func (r *DNSClusterReconciler) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin DNS cluster transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *DNSClusterReconciler) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run reconciles until ctx ends. Work already persisted (an apply whose
// outcome is unknown, a failed generation) is claimable at once, so a
// restart resumes it before building anything new. claimant names this
// runner in logs; every claim is fenced by its own token.
func (r *DNSClusterReconciler) Run(ctx context.Context, claimant string) {
	logger := r.logger.With("claimant", claimant)
	sweep := time.NewTicker(clusterSweepInterval)
	defer sweep.Stop()
	poll := time.NewTicker(clusterPollInterval)
	defer poll.Stop()
	r.sweep(ctx, logger)
	for {
		select {
		case <-ctx.Done():
			return
		case <-sweep.C:
			r.sweep(ctx, logger)
		case <-poll.C:
		case <-r.wake:
		}
		if err := r.Pass(ctx); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "DNS cluster reconcile pass failed", "error", err)
		}
	}
}

// sweep recovers anything a lost wake or an unhooked change left behind:
// every node is rebuilt, and unchanged snapshots cost a digest compare.
func (r *DNSClusterReconciler) sweep(ctx context.Context, logger *slog.Logger) {
	if err := repo.MarkDNSClusterAllDirty(ctx, r.db); err != nil && ctx.Err() == nil {
		logger.WarnContext(ctx, "DNS cluster sweep could not mark nodes", "error", err)
	}
	if err := r.state.SweepPublications(ctx); err != nil && ctx.Err() == nil {
		logger.WarnContext(ctx, "DNS cluster sweep could not un-park zones", "error", err)
	}
}

// Pass folds pending dirty marks, revives nodes a new agent version may
// now serve, reconciles the due nodes against one view, and runs due
// zone publications.
func (r *DNSClusterReconciler) Pass(ctx context.Context) error {
	if err := r.state.FoldMarks(ctx); err != nil {
		return err
	}
	if err := r.state.ReviveIncompatible(ctx); err != nil {
		return err
	}
	claims, err := r.state.ClaimDue(ctx, r.lease, clusterBatch)
	if err != nil {
		return err
	}
	var errs []error
	if len(claims) > 0 {
		errs = append(errs, r.reconcile(ctx, claims))
	}
	errs = append(errs, r.publishDue(ctx), r.settleDeletions(ctx))
	return errors.Join(errs...)
}

// ReconcileNode builds and applies one node's snapshot now, whether or
// not it is due. It returns ErrDNSClusterNodeBusy while another worker
// holds the node.
func (r *DNSClusterReconciler) ReconcileNode(ctx context.Context, nodeID uuid.UUID) error {
	if err := repo.MarkDNSClusterNodeDirty(ctx, r.db, nodeID); err != nil {
		return err
	}
	if err := r.state.FoldMarks(ctx); err != nil {
		return err
	}
	claim, err := r.state.Claim(ctx, nodeID, r.lease)
	if err != nil {
		return err
	}
	if claim == nil {
		return ErrDNSClusterNodeBusy
	}
	return r.reconcile(ctx, []repo.DNSClusterClaim{*claim})
}

// reconcile runs each claim against one view read after every claim
// captured its dirty revision.
func (r *DNSClusterReconciler) reconcile(ctx context.Context, claims []repo.DNSClusterClaim) error {
	view, viewErr := r.loadView(ctx)
	errs := make([]error, len(claims))
	sem := make(chan struct{}, clusterParallel)
	var wg sync.WaitGroup
	for i := range claims {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = r.runClaim(ctx, &claims[i], view, viewErr)
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// loadView reads one committed view. Primaries without a transfer key get
// one in a separate write transaction, and the view is read again.
func (r *DNSClusterReconciler) loadView(ctx context.Context) (*ClusterView, error) {
	v, err := r.readView(ctx)
	if err != nil || len(v.MissingKeys()) == 0 {
		return v, err
	}
	if err := r.inTx(ctx, func(tx *sql.Tx) error { return r.builder.ProvisionKeys(ctx, tx, v.MissingKeys()) }); err != nil {
		return nil, err
	}
	return r.readView(ctx)
}

func (r *DNSClusterReconciler) readView(ctx context.Context) (*ClusterView, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin DNS cluster view: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	membership, err := r.membership(ctx, tx)
	if err != nil {
		return nil, err
	}
	v, err := r.builder.LoadView(ctx, tx, membership)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit DNS cluster view: %w", err)
	}
	return v, nil
}

// runClaim holds the claim's lease while it works. A lost lease cancels
// the work, and every later write under the claim is refused.
func (r *DNSClusterReconciler) runClaim(ctx context.Context, c *repo.DNSClusterClaim, view *ClusterView, viewErr error) error {
	workCtx, cancel := context.WithCancel(ctx)
	stop := keepAlive(workCtx, r.leaseRefresh, func(beat context.Context) error {
		return r.state.RefreshLease(beat, c, r.lease)
	}, cancel, r.logger)
	err := r.renew(workCtx, c)
	if err == nil {
		err = r.step(workCtx, c, view, viewErr)
	}
	cancel()
	stop()
	releaseCtx, releaseCancel := finalizeContext(ctx)
	defer releaseCancel()
	if rerr := r.state.Release(releaseCtx, c); rerr != nil {
		err = errors.Join(err, rerr)
	}
	if err != nil {
		return fmt.Errorf("reconcile DNS cluster node %s: %w", c.State.NodeID, err)
	}
	return nil
}

// renew extends the claim right before anything reaches the agent. A
// lapsed lease means another worker may hold the node: nothing is sent.
func (r *DNSClusterReconciler) renew(ctx context.Context, c *repo.DNSClusterClaim) error {
	return r.state.RefreshLease(ctx, c, r.lease)
}

// nodeGate is what the panel knows about a node before talking to it.
type nodeGate struct {
	identity *models.NodeDNSIdentity
	version  string
	// reachable: a fresh heartbeat advertising the cluster capability.
	reachable bool
	reason    string
	// prereqs: the node may take snapshots that add access.
	prereqs bool
	reasons []string
}

func (r *DNSClusterReconciler) gate(ctx context.Context, nodeID uuid.UUID) (nodeGate, error) {
	node, err := r.nodes.FindByID(ctx, nodeID)
	if err != nil {
		return nodeGate{}, err
	}
	health, err := r.health.Get(ctx, nodeID)
	if err != nil {
		return nodeGate{}, err
	}
	identity, err := r.identities.Get(ctx, nodeID)
	if err != nil {
		return nodeGate{}, err
	}
	now := time.Now()
	g := nodeGate{identity: identity}
	if health != nil {
		g.version = health.AgentVersion
	}
	switch {
	case !health.HasCapability(models.DNSClusterCapability):
		g.reason = "agent does not report " + models.DNSClusterCapability
	case health.IsStale(now, r.staleAfter):
		g.reason = "agent heartbeat is stale"
	default:
		g.reachable = true
	}
	g.prereqs, g.reasons = identity.PrerequisitesMet(node, health, now, r.staleAfter)
	return g, nil
}

// step drives one claimed node as far as it can go now.
func (r *DNSClusterReconciler) step(ctx context.Context, c *repo.DNSClusterClaim, view *ClusterView, viewErr error) error {
	st := &c.State
	if st.Incompatible {
		return nil
	}
	uncertain := st.LastState == repo.DNSClusterStateSending || st.LastState == repo.DNSClusterStateInProgress
	if !uncertain && st.Dirty() && viewErr == nil {
		// Most marked nodes take no part; they settle without node reads.
		if _, participates, err := BuildNodeSnapshot(view, st.NodeID); err == nil && !participates {
			return r.state.SettleIdle(ctx, c)
		}
	}
	g, err := r.gate(ctx, st.NodeID)
	if err != nil {
		return r.wait(ctx, c, "node status could not be read: "+err.Error())
	}
	// An apply whose outcome is unknown is settled before anything new
	// is built, so a changed digest never races its predecessor.
	if uncertain {
		if !g.reachable {
			return r.wait(ctx, c, g.reason)
		}
		if err := r.resolve(ctx, c, g); err != nil {
			return err
		}
		if st.Incompatible || st.LastState == repo.DNSClusterStateSending || st.LastState == repo.DNSClusterStateInProgress {
			return nil
		}
	}

	send := slices.Contains([]string{repo.DNSClusterStateFailed, repo.DNSClusterStateBlocked, repo.DNSClusterStateConflicts}, st.LastState) ||
		(st.LastState == repo.DNSClusterStateWaiting && st.DesiredGeneration > 0)
	if st.Dirty() || st.LastState == repo.DNSClusterStateStale {
		if viewErr != nil {
			return r.wait(ctx, c, "cluster state could not be read: "+viewErr.Error())
		}
		req, participates, err := BuildNodeSnapshot(view, st.NodeID)
		switch {
		case err != nil:
			return r.wait(ctx, c, err.Error())
		case !participates:
			return r.state.SettleIdle(ctx, c)
		}
		if bytes.Equal(req.Digest, st.DesiredDigest) && st.LastState != repo.DNSClusterStateStale {
			// The stored request is the retry authority for this content. A
			// converged node has nothing left to wait for.
			settle := r.state.ClearDirty
			if converged(st, g.identity) {
				settle = r.state.SettleApplied
			} else {
				send = send || st.LastState != repo.DNSClusterStateRejected
			}
			if err := settle(ctx, c); err != nil {
				return err
			}
		} else {
			if !g.reachable {
				return r.wait(ctx, c, g.reason)
			}
			if !g.prereqs && expandsAccess(st.AppliedRequest, req) {
				return r.wait(ctx, c, expansionWait(g))
			}
			saved, err := r.saveNext(ctx, c, req, g)
			if err != nil {
				if errors.Is(err, errClusterViewChanged) {
					// A moving view is not a failure: during a confirmation
					// backfill every change moves the digest, and backoff
					// would starve the node. Rebuild after the coalesce delay.
					return r.waitOutcome(ctx, c, repo.DNSClusterOutcome{Reason: err.Error(),
						Retry: clusterViewChangedRetry, Uncounted: true})
				}
				return err
			}
			if !saved {
				return nil
			}
			send = true
		}
	}
	if !send {
		return nil
	}
	if !g.reachable {
		return r.wait(ctx, c, g.reason)
	}
	return r.send(ctx, c, g)
}

// converged: the latest generation applied without conflicts, and no
// heartbeat since says the agent lost it.
func converged(st *repo.DNSClusterNodeState, id *models.NodeDNSIdentity) bool {
	if st.LastState != repo.DNSClusterStateApplied || st.AppliedGeneration != st.DesiredGeneration {
		return false
	}
	drifted := id != nil && st.LastResultAt != nil && id.ReportedAt.After(*st.LastResultAt) &&
		id.AppliedGeneration != st.DesiredGeneration
	return !drifted
}

var errClusterViewChanged = errors.New("DNS cluster changed before dispatch; rebuilding snapshot")

// saveNext persists the current snapshot as the next generation before it
// is sent. saved is false when a prerequisite defers dispatch.
func (r *DNSClusterReconciler) saveNext(ctx context.Context, c *repo.DNSClusterClaim, req *agentv1.ApplyDNSClusterRequest, g nodeGate) (saved bool, err error) {
	base := c.State.DesiredGeneration
	if id := g.identity; id != nil {
		base = max(base, id.DesiredGeneration, id.AppliedGeneration)
	}
	if base == math.MaxInt64 {
		err := fmt.Errorf("%w: node %s", ErrDNSClusterGenerationExhausted, c.State.NodeID)
		return false, errors.Join(err, r.state.Record(ctx, c, repo.DNSClusterOutcome{
			State: c.State.LastState, Reason: err.Error(), Retry: clusterRetryDelay(c.State.Attempts),
			IncompatibleVersion: c.State.IncompatibleVersion}))
	}
	gen := base + 1
	req.Generation = uint64(gen) // #nosec G115 -- positive int64
	if err := CheckClusterSnapshotSize(req); err != nil {
		return false, errors.Join(err, r.wait(ctx, c, err.Error()))
	}
	// Read consistently before taking the fleet lock: opening a second
	// transaction while holding it can exhaust the connection pool.
	view, err := r.readView(ctx)
	if err != nil {
		return false, err
	}
	current, participates, err := BuildNodeSnapshot(view, c.State.NodeID)
	if err != nil {
		return false, err
	}
	if !participates {
		return false, errClusterViewChanged
	}
	if !g.prereqs && expandsAccess(c.State.AppliedRequest, current) {
		return false, r.wait(ctx, c, expansionWait(g))
	}
	current.Generation = uint64(gen) // #nosec G115 -- positive int64
	if err := CheckClusterSnapshotSize(current); err != nil {
		return false, errors.Join(err, r.wait(ctx, c, err.Error()))
	}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(current)
	if err != nil {
		return false, fmt.Errorf("encode DNS cluster snapshot for node %s: %w", c.State.NodeID, err)
	}
	// A canceled stage must not gain participants from an older view.
	// Validate the consistent snapshot under the lock used to withdraw
	// candidates; a mixed READ COMMITTED view never becomes a request.
	err = repo.WithDNSFleetActivationLock(ctx, r.db, func(tx *sql.Tx) error {
		membership, err := r.membership(ctx, tx)
		if err != nil {
			return err
		}
		lockedView, err := r.builder.LoadView(ctx, tx, membership)
		if err != nil {
			return err
		}
		locked, participates, err := BuildNodeSnapshot(lockedView, c.State.NodeID)
		if err != nil {
			return err
		}
		if !participates || !bytes.Equal(locked.GetDigest(), current.GetDigest()) {
			return errClusterViewChanged
		}
		return r.state.SaveDesiredTx(ctx, tx, c, gen, current.Digest, raw, current.Primary != nil)
	})
	return err == nil, err
}

// wait records why nothing could be sent and retries with backoff. The
// stored outcome and any dirty revision stay as they were.
func (r *DNSClusterReconciler) wait(ctx context.Context, c *repo.DNSClusterClaim, reason string) error {
	return r.waitOutcome(ctx, c, repo.DNSClusterOutcome{Reason: reason, Retry: clusterRetryDelay(c.State.Attempts)})
}

// waitOutcome records o as a wait: o.State is set to the stored outcome,
// or waiting for a node that never had a generation. The version that
// rejected a stored outcome is kept, so only another version revives it.
func (r *DNSClusterReconciler) waitOutcome(ctx context.Context, c *repo.DNSClusterClaim, o repo.DNSClusterOutcome) error {
	o.State, o.IncompatibleVersion = c.State.LastState, c.State.IncompatibleVersion
	if c.State.DesiredGeneration == 0 {
		o.State = repo.DNSClusterStateWaiting
	}
	r.logger.DebugContext(ctx, "DNS cluster node waits", "node_id", c.State.NodeID, "reason", o.Reason)
	return r.state.Record(ctx, c, o)
}

// send applies the stored request, byte for byte.
func (r *DNSClusterReconciler) send(ctx context.Context, c *repo.DNSClusterClaim, g nodeGate) error {
	req := &agentv1.ApplyDNSClusterRequest{}
	if err := proto.Unmarshal(c.State.DesiredRequest, req); err != nil {
		return fmt.Errorf("decode stored DNS cluster request of node %s: %w", c.State.NodeID, err)
	}
	// What the agent holds is the baseline: a desired generation it never
	// applied must not open access while enforcement fails.
	if !g.prereqs && expandsAccess(c.State.AppliedRequest, req) {
		state := c.State.LastState
		if state == repo.DNSClusterStateSending || state == repo.DNSClusterStateInProgress {
			state = repo.DNSClusterStateWaiting // the agent reported it never received it
		}
		return r.state.Record(ctx, c, repo.DNSClusterOutcome{State: state, Reason: expansionWait(g),
			Retry: clusterRetryDelay(c.State.Attempts)})
	}
	if err := r.state.StartSending(ctx, c, r.lease); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, r.applyTimeout)
	resp, err := r.agent.ApplyDNSCluster(callCtx, c.State.NodeID, req)
	cancel()
	if err == nil {
		return r.record(ctx, c, resp)
	}
	retry := clusterRetryDelay(c.State.Attempts)
	msg := status.Convert(err).Message()
	switch status.Code(err) {
	case codes.Unimplemented:
		return r.incompatible(ctx, c, g)
	case codes.InvalidArgument:
		return r.state.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateRejected,
			Reason: "agent rejected the snapshot: " + msg, IncompatibleVersion: g.version})
	case codes.FailedPrecondition:
		return r.state.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateStale, Reason: "agent holds a newer snapshot: " + msg, Retry: retry})
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.state.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateInProgress, Reason: "apply outcome unknown: " + msg, Retry: retry})
}

// resolve settles an apply whose outcome is unknown from the agent's
// durable result. An agent that never received it gets the exact saved
// request again, unless the node is dirty: then step builds the next
// generation from the current view.
func (r *DNSClusterReconciler) resolve(ctx context.Context, c *repo.DNSClusterClaim, g nodeGate) error {
	if err := r.renew(ctx, c); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, r.applyTimeout)
	resp, err := r.agent.DNSClusterResult(callCtx, c.State.NodeID, uint64(c.State.DesiredGeneration), "") // #nosec G115 -- positive int64
	cancel()
	switch status.Code(err) {
	case codes.OK:
		return r.record(ctx, c, resp)
	case codes.NotFound:
		if c.State.Dirty() {
			// The generation never reached the agent, and the cluster changed
			// since it was built: build the next one rather than send access
			// that may have been revoked meanwhile.
			return r.state.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateWaiting,
				Reason: "the agent never received the last snapshot; rebuilding it"})
		}
		return r.send(ctx, c, g)
	case codes.Unimplemented:
		return r.incompatible(ctx, c, g)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return r.state.Record(ctx, c, repo.DNSClusterOutcome{
		State: repo.DNSClusterStateInProgress, Reason: "apply outcome unknown: " + status.Convert(err).Message(),
		Retry: clusterRetryDelay(c.State.Attempts)})
}

// incompatible stores the raw agent version, so only a heartbeat from
// another version or a restarted agent revives the node; "unknown" is only
// shown. A zone primary marked incompatible stops being the publishers'
// upstream, so every node is marked for a new snapshot.
func (r *DNSClusterReconciler) incompatible(ctx context.Context, c *repo.DNSClusterClaim, g nodeGate) error {
	return r.state.Record(ctx, c, repo.DNSClusterOutcome{
		State: c.State.LastState, Reason: "agent " + cmp.Or(g.version, "unknown") + " does not implement DNS cluster configuration",
		Incompatible: true, IncompatibleVersion: g.version})
}

// record stores the agent's answer for the desired generation.
func (r *DNSClusterReconciler) record(ctx context.Context, c *repo.DNSClusterClaim, resp *agentv1.ApplyDNSClusterResponse) error {
	retry := clusterRetryDelay(c.State.Attempts)
	if resp.GetGeneration() != uint64(c.State.DesiredGeneration) { // #nosec G115 -- positive int64
		return r.state.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateInProgress,
			Reason: fmt.Sprintf("agent answered for generation %d", resp.GetGeneration()), Retry: retry})
	}
	o := repo.DNSClusterOutcome{Retry: retry}
	switch resp.GetState() {
	case agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED:
		o.State, o.Applied, o.Retry = repo.DNSClusterStateApplied, true, 0
	case agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_APPLIED_WITH_CONFLICTS:
		o.State, o.Applied = repo.DNSClusterStateConflicts, true
		var err error
		resp, o.Conflicts, err = r.readConflicts(ctx, c, resp)
		if err != nil {
			return err
		}
	case agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_FAILED:
		o.State = repo.DNSClusterStateFailed
	case agentv1.DNSClusterApplyState_DNS_CLUSTER_APPLY_STATE_BLOCKED:
		o.State = repo.DNSClusterStateBlocked
	default:
		return r.state.Record(ctx, c, repo.DNSClusterOutcome{State: repo.DNSClusterStateInProgress, Reason: resp.GetReason(), Retry: retry})
	}
	o.Reason = resp.GetReason()
	o.Counts = &[3]int64{int64(resp.GetAppliedZones()), int64(resp.GetConflictCount()), int64(resp.GetFailedZones())}
	return r.state.Record(ctx, c, o)
}

// readConflicts follows the result's continuation cursor to the last
// conflict page. A cursor the agent no longer honours restarts the read.
// If the rest cannot be read, or the read passes its size or time limit, the
// pages read so far are kept; a lost lease stops the read with an error. The returned first page supplies the
// totals for the result revision that produced the collected conflicts.
func (r *DNSClusterReconciler) readConflicts(ctx context.Context, c *repo.DNSClusterClaim, first *agentv1.ApplyDNSClusterResponse) (*agentv1.ApplyDNSClusterResponse, []repo.DNSClusterConflict, error) {
	nodeID, gen := c.State.NodeID, first.GetGeneration()
	readCtx, cancelRead := context.WithTimeout(ctx, clusterConflictReads*r.applyTimeout)
	defer cancelRead()
	received := proto.Size(first)
	result := func(cursor string) (*agentv1.ApplyDNSClusterResponse, error) {
		if err := r.renew(ctx, c); err != nil {
			return nil, err
		}
		callCtx, cancel := context.WithTimeout(readCtx, r.applyTimeout)
		defer cancel()
		resp, err := r.agent.DNSClusterResult(callCtx, nodeID, gen, cursor)
		if received += proto.Size(resp); received > maxClusterConflictBytes {
			return nil, errors.New("agent sent too many conflicts")
		}
		if err == nil && (resp.GetGeneration() != gen || resp.GetState() != first.GetState()) {
			return nil, errors.New("agent returned conflicts for a different generation or state")
		}
		return resp, err
	}
	page := first
	conflicts := conflictRecords(nil, page)
	seen := map[string]bool{}
	for restarts := 0; page.GetNextCursor() != ""; {
		seen[page.GetNextCursor()] = true
		next, err := result(page.GetNextCursor())
		code := status.Code(err)
		if (code == codes.InvalidArgument || code == codes.FailedPrecondition) && restarts < clusterResultRestarts {
			restarts++
			if next, err = result(""); err == nil {
				first, page = next, next
				conflicts = conflictRecords(nil, first)
				clear(seen)
				continue
			}
		}
		if err == nil && seen[next.GetNextCursor()] {
			err = errors.New("agent repeated a conflict page cursor")
		}
		switch {
		case errors.Is(err, repo.ErrDNSClusterLeaseLost):
			return nil, nil, err
		case err != nil:
			r.logger.WarnContext(ctx, "DNS cluster conflicts could not be read", "node_id", nodeID, "error", err)
			return first, conflicts, nil
		}
		page, conflicts = next, conflictRecords(conflicts, next)
	}
	return first, conflicts, nil
}

func conflictRecords(out []repo.DNSClusterConflict, resp *agentv1.ApplyDNSClusterResponse) []repo.DNSClusterConflict {
	for _, c := range resp.GetConflicts() {
		out = append(out, repo.DNSClusterConflict{Zone: c.GetZone(), Reason: c.GetReason()})
	}
	return out
}

func expansionWait(g nodeGate) string {
	return "changes that add DNS transfer access wait for: " + strings.Join(g.reasons, "; ")
}

// expandsAccess reports whether next opens anything prev did not: a peer,
// address, pin, key, publisher, upstream, secondary zone or local
// address. Removing access and resending what was sent never does.
func expandsAccess(prevRaw []byte, next *agentv1.ApplyDNSClusterRequest) bool {
	prev := &agentv1.ApplyDNSClusterRequest{}
	if prevRaw != nil {
		if err := proto.Unmarshal(prevRaw, prev); err != nil {
			return true
		}
	}
	have := accessItems(prev)
	for item := range accessItems(next) {
		if !have[item] {
			return true
		}
	}
	return false
}

func accessItems(req *agentv1.ApplyDNSClusterRequest) map[string]bool {
	items := map[string]bool{}
	for _, k := range req.GetTsigKeys() {
		items["key "+k.GetName()+" "+string(k.GetSecret())] = true
	}
	for _, p := range req.GetPeers() {
		for _, a := range p.GetAddresses() {
			items["peer "+p.GetNodeId()+" "+a] = true
		}
		for _, pin := range p.GetPins() {
			items["pin "+p.GetNodeId()+" "+string(pin)] = true
		}
	}
	if req.GetPrimary() != nil {
		items["primary "+req.GetPrimary().GetTsigKey()] = true
		for _, id := range req.GetPrimary().GetPublisherNodeIds() {
			items["publisher "+id] = true
		}
	}
	for _, u := range req.GetUpstreams() {
		items["upstream "+u.GetPrimaryNodeId()+" "+u.GetTsigKey()] = true
	}
	for _, s := range req.GetSecondaries() {
		items["secondary "+s.GetZone()+" "+s.GetPrimaryNodeId()] = true
	}
	for _, a := range req.GetPublisherAddresses() {
		items["acme "+a] = true
	}
	for _, a := range req.GetLocalAddresses() {
		items["local "+a] = true
	}
	return items
}

// publishDue publishes due zones while the fleet has two publishers. The
// zones of a primary that is not ready yet, or whose agent is offline, are
// parked together with the reason, until its next apply, its returning
// heartbeat, an owner change or the sweep wakes them.
func (r *DNSClusterReconciler) publishDue(ctx context.Context) error {
	if err := r.state.FoldPublicationWakes(ctx); err != nil {
		return err
	}
	var membership ClusterMembership
	err := r.inTx(ctx, func(tx *sql.Tx) error {
		m, err := r.membership(ctx, tx)
		membership = m
		return err
	})
	if err != nil {
		return err
	}
	if len(membership.publishers()) < 2 {
		return nil
	}
	due, err := r.state.ClaimDuePublications(ctx, r.lease, clusterBatch)
	if err != nil {
		return err
	}
	ready := map[uuid.UUID]bool{}
	var retry []repo.DNSPublication
	for _, p := range due {
		if _, seen := ready[p.PrimaryID]; seen {
			continue
		}
		// An offline primary would hold every attempt for the full call
		// timeout; its zones wait for its returning heartbeat or the sweep.
		health, err := r.health.Get(ctx, p.PrimaryID)
		if err != nil {
			return err
		}
		reason := fmt.Sprintf("waiting for primary %s: agent offline", p.PrimaryID)
		ok, applied := false, int64(0)
		if !health.IsStale(time.Now(), r.staleAfter) {
			if ok, applied, err = r.primaryReady(ctx, p.PrimaryID, membership); err != nil {
				return err
			}
			reason = fmt.Sprintf("waiting for primary %s to apply the cluster role for the current publishers", p.PrimaryID)
		} else if st, err := r.state.Get(ctx, p.PrimaryID); err != nil {
			return err
		} else if st != nil {
			applied = st.AppliedGeneration
		}
		ready[p.PrimaryID] = ok
		if ok {
			continue
		}
		parked, err := r.state.ParkForPrimary(ctx, p.PrimaryID, applied, reason)
		if err != nil {
			return err
		}
		if !parked {
			// The primary applied something since it was judged: look again.
			for _, q := range due {
				if q.PrimaryID == p.PrimaryID {
					retry = append(retry, q)
				}
			}
		}
	}
	for _, p := range retry {
		if err := r.state.DeferPublication(ctx, p.ZoneID, 0); err != nil {
			return err
		}
	}
	due = slices.DeleteFunc(due, func(p repo.DNSPublication) bool { return !ready[p.PrimaryID] })
	errs := make([]error, len(due))
	sem := make(chan struct{}, clusterParallel)
	var wg sync.WaitGroup
	for i := range due {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = r.publish(ctx, due[i])
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// publish confirms one zone revision on its primary: the primary's
// publisher permissions are applied, the agent applied the zone push, and
// every primary address answers the zone's SOA authoritatively. Only
// then, and only if the revision and primary are still current, is the
// zone confirmed; a first confirmation marks the publishers dirty in the
// same statement.
func (r *DNSClusterReconciler) publish(ctx context.Context, p repo.DNSPublication) error {
	failAs := func(reason string, primaryDown bool) error {
		r.logger.InfoContext(ctx, "DNS zone publication pending", "zone", p.Domain.Name, "node_id", p.PrimaryID, "reason", reason)
		return r.state.FailPublication(ctx, p, reason, clusterRetryDelay(p.Attempts), primaryDown)
	}
	fail := func(reason string) error { return failAs(reason, false) }
	pushCtx, cancel := context.WithTimeout(ctx, r.applyTimeout)
	err := r.publisher.PushDomainDNS(pushCtx, &p.Domain)
	cancel()
	if err != nil {
		// An agent that is stopped or restarting does not answer; its
		// returning heartbeat wakes the zone instead of the backoff.
		return failAs("primary did not apply the zone: "+err.Error(), status.Code(err) == codes.Unavailable)
	}
	var addrs []netip.Addr
	for _, raw := range []string{p.IPv4, p.IPv6} {
		if a, err := netip.ParseAddr(raw); err == nil && a.Zone() == "" {
			addrs = append(addrs, a.Unmap())
		}
	}
	if len(addrs) == 0 {
		return fail("primary has no literal address")
	}
	for _, a := range addrs {
		if _, _, err := r.probe(ctx, netip.AddrPortFrom(a, 53), p.Domain.Name); err != nil {
			return fail("primary does not serve the zone: " + err.Error())
		}
	}
	confirmed, err := r.confirmPublication(ctx, p.ZoneID, p.Revision, p.PrimaryID)
	if err != nil {
		return err
	}
	if !confirmed {
		// The revision, owner or primary eligibility changed; judge it again.
		return r.state.DeferPublication(ctx, p.ZoneID, 0)
	}
	r.signal()
	return nil
}

// confirmPublication holds eligibility steady until confirmation commits.
// Without these row locks a heartbeat can disqualify a never-confirmed
// primary during the probe, and confirmation would make it sticky anyway.
func (r *DNSClusterReconciler) confirmPublication(ctx context.Context, zoneID uuid.UUID, revision int64, primary uuid.UUID) (bool, error) {
	confirmed := false
	err := repo.WithDNSFleetActivationLock(ctx, r.db, func(tx *sql.Tx) error {
		// Heartbeats lock health before cluster state. Keep that order.
		for _, query := range []string{
			`SELECT id FROM nodes WHERE id = $1 FOR SHARE`,
			`SELECT node_id FROM node_health WHERE node_id = $1 FOR SHARE`,
			`SELECT node_id FROM node_dns_identity WHERE node_id = $1 FOR SHARE`,
			`SELECT node_id FROM dns_cluster_node_state WHERE node_id = $1 FOR SHARE`,
		} {
			if _, err := tx.ExecContext(ctx, query, primary); err != nil {
				return fmt.Errorf("lock DNS publication primary %s: %w", primary, err)
			}
		}
		membership, err := r.membership(ctx, tx)
		if err != nil {
			return err
		}
		view, err := r.builder.loadView(ctx, dbQuerier(tx), membership, nil, false)
		if err != nil {
			return err
		}
		if view.blockedPrimary(primary) != "" {
			return nil
		}
		confirmed, err = r.state.ConfirmPublicationTx(ctx, tx, zoneID, revision, primary)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("confirm DNS publication of zone %s: %w", zoneID, err)
	}
	return confirmed, nil
}

// primaryReady reports whether the snapshot the primary applied lets every
// current publisher transfer from it: it carries the primary role and names
// exactly the current publishers. A newer desired generation or another
// node's pending change does not matter: the applied permissions stand.
// A never-confirmed primary must still be eligible to join the cluster.
// It also returns the applied generation it judged, for ParkForPrimary.
func (r *DNSClusterReconciler) primaryReady(ctx context.Context, primary uuid.UUID, m ClusterMembership) (bool, int64, error) {
	st, err := r.state.Get(ctx, primary)
	if err != nil || st == nil {
		return false, 0, err
	}
	view, err := r.readView(ctx)
	if err != nil {
		return false, st.AppliedGeneration, err
	}
	if view.blockedPrimary(primary) != "" {
		return false, st.AppliedGeneration, nil
	}
	if st.AppliedRequest == nil {
		return false, st.AppliedGeneration, nil
	}
	req := &agentv1.ApplyDNSClusterRequest{}
	if err := proto.Unmarshal(st.AppliedRequest, req); err != nil {
		return false, 0, fmt.Errorf("decode applied DNS cluster request of node %s: %w", primary, err)
	}
	var want []string
	for _, id := range m.publishers() {
		if id != primary {
			want = append(want, id.String())
		}
	}
	got := slices.Sorted(slices.Values(req.GetPrimary().GetPublisherNodeIds()))
	return req.GetPrimary() != nil && slices.Equal(want, got), st.AppliedGeneration, nil
}
