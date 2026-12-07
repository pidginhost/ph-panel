package repo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// NodeMetricRepo stores the periodic host samples the agent reports on
// the event channel. Separate from NodeEventRepo because these are
// telemetry: high volume, short-lived, and never something an operator
// scrolls through in the events feed.
type NodeMetricRepo struct {
	db *sql.DB
}

func NewNodeMetricRepo(db *sql.DB) *NodeMetricRepo {
	return &NodeMetricRepo{db: db}
}

// Insert stores a sample. Returns ok=true when the row was newly
// inserted and ok=false when the same sample was already present, which
// happens when the agent retries a batch the panel already accepted.
func (r *NodeMetricRepo) Insert(ctx context.Context, m *models.NodeMetric) (bool, error) {
	if m == nil {
		return false, errors.New("repo: nil NodeMetric")
	}
	if m.NodeID == uuid.Nil {
		return false, errors.New("repo: NodeMetric.NodeID is required")
	}
	if m.EventID == "" {
		return false, errors.New("repo: NodeMetric.EventID is required")
	}
	if m.MetricType == "" {
		return false, errors.New("repo: NodeMetric.MetricType is required")
	}
	metadata := m.Metadata
	if len(metadata) == 0 {
		metadata = json.RawMessage("{}")
	}
	sampledAt := m.SampledAt
	if sampledAt.IsZero() {
		sampledAt = time.Now()
	}

	result, err := r.db.ExecContext(ctx,
		`INSERT INTO node_metrics (node_id, event_id, metric_type, metric_key, sampled_at, metadata)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (node_id, event_id) DO NOTHING`,
		m.NodeID, m.EventID, m.MetricType, m.MetricKey, sampledAt, []byte(metadata),
	)
	if err != nil {
		return false, fmt.Errorf("insert node_metric: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		// lib/pq reports this reliably; a driver that does not only
		// costs observability, since the ack path is the same either way.
		return true, nil //nolint:nilerr
	}
	return affected > 0, nil
}

// ListLatest returns the newest sample per (node, metric key) for one
// metric type. That is what every consumer wants: the current queue
// depth per node, the current rspamd counters per node, the current
// state of each queued message. History stays in the table for as long
// as retention keeps it, but is never what the admin UI renders.
func (r *NodeMetricRepo) ListLatest(ctx context.Context, metricType string, limit int) ([]models.NodeMetric, error) {
	if metricType == "" {
		return nil, errors.New("repo: metric type is required")
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}

	query := `SELECT DISTINCT ON (node_id, metric_key)
			id, node_id, event_id, metric_type, metric_key, sampled_at, received_at, metadata
		 FROM node_metrics
		 WHERE metric_type = $1
		 ORDER BY node_id, metric_key, id DESC
		 LIMIT $2`
	args := []any{metricType, limit}
	if metricType == models.MetricTypeMailQueueMsg {
		// The reporter emits the aggregate first and then the messages in
		// that scan. ReportEvents aborts the RPC if one of those ordered
		// inserts fails, so the serial id is a stable snapshot boundary
		// even when received_at values are equal or the wall clock moves.
		query = `WITH latest_queue_scan AS (
			SELECT DISTINCT ON (node_id) node_id, id
			FROM node_metrics
			WHERE metric_type = $1 AND metric_key = ''
			ORDER BY node_id, id DESC
		)
		SELECT DISTINCT ON (m.node_id, m.metric_key)
			m.id, m.node_id, m.event_id, m.metric_type, m.metric_key,
			m.sampled_at, m.received_at, m.metadata
		FROM node_metrics m
		JOIN latest_queue_scan q ON q.node_id = m.node_id
		WHERE m.metric_type = $2 AND m.id > q.id
		ORDER BY m.node_id, m.metric_key, m.id DESC
		LIMIT $3`
		args = []any{models.MetricTypeMailQueue, metricType, limit}
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list node_metrics: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []models.NodeMetric
	for rows.Next() {
		var m models.NodeMetric
		var metadata []byte
		if err := rows.Scan(
			&m.ID, &m.NodeID, &m.EventID, &m.MetricType, &m.MetricKey,
			&m.SampledAt, &m.ReceivedAt, &metadata,
		); err != nil {
			return nil, fmt.Errorf("scan node_metric: %w", err)
		}
		m.Metadata = metadata
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate node_metrics: %w", err)
	}
	return out, nil
}

// PruneOlderThan deletes samples received before cutoff and returns how
// many rows went. Server receipt time bounds the table even when an
// agent's wall clock is wrong.
func (r *NodeMetricRepo) PruneOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	result, err := r.db.ExecContext(ctx,
		`DELETE FROM node_metrics WHERE received_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune node_metrics: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pruned node_metrics: %w", err)
	}
	return deleted, nil
}
