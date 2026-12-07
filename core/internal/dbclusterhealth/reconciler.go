package dbclusterhealth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ClusterLister returns the clusters to reconcile (active only).
type ClusterLister func(ctx context.Context) ([]models.DbCluster, error)

// MemberLister returns a cluster's registered members.
type MemberLister func(ctx context.Context, clusterID uuid.UUID) ([]models.DbClusterMember, error)

// Poller fetches a Patroni REST endpoint's full member view.
type Poller func(ctx context.Context, restURL string) ([]MemberStatus, error)

// HealthWriter caches one member's polled status.
type HealthWriter func(ctx context.Context, clusterID, nodeID uuid.UUID, h repo.MemberHealth) error

// ReconcilerDeps wires the reconciler to its data sources. Every func
// (except Now and Logger) must be non-nil.
type ReconcilerDeps struct {
	ListActive  ClusterLister
	ListMembers MemberLister
	Poll        Poller
	Write       HealthWriter
	Interval    time.Duration
	Logger      *slog.Logger

	// nowFn is an overridable clock used by tests; production leaves it
	// nil so time.Now is used.
	nowFn func() time.Time
}

// Reconciler polls every active cluster's Patroni REST API on a cadence
// and caches per-member role/state/lag. One pass runs at a time; a pass
// longer than Interval is absorbed by the ticker so passes never overlap.
type Reconciler struct {
	deps ReconcilerDeps
}

// NewReconciler validates deps and constructs a Reconciler.
func NewReconciler(deps ReconcilerDeps) (*Reconciler, error) {
	if deps.ListActive == nil {
		return nil, errors.New("dbclusterhealth: ListActive is required")
	}
	if deps.ListMembers == nil {
		return nil, errors.New("dbclusterhealth: ListMembers is required")
	}
	if deps.Poll == nil {
		return nil, errors.New("dbclusterhealth: Poll is required")
	}
	if deps.Write == nil {
		return nil, errors.New("dbclusterhealth: Write is required")
	}
	if deps.Interval <= 0 {
		return nil, fmt.Errorf("dbclusterhealth: Interval must be positive, got %s", deps.Interval)
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.nowFn == nil {
		deps.nowFn = time.Now
	}
	return &Reconciler{deps: deps}, nil
}

// Run blocks until ctx is canceled, running one Reconcile per tick. It
// does not reconcile on entry — one interval of "unknown" health is
// cheaper than racing cluster startup.
func (r *Reconciler) Run(ctx context.Context) {
	ticker := time.NewTicker(r.deps.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := r.Reconcile(ctx); err != nil {
				r.deps.Logger.Error("db cluster health reconcile failed", "error", err)
			}
		}
	}
}

// Reconcile runs a single pass across every active cluster. A failure
// polling or writing one cluster/member is logged and skipped; it does
// not abort the rest of the fleet.
func (r *Reconciler) Reconcile(ctx context.Context) error {
	clusters, err := r.deps.ListActive(ctx)
	if err != nil {
		return fmt.Errorf("list active clusters: %w", err)
	}
	for i := range clusters {
		r.reconcileCluster(ctx, &clusters[i])
	}
	return nil
}

// reconcileCluster polls one cluster and caches each member's status.
// Patroni's /cluster on any reachable member reports the WHOLE cluster,
// so we try members until one answers, then map that authoritative view
// back onto our registered members by patroni_name.
func (r *Reconciler) reconcileCluster(ctx context.Context, cluster *models.DbCluster) {
	members, err := r.deps.ListMembers(ctx, cluster.ID)
	if err != nil {
		r.deps.Logger.Error("db cluster health: list members failed",
			"cluster_id", cluster.ID, "cluster", cluster.Name, "error", err)
		return
	}
	if len(members) == 0 {
		return
	}

	var (
		status  []MemberStatus
		pollErr error
	)
	for _, m := range members {
		status, pollErr = r.deps.Poll(ctx, m.RestURL)
		if pollErr == nil {
			break
		}
		r.deps.Logger.Warn("db cluster health: member poll failed",
			"cluster", cluster.Name, "patroni_name", m.PatroniName, "rest_url", m.RestURL, "error", pollErr)
	}
	if pollErr != nil || status == nil {
		r.deps.Logger.Error("db cluster health: cluster unreachable on all members",
			"cluster_id", cluster.ID, "cluster", cluster.Name)
		return
	}

	byName := make(map[string]MemberStatus, len(status))
	for _, s := range status {
		byName[s.Name] = s
	}

	now := r.deps.nowFn()
	for _, m := range members {
		st, ok := byName[m.PatroniName]
		if !ok {
			// Registered member absent from Patroni's view — likely
			// removed/renamed in patroni.yml. Leave its cached health
			// stale (last_seen not bumped) so the UI flags it.
			r.deps.Logger.Warn("db cluster health: member not in patroni view",
				"cluster", cluster.Name, "patroni_name", m.PatroniName)
			continue
		}
		if err := r.deps.Write(ctx, cluster.ID, m.NodeID, repo.MemberHealth{
			Role:     foldRole(st.Role),
			State:    st.State,
			LagBytes: st.LagBytes,
			SeenAt:   now,
		}); err != nil {
			r.deps.Logger.Error("db cluster health: write member health failed",
				"cluster", cluster.Name, "patroni_name", m.PatroniName, "error", err)
		}
	}
}

// foldRole maps a raw Patroni role onto the leader/replica vocabulary the
// db_cluster_members.role column accepts. Only the primary ("leader")
// folds to leader; every other role (replica, sync_standby,
// standby_leader) is a non-primary for routing purposes.
func foldRole(patroniRole string) string {
	if patroniRole == "leader" {
		return models.DbClusterMemberRoleLeader
	}
	return models.DbClusterMemberRoleReplica
}
