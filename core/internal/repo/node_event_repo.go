package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// NodeEventRepo is the append-only log of runtime events reported by
// agents. (node_id, event_id) is unique at the DB level so agent
// retries of an in-flight batch are deduplicated server-side.
type NodeEventRepo struct {
	db *sql.DB
}

func NewNodeEventRepo(db *sql.DB) *NodeEventRepo {
	return &NodeEventRepo{db: db}
}

// Insert stores an event. Returns ok=true when the row was newly
// inserted, ok=false when (node_id, event_id) already existed — in
// both cases the event is considered "handled" from the agent's
// perspective and will be acknowledged in the ReportEventsResponse.
// Errors only surface for transport/DB failures that warrant retry.
func (r *NodeEventRepo) Insert(ctx context.Context, e *models.NodeEvent) (bool, error) {
	if e == nil {
		return false, errors.New("repo: nil NodeEvent")
	}
	if e.NodeID == uuid.Nil {
		return false, errors.New("repo: NodeEvent.NodeID is required")
	}
	if e.EventID == "" {
		return false, errors.New("repo: NodeEvent.EventID is required")
	}
	if e.EventType == "" {
		return false, errors.New("repo: NodeEvent.EventType is required")
	}
	severity := e.Severity
	if severity == "" {
		severity = models.EventSeverityInfo
	}
	metadata := e.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage("{}")
	}
	occurred := e.OccurredAt
	if occurred.IsZero() {
		occurred = time.Now()
	}

	result, err := r.db.ExecContext(ctx,
		`INSERT INTO node_events
			(node_id, event_id, event_type, severity, resource_type, resource_id, message, metadata, occurred_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (node_id, event_id) DO NOTHING`,
		e.NodeID, e.EventID, e.EventType, severity,
		e.ResourceType, e.ResourceID, e.Message, []byte(metadata), occurred,
	)
	if err != nil {
		return false, fmt.Errorf("insert node_event: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		// Some drivers don't support RowsAffected reliably, but lib/pq
		// does. Treat a failure to read it as "probably inserted" —
		// the ack path is the same either way so this only affects
		// observability.
		return true, nil //nolint:nilerr
	}
	return affected > 0, nil
}

// RecordScanEvent stores an event produced by the panel's orphan scan. Scan
// event ids are deterministic per finding, so a repeat of an unresolved
// finding is a no-op. A finding whose row was resolved earlier -- by an
// operator or by a scan that no longer saw it -- is reopened with fresh
// timestamps instead, because the drift is back and must show up again.
func (r *NodeEventRepo) RecordScanEvent(ctx context.Context, e *models.NodeEvent) error {
	if e == nil {
		return errors.New("repo: nil NodeEvent")
	}
	if e.NodeID == uuid.Nil || e.EventID == "" || e.EventType == "" {
		return errors.New("repo: NodeEvent.NodeID, EventID and EventType are required")
	}
	metadata := e.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage("{}")
	}
	occurred := e.OccurredAt
	if occurred.IsZero() {
		occurred = time.Now()
	}
	severity := e.Severity
	if severity == "" {
		severity = models.EventSeverityInfo
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO node_events
			(node_id, event_id, event_type, severity, resource_type, resource_id, message, metadata, occurred_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (node_id, event_id) DO UPDATE
		    SET resolved_at = NULL,
		        occurred_at = EXCLUDED.occurred_at,
		        received_at = NOW(),
		        severity = EXCLUDED.severity,
		        message = EXCLUDED.message,
		        metadata = EXCLUDED.metadata
		  WHERE node_events.resolved_at IS NOT NULL`,
		e.NodeID, e.EventID, e.EventType, severity,
		e.ResourceType, e.ResourceID, e.Message, []byte(metadata), occurred,
	)
	if err != nil {
		return fmt.Errorf("record scan event: %w", err)
	}
	return nil
}

// DriftKey names one orphan-scan finding: the event type and the resource
// it is about, including the tenant the finding was scoped to.
type DriftKey struct {
	EventType    string
	TenantID     string
	ResourceType string
	ResourceID   string
}

// ScanStartedAt reads the event store's clock before either scan inventory.
// Comparing received_at with the panel host's time would resolve new findings
// prematurely whenever the panel clock runs ahead of the database clock.
func (r *NodeEventRepo) ScanStartedAt(ctx context.Context) (time.Time, error) {
	var startedAt time.Time
	if err := r.db.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&startedAt); err != nil {
		return time.Time{}, fmt.Errorf("read scan event cutoff: %w", err)
	}
	return startedAt, nil
}

// ResolveDriftExcept stamps resolved_at on every unresolved orphan_detected
// / resource_missing row of nodeID received before startedAt whose finding
// is not in current. Newer arrivals cannot be resolved from this scan's
// inventories, even if the agent's occurred_at timestamp is older.
func (r *NodeEventRepo) ResolveDriftExcept(ctx context.Context, nodeID uuid.UUID, current []DriftKey, startedAt time.Time) (int64, error) {
	if nodeID == uuid.Nil {
		return 0, errors.New("repo: nodeID required")
	}
	eventTypes := make([]string, len(current))
	tenants := make([]string, len(current))
	resourceTypes := make([]string, len(current))
	resourceIDs := make([]string, len(current))
	for i, k := range current {
		eventTypes[i] = k.EventType
		tenants[i] = k.TenantID
		resourceTypes[i] = k.ResourceType
		resourceIDs[i] = k.ResourceID
	}
	result, err := r.db.ExecContext(ctx,
		`UPDATE node_events e
		    SET resolved_at = NOW()
		  WHERE e.node_id = $1
		    AND e.resolved_at IS NULL
		    AND e.received_at <= $6
		    AND e.event_type IN ('orphan_detected', 'resource_missing')
		    AND NOT EXISTS (
		      SELECT 1
		        FROM unnest($2::text[], $3::text[], $4::text[], $5::text[])
		             AS k(event_type, tenant_id, resource_type, resource_id)
		       WHERE k.event_type = e.event_type
		         AND k.tenant_id = COALESCE(e.metadata->>'tenant_id', '')
		         AND k.resource_type = e.resource_type
		         AND k.resource_id = e.resource_id
		    )`,
		nodeID, pq.Array(eventTypes), pq.Array(tenants), pq.Array(resourceTypes), pq.Array(resourceIDs), startedAt,
	)
	if err != nil {
		return 0, fmt.Errorf("resolve stale drift for node %s: %w", nodeID, err)
	}
	resolved, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count resolved drift for node %s: %w", nodeID, err)
	}
	return resolved, nil
}

// ListByNode returns the most recent events for nodeID, newest first,
// capped at limit. Used by the admin UI's per-node activity feed.
func (r *NodeEventRepo) ListByNode(ctx context.Context, nodeID uuid.UUID, limit int) ([]models.NodeEvent, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT id, node_id, event_id, event_type, severity, resource_type, resource_id,
			message, metadata, occurred_at, received_at, resolved_at
		 FROM node_events
		 WHERE node_id = $1
		 ORDER BY received_at DESC
		 LIMIT $2`,
		nodeID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("list node_events: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.NodeEvent
	for rows.Next() {
		var e models.NodeEvent
		var metadata []byte
		if err := rows.Scan(
			&e.ID, &e.NodeID, &e.EventID, &e.EventType, &e.Severity,
			&e.ResourceType, &e.ResourceID, &e.Message, &metadata,
			&e.OccurredAt, &e.ReceivedAt, &e.ResolvedAt,
		); err != nil {
			return nil, fmt.Errorf("scan node_event: %w", err)
		}
		e.Metadata = metadata
		out = append(out, e)
	}
	return out, rows.Err()
}

// EventFilter narrows the node_events feed the admin UI renders.
// Every field is optional — zero-value means "do not filter on this
// dimension". When all fields are zero the result is the most recent
// events across the whole fleet, newest first. Limit defaults to 100
// and is capped at 1_000 so a careless client can't pull the whole
// log in a single request.
type EventFilter struct {
	NodeID       uuid.UUID
	EventType    string
	Severity     string
	ResourceType string
	ResourceID   string
	Since        time.Time
	Until        time.Time
	Limit        int
	Offset       int

	// UnresolvedOnly restricts results to rows where resolved_at IS
	// NULL. Used by the drift-and-orphans UI so resolved orphans drop
	// out of the actionable feed without having to delete the row.
	UnresolvedOnly bool

	// HideRoutine drops the info-severity events a converged fleet emits
	// continuously. They are worth keeping for a drill-down but they
	// bury the rows an operator opened the page to find, so the admin
	// events feed hides them unless asked.
	HideRoutine bool
}

// routineEventTypes are the info-severity event types a healthy node
// emits on a schedule. A warn or error of the same type is never
// routine, so the filter is on the pair, not the type alone.
var routineEventTypes = []string{
	"drift_fixed",
	"service_up",
	"cert_renewal_started",
	"agent_update_started",
	"runtime_progress",
	// Telemetry goes to node_metrics now, but every panel upgraded from
	// before that split still holds weeks of these rows, and they
	// outnumber everything else in the feed until retention clears them.
	"tenant_usage",
	"mailbox_usage",
	"mail_queue_metrics",
	"rspamd_metrics",
	"mail_queue_message",
}

// ListFiltered returns events matching the filter, newest first, plus
// the total row count matching the filter (unbounded by limit/offset)
// for pagination. Indexed columns (node_id, event_type, severity,
// received_at) carry the filter predicates; unindexed combinations
// (resource_type/resource_id) still run but are rare enough that a
// dedicated composite index would be overkill at fleet scale today.
func (r *NodeEventRepo) ListFiltered(ctx context.Context, f EventFilter) ([]models.NodeEvent, int, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	if f.Offset < 0 {
		f.Offset = 0
	}

	// Build the WHERE clause once and reuse it for both the count and
	// the list query so they cannot drift.
	var where []string
	var args []interface{}
	if f.NodeID != uuid.Nil {
		where = append(where, fmt.Sprintf("node_id = $%d", len(args)+1))
		args = append(args, f.NodeID)
	}
	if f.EventType != "" {
		where = append(where, fmt.Sprintf("event_type = $%d", len(args)+1))
		args = append(args, f.EventType)
	}
	if f.Severity != "" {
		where = append(where, fmt.Sprintf("severity = $%d", len(args)+1))
		args = append(args, f.Severity)
	}
	if f.ResourceType != "" {
		where = append(where, fmt.Sprintf("resource_type = $%d", len(args)+1))
		args = append(args, f.ResourceType)
	}
	if f.ResourceID != "" {
		where = append(where, fmt.Sprintf("resource_id = $%d", len(args)+1))
		args = append(args, f.ResourceID)
	}
	if !f.Since.IsZero() {
		where = append(where, fmt.Sprintf("received_at >= $%d", len(args)+1))
		args = append(args, f.Since)
	}
	if !f.Until.IsZero() {
		where = append(where, fmt.Sprintf("received_at < $%d", len(args)+1))
		args = append(args, f.Until)
	}
	if f.UnresolvedOnly {
		where = append(where, "resolved_at IS NULL")
	}
	if f.HideRoutine {
		where = append(where, fmt.Sprintf(
			"NOT (severity = '%s' AND event_type = ANY($%d))", models.EventSeverityInfo, len(args)+1))
		args = append(args, pq.Array(routineEventTypes))
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := r.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM node_events"+clause, args...,
	).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count node_events: %w", err)
	}

	// `clause` is a concatenation of "col = $N AND …" fragments built
	// from integer positions; no caller-supplied string ever enters
	// the query text. Values travel through `args` and are
	// parameterised by the driver. G202 is satisfied.
	query := `SELECT id, node_id, event_id, event_type, severity, resource_type, resource_id,
			message, metadata, occurred_at, received_at, resolved_at
		 FROM node_events` + clause + // #nosec G202 -- positional placeholders, no user data in query text
		fmt.Sprintf(" ORDER BY received_at DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)
	args = append(args, limit, f.Offset)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list node_events: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.NodeEvent
	for rows.Next() {
		var e models.NodeEvent
		var metadata []byte
		if err := rows.Scan(
			&e.ID, &e.NodeID, &e.EventID, &e.EventType, &e.Severity,
			&e.ResourceType, &e.ResourceID, &e.Message, &metadata,
			&e.OccurredAt, &e.ReceivedAt, &e.ResolvedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan node_event: %w", err)
		}
		e.Metadata = metadata
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// ResolveByResource stamps resolved_at = NOW() on every unresolved
// orphan_detected / resource_missing row matching (node_id,
// resource_type, resource_id). Idempotent: rows already resolved
// keep their original timestamp. Used by the orphan adopt + delete
// handlers so a successful resolution drops the row out of the
// drift-and-orphans feed.
//
// Scoped to the orphan event vocabulary on purpose — we never want
// an operator action to silently mark an unrelated event resolved.
func (r *NodeEventRepo) ResolveByResource(ctx context.Context, nodeID uuid.UUID, resourceType, resourceID string) error {
	if nodeID == uuid.Nil {
		return errors.New("repo: nodeID required")
	}
	if resourceType == "" || resourceID == "" {
		return errors.New("repo: resourceType and resourceID required")
	}
	_, err := r.db.ExecContext(ctx,
		`UPDATE node_events
		 SET resolved_at = NOW()
		 WHERE node_id = $1
		   AND resource_type = $2
		   AND resource_id = $3
		   AND resolved_at IS NULL
		   AND event_type IN ('orphan_detected', 'resource_missing')`,
		nodeID, resourceType, resourceID)
	if err != nil {
		return fmt.Errorf("resolve node_events: %w", err)
	}
	return nil
}

// HasUnresolvedOrphanDetected reports whether the drift scanner has an
// outstanding agent-side orphan row for the exact node, tenant, and resource.
// Delete handlers use this as the server-side counterpart to the UI feed:
// clients are not allowed to manufacture an orphan action by POSTing a body
// that did not come from an unresolved orphan_detected event.
func (r *NodeEventRepo) HasUnresolvedOrphanDetected(ctx context.Context, nodeID uuid.UUID, tenantID, resourceType, resourceID string) (bool, error) {
	if nodeID == uuid.Nil {
		return false, errors.New("repo: nodeID required")
	}
	if tenantID == "" || resourceType == "" || resourceID == "" {
		return false, errors.New("repo: tenantID, resourceType and resourceID required")
	}
	var exists bool
	err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS (
		   SELECT 1
		     FROM node_events
		    WHERE node_id = $1
		      AND event_type = 'orphan_detected'
		      AND resource_type = $2
		      AND resource_id = $3
		      AND metadata->>'tenant_id' = $4
		      AND resolved_at IS NULL
		    LIMIT 1
		)`,
		nodeID, resourceType, resourceID, tenantID,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("lookup unresolved orphan_detected: %w", err)
	}
	return exists, nil
}

// CountByType returns the number of events of the given type received
// from nodeID since the given instant. Used by the orphan job and UI
// drill-downs; a simple COUNT is cheaper than pulling full rows and
// filtering in application code.
func (r *NodeEventRepo) CountByType(ctx context.Context, nodeID uuid.UUID, eventType string, since time.Time) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM node_events
		 WHERE node_id = $1 AND event_type = $2 AND received_at >= $3`,
		nodeID, eventType, since,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count node_events: %w", err)
	}
	return n, nil
}

// EventRetention is how long each severity tier is kept in node_events.
// The tiers differ because the rows are used differently: info is
// telemetry an operator skims for a day or two, warn and error are what
// an incident review reads back weeks later. A zero window disables
// pruning for that tier.
type EventRetention struct {
	Info  time.Duration
	Warn  time.Duration
	Error time.Duration
}

// PruneByRetention deletes events past their tier's window and returns
// how many rows went.
//
// Unresolved orphan_detected / resource_missing rows are never pruned:
// they are outstanding work the drift-and-orphans UI still lists, not
// history, and deleting one on a timer would silently drop a task.
// Once resolved they age out like anything else.
//
// The newest row of each state pair is kept until the longest tier has
// passed for every row of that key, or indefinitely if a tier is disabled.
// The alert rules (alerts.EventAdapter) read that row as the
// current state of a service, certificate bundle, tenant runtime or DNS
// zone, keyed the same way as here. Pruning an info recovery on its 14-day
// tier while the older error survived 180 days would make the failure
// current again and re-fire its alert.
func (r *NodeEventRepo) PruneByRetention(ctx context.Context, now time.Time, retention EventRetention) (int64, error) {
	cutoff := func(window time.Duration) time.Time {
		if window <= 0 {
			// A disabled tier keeps everything: no row is older than the
			// zero time.
			return time.Time{}
		}
		return now.Add(-window)
	}
	stateCutoff := cutoff(max(retention.Info, retention.Warn, retention.Error))
	if retention.Info <= 0 || retention.Warn <= 0 || retention.Error <= 0 {
		stateCutoff = time.Time{}
	}

	result, err := r.db.ExecContext(ctx,
		`WITH state_event(event_type, family) AS (
		     VALUES ('service_up', 'service'), ('service_down', 'service'),
		            ('cert_renewed', 'cert_renewal'), ('cert_renewal_failed', 'cert_renewal'),
		            ('runtime_degraded', 'runtime'), ('runtime_recovered', 'runtime'),
		            ('dns_zone_expiring', 'dns_zone'), ('dns_zone_ok', 'dns_zone')
		 ), current_state AS (
		     SELECT DISTINCT ON (e.node_id, s.family, k.state_key) e.id,
		            MAX(e.received_at) OVER (PARTITION BY e.node_id, s.family, k.state_key) AS latest_received
		       FROM node_events e
		       JOIN state_event s ON s.event_type = e.event_type
		      CROSS JOIN LATERAL (
		            SELECT CASE s.family WHEN 'cert_renewal' THEN e.metadata->>'bundle_id'
		                                 ELSE e.resource_id END AS state_key) k
		      WHERE COALESCE(k.state_key, '') <> ''
		      ORDER BY e.node_id, s.family, k.state_key, e.occurred_at DESC, e.event_id DESC
		 )
		 DELETE FROM node_events
		  WHERE ((severity = 'error' AND received_at < $1)
		      OR (severity = 'warn' AND received_at < $2)
		      OR (severity NOT IN ('error', 'warn') AND received_at < $3))
		    AND NOT (resolved_at IS NULL
		             AND event_type IN ('orphan_detected', 'resource_missing'))
		    AND id NOT IN (SELECT id FROM current_state WHERE latest_received >= $4)`,
		cutoff(retention.Error), cutoff(retention.Warn), cutoff(retention.Info),
		stateCutoff,
	)
	if err != nil {
		return 0, fmt.Errorf("prune node_events: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pruned node_events: %w", err)
	}
	return deleted, nil
}
