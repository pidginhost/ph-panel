package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// ErrNoEligibleNode is returned by Placer.PickNode when no active,
// non-revoked, fresh-heartbeat node has the capacity to host a new
// account. Callers translate this into a 422 response so the
// operator sees a clear "fleet at capacity" message instead of a
// generic 500 from a downstream null-NodeID failure.
var ErrNoEligibleNode = errors.New("placer: no eligible node")

// ErrNodeNotAllowed is returned when an account would be placed on a node
// outside the caller's allocation (a reseller's allowed_node_ids). Callers
// translate this into a 403 so the reseller cannot escape their node
// allocation by pinning an arbitrary node id.
var ErrNodeNotAllowed = errors.New("placer: node not allowed")

// Placer chooses which agent node a new account should land on.
// The historical "auto" SelectItem in the SPA dropdown sent
// `node_id=null`, which the rest of the create flow then relied
// on with no real picker — accounts ended up unplaced and silently
// failing on the first push attempt.
//
// Today's strategy is straightforward: among nodes that are
// active, non-revoked, recently-heartbeating, and below their
// `max_accounts` cap, score by remaining headroom across CPU /
// memory / disk and pick the lightest. Ties broken by node id
// for determinism.
//
// The strategy is deliberately simple — there's no rebalance,
// no node affinity, no plan-to-node tagging. Once those become
// useful we add them as predicate + scoring extensions; this
// scaffold is the floor.
type Placer struct {
	db         *sql.DB
	nodes      *repo.NodeRepo
	health     *repo.NodeHealthRepo
	staleAfter time.Duration
	now        func() time.Time
}

// NewPlacer constructs a placer. `staleAfter` bounds how old a
// heartbeat can be before its node is excluded — a node whose
// agent died 10 minutes ago shouldn't get fresh tenants. Zero
// defaults to 2 minutes (long enough to absorb a transient
// network blip; short enough that a real outage drops the node
// out within one tick).
func NewPlacer(db *sql.DB, staleAfter time.Duration) *Placer {
	if staleAfter <= 0 {
		staleAfter = 2 * time.Minute
	}
	return &Placer{
		db:         db,
		nodes:      repo.NewNodeRepo(db),
		health:     repo.NewNodeHealthRepo(db),
		staleAfter: staleAfter,
		now:        time.Now,
	}
}

// PickNode returns the most-eligible node for a new account. When
// no node clears the predicates, returns ErrNoEligibleNode and
// the caller is expected to 422 the request.
//
// A missing plan selects ordinary hosting. A plan with a dedicated IP only
// lands on a node with a free IPv4 address in its pool.
func (p *Placer) PickNode(ctx context.Context, planID *uuid.UUID) (*models.Node, error) {
	return p.PickNodeAllowed(ctx, planID, nil)
}

// PickNodeAllowed is PickNode restricted to a set of node ids. When `allowed`
// is empty there is no restriction (identical to PickNode); otherwise only
// nodes whose id is in the set are considered. This honours a reseller's
// allowed_node_ids allocation so auto-placement cannot land a tenant on a node
// the reseller may not use. Returns ErrNoEligibleNode when the restriction
// leaves no eligible candidate.
func (p *Placer) PickNodeAllowed(ctx context.Context, planID *uuid.UUID, allowed []uuid.UUID) (*models.Node, error) {
	kind, err := p.nodes.PlanKind(ctx, planID)
	if err != nil {
		return nil, fmt.Errorf("read placement plan: %w", err)
	}
	var allow map[uuid.UUID]bool
	if len(allowed) > 0 {
		allow = make(map[uuid.UUID]bool, len(allowed))
		for _, id := range allowed {
			allow[id] = true
		}
	}
	dedicated, err := planHasDedicatedIP(ctx, p.db, planID)
	if err != nil {
		return nil, err
	}
	ips := repo.NewNodeIPRepo(p.db)
	var candidates []models.Node
	for offset := 0; ; {
		page, total, err := p.nodes.List(ctx, 1000, offset)
		if err != nil {
			return nil, fmt.Errorf("list nodes: %w", err)
		}
		candidates = append(candidates, page...)
		offset += len(page)
		if len(page) == 0 || offset >= total {
			break
		}
	}
	type scored struct {
		node    models.Node
		score   float64
		used    int
		max     int
		hasLoad bool
	}
	var pool []scored
	var exhausted bool
	cutoff := p.now().Add(-p.staleAfter)

	for i := range candidates {
		n := candidates[i]
		if allow != nil && !allow[n.ID] {
			continue
		}
		if !n.Hosts(kind) || !p.eligible(ctx, &n, cutoff) {
			continue
		}
		used, err := p.nodes.AccountCount(ctx, n.ID)
		if err != nil {
			// Skip rather than fail the whole pick on a single
			// per-node count error — a flaky DB read shouldn't
			// strand placement.
			continue
		}
		if n.MaxAccounts > 0 && used >= n.MaxAccounts {
			continue
		}

		if dedicated {
			free, err := ips.HasFree(ctx, n.ID, 4)
			if err != nil {
				return nil, err
			}
			if !free {
				exhausted = true
				continue
			}
		}
		s := scored{node: n, used: used, max: n.MaxAccounts}
		health, err := p.health.Get(ctx, n.ID)
		if err == nil && health != nil && health.CPUPct.Valid {
			// Lower load → higher score. Average free CPU /
			// memory / disk percentages give us a single
			// "headroom" number in [0, 100]; subtract from 100
			// so pickedness sorts naturally with `>`.
			cpuFree := 100 - health.CPUPct.Float64
			memFree := 100 - health.MemPct.Float64
			diskFree := 100 - health.DiskPct.Float64
			s.score = (cpuFree + memFree + diskFree) / 3
			s.hasLoad = true
		} else {
			// No load reported (HostLoad sub-message empty in
			// the heartbeat). Treat as median — the node is up
			// (heartbeat is fresh), we just don't know the load.
			// Better than excluding it.
			s.score = 50
		}

		// Lighter-loaded by account count breaks load-percentage
		// ties: between two nodes both at "30% free CPU", prefer
		// the one with fewer tenants.
		if n.MaxAccounts > 0 {
			s.score += float64(n.MaxAccounts-used) / float64(n.MaxAccounts)
		}

		pool = append(pool, s)
	}

	if len(pool) == 0 {
		if exhausted {
			return nil, fmt.Errorf("%w: %w", ErrNoEligibleNode, ErrNoDedicatedIPAvailable)
		}
		return nil, ErrNoEligibleNode
	}

	// Sort: highest score first; ties broken by node id (string
	// compare on UUID) for determinism.
	sort.SliceStable(pool, func(i, j int) bool {
		if pool[i].score != pool[j].score {
			return pool[i].score > pool[j].score
		}
		return pool[i].node.ID.String() < pool[j].node.ID.String()
	})

	return &pool[0].node, nil
}

// eligible returns true when the node is allowed to host a fresh
// tenant: hosts accounts, active status, not revoked, agent URL
// configured, recently heartbeating. Each excluded node logs at debug level
// inside the caller — silent skips here keep the placer's hot
// path cheap.
func (p *Placer) eligible(ctx context.Context, n *models.Node, freshCutoff time.Time) bool {
	if n.Status != models.NodeStatusActive {
		return false
	}
	if n.RevokedAt != nil {
		return false
	}
	if n.AgentURL == "" {
		return false
	}
	// Heartbeat freshness gate: a node that hasn't checked in
	// recently shouldn't get a fresh tenant — the agent might be
	// dead. node_health row absent → treat as stale (defensive:
	// a brand-new node's heartbeat lands within seconds of
	// bootstrap; the small placement window after registration
	// before the first heartbeat is acceptable to wait for).
	health, err := p.health.Get(ctx, n.ID)
	if err != nil || health == nil {
		return false
	}
	if n.NodeType == models.NodeTypeStatic {
		return staticNodeReady(n, health, freshCutoff)
	}
	if !health.UpdatedAt.After(freshCutoff) {
		return false
	}
	return true
}
