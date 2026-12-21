package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// NodeHealthRepo persists each node's latest heartbeat snapshot. The
// table has one row per node; every Upsert replaces the prior snapshot.
type NodeHealthRepo struct {
	db *sql.DB
}

func NewNodeHealthRepo(db *sql.DB) *NodeHealthRepo {
	return &NodeHealthRepo{db: db}
}

// Upsert writes (or overwrites) the health snapshot for h.NodeID. If
// h.ReceivedAt is zero the server clock is used, so callers can leave
// it unset when ingesting from the gRPC handler.
//
// The node_id must already exist in the nodes table — a heartbeat
// from an unknown node indicates a bootstrap/certificate mismatch
// and is surfaced as a foreign-key error rather than silently
// creating a ghost row.
func (r *NodeHealthRepo) Upsert(ctx context.Context, h *models.NodeHealth) error {
	if err := checkNodeHealth(h); err != nil {
		return err
	}
	return upsertNodeHealth(ctx, r.db, h, receivedAt(h))
}

// RecordHeartbeat writes h unless a newer snapshot is already stored. A beat
// that ends a gap, when the node had no heartbeat within staleAfter or the
// agent restarted (its positive uptime went back), wakes the node's parked
// DNS publications in the same transaction. A reconcile pass that judged
// the node offline before this commit still finds the wake after it. A
// beat that gains or loses the DNS cluster capability marks every node for
// a new cluster snapshot, and a restarted agent that reports the
// capability revives the node if it was marked incompatible or its
// snapshot was rejected, both in the same transaction.
//
// It reports the beat as a return only when the gap ends with a previous
// beat received at or after since, the caller's start: an older one means
// the caller was not running, not that the agent was away, and a node's
// first beat has none.
func (r *NodeHealthRepo) RecordHeartbeat(ctx context.Context, h *models.NodeHealth, staleAfter time.Duration, since time.Time) (bool, error) {
	if err := checkNodeHealth(h); err != nil {
		return false, err
	}
	if staleAfter <= 0 {
		return false, fmt.Errorf("repo: stale window must be positive, got %s", staleAfter)
	}
	received := receivedAt(h)
	returned := false
	err := inTx(ctx, r.db, func(tx DBTX) error {
		// A first beat has no row to lock. The placeholder makes concurrent
		// first beats queue on one row, and it counts as stale.
		if _, err := tx.ExecContext(ctx, `INSERT INTO node_health (node_id, received_at) VALUES ($1, '-infinity')
			ON CONFLICT (node_id) DO NOTHING`, h.NodeID); err != nil {
			return fmt.Errorf("upsert node_health: %w", err)
		}
		var stale, seen, older, capable bool
		var uptime int64
		if err := tx.QueryRowContext(ctx, `SELECT received_at < $2::timestamptz - make_interval(secs => $3),
			received_at >= $4::timestamptz, received_at > $2::timestamptz, uptime_seconds, $5 = ANY(capabilities)
			FROM node_health WHERE node_id = $1 FOR UPDATE`, h.NodeID, received, staleAfter.Seconds(), since,
			models.DNSClusterCapability).Scan(&stale, &seen, &older, &uptime, &capable); err != nil {
			return fmt.Errorf("read node_health: %w", err)
		}
		// Requests can acquire the connection and row lock out of arrival
		// order. An older sample must not undo liveness or invent a restart.
		if older {
			return nil
		}
		snapshot := *h
		// A liveness-only beat after a sampler failure also reports zero.
		// Keep the last known uptime until a positive sample can distinguish
		// that failure from a restart, without delaying the liveness update.
		if snapshot.UptimeSeconds <= 0 {
			snapshot.UptimeSeconds = uptime
		}
		if err := upsertNodeHealth(ctx, tx, &snapshot, received); err != nil {
			return err
		}
		// The capability decides whether publishers pull from the node as a
		// zone primary.
		if capable != slices.Contains(snapshot.Capabilities, models.DNSClusterCapability) {
			if err := MarkDNSClusterAllDirty(ctx, tx); err != nil {
				return err
			}
		}
		restarted := snapshot.UptimeSeconds < uptime
		if restarted {
			// The version that parked a node may come from a heartbeat sent
			// before the agent that answered was swapped in, so a restart
			// alone is reason to try the node again.
			if _, err := tx.ExecContext(ctx, reviveDNSClusterNodes+` AND s.node_id = $2`+reviveDNSClusterMark,
				models.DNSClusterCapability, h.NodeID); err != nil {
				return fmt.Errorf("revive DNS cluster node %s: %w", h.NodeID, err)
			}
		}
		gap := stale || restarted
		returned = gap && seen
		if !gap {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO dns_zone_publication_wakes (kind, node_id) VALUES ('primary', $1)`, h.NodeID); err != nil {
			return fmt.Errorf("wake DNS publications of node %s: %w", h.NodeID, err)
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return returned, nil
}

func checkNodeHealth(h *models.NodeHealth) error {
	if h == nil {
		return errors.New("repo: nil NodeHealth")
	}
	if h.NodeID == uuid.Nil {
		return errors.New("repo: NodeHealth.NodeID is required")
	}
	return nil
}

func receivedAt(h *models.NodeHealth) time.Time {
	if h.ReceivedAt.IsZero() {
		return time.Now()
	}
	return h.ReceivedAt
}

func upsertNodeHealth(ctx context.Context, q DBTX, h *models.NodeHealth, received time.Time) error {
	var raw []byte
	var observed *time.Time
	if len(h.Storage) > 0 {
		data, err := json.Marshal(h.Storage)
		if err != nil {
			return fmt.Errorf("encode storage: %w", err)
		}
		raw = data
		observed = &received
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO node_health
			(node_id, received_at, agent_sent_at, agent_version, build_hash, uptime_seconds, tenant_count,
			 cpu_pct, mem_pct, disk_pct, cpu_count, mem_total_bytes, disk_total_bytes, capabilities, static_storage, storage_observed_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, NOW())
		 ON CONFLICT (node_id) DO UPDATE SET
			received_at      = EXCLUDED.received_at,
			agent_sent_at    = EXCLUDED.agent_sent_at,
			agent_version    = EXCLUDED.agent_version,
			build_hash       = EXCLUDED.build_hash,
			uptime_seconds   = EXCLUDED.uptime_seconds,
			tenant_count     = EXCLUDED.tenant_count,
			cpu_pct          = EXCLUDED.cpu_pct,
			mem_pct          = EXCLUDED.mem_pct,
			disk_pct         = EXCLUDED.disk_pct,
			cpu_count        = EXCLUDED.cpu_count,
			mem_total_bytes  = EXCLUDED.mem_total_bytes,
			disk_total_bytes = EXCLUDED.disk_total_bytes,
			capabilities     = EXCLUDED.capabilities,
			static_storage = COALESCE(EXCLUDED.static_storage, node_health.static_storage),
			storage_observed_at = COALESCE(EXCLUDED.storage_observed_at, node_health.storage_observed_at),
			updated_at       = NOW()`,
		h.NodeID, received, h.AgentSentAt, h.AgentVersion, h.BuildHash, h.UptimeSeconds, h.TenantCount,
		h.CPUPct, h.MemPct, h.DiskPct, h.CPUCount, h.MemTotalBytes, h.DiskTotalBytes,
		pq.Array(nonNilStrings(h.Capabilities)), raw, observed,
	)
	if err != nil {
		return fmt.Errorf("upsert node_health: %w", err)
	}
	return nil
}

// HeartbeatSummary includes the time of the last valid storage reading.
// Liveness-only beats update ReceivedAt without resetting pressure alerts.
type HeartbeatSummary struct {
	Storage           []models.StorageVolume
	StorageObservedAt *time.Time
	ReceivedAt        time.Time
	StaticProfile     bool
}

// LastHeartbeats reads all nodes in one query for the alert evaluator.
// A node that has never checked in has no entry.
func (r *NodeHealthRepo) LastHeartbeats(ctx context.Context) (map[uuid.UUID]HeartbeatSummary, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT node_id, received_at, COALESCE($1=ANY(capabilities),false), static_storage, storage_observed_at FROM node_health`, models.StaticProfileCapability)
	if err != nil {
		return nil, fmt.Errorf("list node heartbeats: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	out := make(map[uuid.UUID]HeartbeatSummary)
	for rows.Next() {
		var nodeID uuid.UUID
		var received HeartbeatSummary
		var raw []byte
		if err := rows.Scan(&nodeID, &received.ReceivedAt, &received.StaticProfile, &raw, &received.StorageObservedAt); err != nil {
			return nil, fmt.Errorf("scan node heartbeat: %w", err)
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &received.Storage); err != nil {
				return nil, fmt.Errorf("read heartbeat storage: %w", err)
			}
		}
		out[nodeID] = received
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list node heartbeats: %w", err)
	}
	return out, nil
}

// Capabilities returns the capability tokens of nodeID's last heartbeat,
// nil when the node has none.
func (r *NodeHealthRepo) Capabilities(ctx context.Context, nodeID uuid.UUID) ([]string, error) {
	h, err := r.Get(ctx, nodeID)
	if err != nil || h == nil {
		return nil, err
	}
	return h.Capabilities, nil
}

// Get returns the latest heartbeat snapshot for nodeID, or (nil, nil)
// if the node has never checked in.
func (r *NodeHealthRepo) Get(ctx context.Context, nodeID uuid.UUID) (*models.NodeHealth, error) {
	return r.GetTx(ctx, r.db, nodeID)
}

// GetTx is Get through q.
func (r *NodeHealthRepo) GetTx(ctx context.Context, q DBTX, nodeID uuid.UUID) (*models.NodeHealth, error) {
	row := q.QueryRowContext(ctx,
		`SELECT node_id, received_at, agent_sent_at, agent_version, build_hash,
			uptime_seconds, tenant_count,
			cpu_pct, mem_pct, disk_pct, cpu_count, mem_total_bytes, disk_total_bytes,
			capabilities, static_storage, storage_observed_at, updated_at
		 FROM node_health WHERE node_id = $1`,
		nodeID,
	)
	h := &models.NodeHealth{}
	var raw []byte
	err := row.Scan(
		&h.NodeID, &h.ReceivedAt, &h.AgentSentAt, &h.AgentVersion, &h.BuildHash,
		&h.UptimeSeconds, &h.TenantCount,
		&h.CPUPct, &h.MemPct, &h.DiskPct, &h.CPUCount, &h.MemTotalBytes, &h.DiskTotalBytes,
		pq.Array(&h.Capabilities), &raw, &h.StorageObservedAt, &h.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get node_health: %w", err)
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &h.Storage); err != nil {
			return nil, fmt.Errorf("read node storage: %w", err)
		}
	}
	return h, nil
}

// IsFresh returns true when the node's last heartbeat is within window
// of now. A never-seen node (no row) is not fresh. window must be
// positive; callers passing zero or negative get an error because that
// would silently treat every node as offline.
func (r *NodeHealthRepo) IsFresh(ctx context.Context, nodeID uuid.UUID, window time.Duration) (bool, error) {
	if window <= 0 {
		return false, fmt.Errorf("repo: window must be positive, got %s", window)
	}
	h, err := r.Get(ctx, nodeID)
	if err != nil {
		return false, err
	}
	if h == nil {
		return false, nil
	}
	return !h.IsStale(time.Now(), window), nil
}

// Delete removes a node's health row. Called when a node is removed
// from the fleet so the health table does not accumulate orphan rows
// (the FK CASCADE covers node deletion but callers may want explicit
// cleanup without touching nodes — for example, during re-bootstrap).
func (r *NodeHealthRepo) Delete(ctx context.Context, nodeID uuid.UUID) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM node_health WHERE node_id = $1`, nodeID)
	if err != nil {
		return fmt.Errorf("delete node_health: %w", err)
	}
	return nil
}
