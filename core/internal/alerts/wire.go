package alerts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// DefaultRules returns the rule set: cert_expiring (7d threshold),
// service_down (1h threshold), orphan_unresolved (24h threshold),
// cert_renewal_failed (1h threshold), runtime_down, dns_zone_expiring,
// node_offline (5m threshold), static profile and storage checks,
// csm_finding, and the DNS cluster rules
// (missing copies, lagging or unknown copies after 15m, apply failed or
// blocked after one 5m health poll, health poller stalled for 15m).
func DefaultRules(nodes NodeReader, pki PKIReader, events EventReader, csm CSMFindingReader, dnsCluster DNSClusterReader, docsBaseURL string) []Rule {
	return []Rule{
		&CertExpiringRule{Nodes: nodes, PKI: pki, Threshold: 7 * 24 * time.Hour},
		&ServiceDownRule{Events: events, Threshold: time.Hour, DocsBaseURL: docsBaseURL},
		&OrphanUnresolvedRule{Events: events, Threshold: 24 * time.Hour},
		&CertRenewalFailedRule{Events: events, Threshold: time.Hour},
		&RuntimeDownRule{Events: events},
		&DNSZoneExpiringRule{Events: events},
		&NodeOfflineRule{Nodes: nodes, Threshold: 5 * time.Minute},
		&StaticProfileRule{Nodes: nodes},
		&StaticStorageRule{Nodes: nodes},
		&CSMFindingRule{Findings: csm},
		&DNSClusterZoneMissingRule{Health: dnsCluster},
		&DNSClusterZoneLagRule{Health: dnsCluster, Threshold: 15 * time.Minute},
		&DNSClusterZoneUnknownRule{Health: dnsCluster, After: 15 * time.Minute},
		&DNSClusterApplyFailedRule{Health: dnsCluster, After: DNSClusterAlertAfter},
		&DNSClusterBlockedRule{Health: dnsCluster, After: DNSClusterAlertAfter},
		&DNSClusterHealthStaleRule{Health: dnsCluster, After: 15 * time.Minute},
	}
}

// DNSClusterAlertAfter is how long a node-level DNS cluster problem must
// last before it alerts: one health poll interval.
const DNSClusterAlertAfter = 5 * time.Minute

// PKIAdapter wraps repo.PKIRepo behind the narrow PKIReader the
// CertExpiringRule needs. The rule does not care about the encrypted
// private key — only the validity window — so the adapter exposes
// just that.
type PKIAdapter struct {
	repo *repo.PKIRepo
}

// NewPKIAdapter returns a PKIReader. Pass nil to disable panel-cert
// evaluation (e.g. HTTP-only deployments).
func NewPKIAdapter(r *repo.PKIRepo) *PKIAdapter {
	return &PKIAdapter{repo: r}
}

func (a *PKIAdapter) PanelCertExpiry(ctx context.Context) (time.Time, error) {
	if a == nil || a.repo == nil {
		return time.Time{}, ErrPKINotConfigured
	}
	pki, err := a.repo.Load(ctx, models.PKIKindPanelCert)
	if err != nil {
		if errors.Is(err, repo.ErrPKINotFound) {
			return time.Time{}, ErrPKINotConfigured
		}
		return time.Time{}, err
	}
	return pki.NotAfter, nil
}

// NodeAdapter wraps repo.NodeRepo and repo.NodeHealthRepo behind
// NodeReader. Returns active, non-revoked nodes — revoked agents are
// deliberately excluded so an already-revoked cert does not trigger a
// "cert expiring" alert, and a revoked node is not reported offline.
type NodeAdapter struct {
	repo   *repo.NodeRepo
	health *repo.NodeHealthRepo
}

func NewNodeAdapter(r *repo.NodeRepo, health *repo.NodeHealthRepo) *NodeAdapter {
	return &NodeAdapter{repo: r, health: health}
}

func (a *NodeAdapter) ListActiveNodesForAlerts(ctx context.Context) ([]NodeRow, error) {
	all, _, err := a.repo.List(ctx, 10_000, 0)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	heartbeats, err := a.health.LastHeartbeats(ctx)
	if err != nil {
		return nil, fmt.Errorf("list node heartbeats: %w", err)
	}
	out := make([]NodeRow, 0, len(all))
	for _, n := range all {
		if n.Status != models.NodeStatusActive {
			continue
		}
		if n.RevokedAt != nil {
			continue
		}
		row := NodeRow{
			ID:                n.ID,
			Name:              n.Name,
			AgentCertNotAfter: n.AgentCertNotAfter,
		}
		if seen, ok := heartbeats[n.ID]; ok {
			row.LastHeartbeatAt = &seen.ReceivedAt
			row.Static = n.NodeType == models.NodeTypeStatic
			row.StaticProfile = seen.StaticProfile
			row.Storage = seen.Storage
			row.StorageObservedAt = seen.StorageObservedAt
		}
		out = append(out, row)
	}
	return out, nil
}

// EventAdapter executes the alert-specific queries against the
// node_events table: the latest event of each state pair per (node,
// resource), and unresolved orphan_detected rows older than a cutoff.
// The queries are colocated here because they are alerts-specific —
// pushing them into NodeEventRepo would couple the repo to one
// consumer's read pattern. NodeEventRepo.PruneByRetention keeps the
// newest row of each pair, keyed the same way, so these reads never see
// a superseded failure as current. The fixed-width outbox sequence in
// event_id breaks timestamp ties, including on out-of-order delivery.
type EventAdapter struct {
	db *sql.DB
}

// NewEventAdapter wraps a *sql.DB for the alerts evaluator's two
// custom queries. Tests substitute at the EventReader interface level
// rather than at this adapter.
func NewEventAdapter(db *sql.DB) *EventAdapter {
	return &EventAdapter{db: db}
}

// LatestServiceState returns one row per (node_id, resource_id) pair
// with the most recent service_up / service_down event. resource_id
// holds the service name (e.g. "nginx", "postfix") in the agent's
// vocabulary.
func (a *EventAdapter) LatestServiceState(ctx context.Context) ([]ServiceStateRow, error) {
	rows, err := a.db.QueryContext(ctx,
		`SELECT DISTINCT ON (node_id, resource_id)
		    node_id, resource_id, event_type, occurred_at, message
		 FROM node_events
		 WHERE event_type IN ('service_up', 'service_down')
		   AND resource_id <> ''
		 ORDER BY node_id, resource_id, occurred_at DESC, event_id DESC`)
	if err != nil {
		return nil, fmt.Errorf("query latest service state: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []ServiceStateRow
	for rows.Next() {
		var r ServiceStateRow
		if err := rows.Scan(&r.NodeID, &r.ServiceName, &r.EventType, &r.OccurredAt, &r.Message); err != nil {
			return nil, fmt.Errorf("scan service state: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestResourceState returns one row per (node_id, resource_id) with the
// most recent event among eventTypes, one state pair such as
// runtime_degraded / runtime_recovered. resource_id is the tenant id for
// runtime events and the zone name for DNS zone events.
func (a *EventAdapter) LatestResourceState(ctx context.Context, eventTypes []string) ([]ResourceStateRow, error) {
	rows, err := a.db.QueryContext(ctx,
		`SELECT DISTINCT ON (node_id, resource_id)
		    node_id, resource_id, event_type, occurred_at, message
		 FROM node_events
		 WHERE event_type = ANY($1)
		   AND resource_id <> ''
		 ORDER BY node_id, resource_id, occurred_at DESC, event_id DESC`, pq.Array(eventTypes))
	if err != nil {
		return nil, fmt.Errorf("query latest resource state: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []ResourceStateRow
	for rows.Next() {
		var r ResourceStateRow
		if err := rows.Scan(&r.NodeID, &r.ResourceID, &r.EventType, &r.OccurredAt, &r.Message); err != nil {
			return nil, fmt.Errorf("scan resource state: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestCertRenewalState returns one row per (node_id, bundle_id) pair
// with the most recent cert_renewal_failed / cert_renewed event for it.
// bundle_id, domains, and consecutive_failures live in metadata JSONB
// (the agent's renewer emits them on every event); rows missing
// bundle_id are excluded since the rule keys facts by bundle.
//
// We DO NOT filter by occurred_at on the SQL side — the rule's
// threshold check happens in Go so the same query feeds both real-time
// alerts and any future "show all renewal history" view without
// duplicating the SQL.
func (a *EventAdapter) LatestCertRenewalState(ctx context.Context) ([]CertRenewalRow, error) {
	rows, err := a.db.QueryContext(ctx,
		`SELECT DISTINCT ON (node_id, metadata->>'bundle_id')
		    node_id,
		    COALESCE(metadata->>'bundle_id', '') AS bundle_id,
		    COALESCE(metadata->>'domains', '')   AS domains,
		    COALESCE((metadata->>'consecutive_failures')::int, 0) AS consecutive_failures,
		    event_type, severity, occurred_at, message
		 FROM node_events
		 WHERE event_type IN ('cert_renewal_failed', 'cert_renewed')
		   AND metadata->>'bundle_id' IS NOT NULL
		   AND metadata->>'bundle_id' <> ''
		 ORDER BY node_id, metadata->>'bundle_id', occurred_at DESC, event_id DESC`)
	if err != nil {
		return nil, fmt.Errorf("query latest cert renewal state: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []CertRenewalRow
	for rows.Next() {
		var r CertRenewalRow
		if err := rows.Scan(&r.NodeID, &r.BundleID, &r.Domains, &r.ConsecutiveFailures,
			&r.EventType, &r.Severity, &r.OccurredAt, &r.Message); err != nil {
			return nil, fmt.Errorf("scan cert renewal row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UnresolvedOrphansBefore returns orphan_detected rows whose
// resolved_at IS NULL and occurred_at < before. tenant_id is parsed
// out of the JSONB metadata for inclusion in the alert payload.
func (a *EventAdapter) UnresolvedOrphansBefore(ctx context.Context, before time.Time) ([]OrphanRow, error) {
	rows, err := a.db.QueryContext(ctx,
		`SELECT node_id, resource_type, resource_id, occurred_at, message,
		        COALESCE(metadata->>'tenant_id', '')
		 FROM node_events
		 WHERE event_type = 'orphan_detected'
		   AND resolved_at IS NULL
		   AND occurred_at < $1
		 ORDER BY occurred_at DESC`, before)
	if err != nil {
		return nil, fmt.Errorf("query unresolved orphans: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	var out []OrphanRow
	for rows.Next() {
		var r OrphanRow
		if err := rows.Scan(&r.NodeID, &r.ResourceType, &r.ResourceID, &r.OccurredAt, &r.Message, &r.TenantID); err != nil {
			return nil, fmt.Errorf("scan orphan row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DNSClusterAdapter reads the DNS cluster health tables for the cluster
// rules.
type DNSClusterAdapter struct {
	db *sql.DB
}

func NewDNSClusterAdapter(db *sql.DB) *DNSClusterAdapter {
	return &DNSClusterAdapter{db: db}
}

// DNSClusterZoneProblems returns the copies in the requested states.
func (a *DNSClusterAdapter) DNSClusterZoneProblems(ctx context.Context, states ...string) ([]DNSClusterZoneRow, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT h.node_id, n.name, h.zone, h.state, h.reason, h.first_lag_at, h.first_unknown_at,
		       h.state = 'unknown' AND EXISTS (SELECT 1 FROM dns_zones z JOIN domains d ON d.id = z.domain_id
		               JOIN accounts a ON a.id = d.account_id
		               WHERE d.status <> 'deleted' AND lower(d.name) = h.zone AND a.node_id = h.node_id),
		       h.checked_at
		  FROM dns_cluster_zone_health h JOIN nodes n ON n.id = h.node_id
		 WHERE h.state = ANY($1)
		 ORDER BY h.node_id, h.zone`, pq.Array(states))
	if err != nil {
		return nil, fmt.Errorf("query dns cluster zone health: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []DNSClusterZoneRow
	for rows.Next() {
		var r DNSClusterZoneRow
		if err := rows.Scan(&r.NodeID, &r.NodeName, &r.Zone, &r.State, &r.Reason, &r.FirstLagAt, &r.FirstUnknownAt,
			&r.Primary, &r.CheckedAt); err != nil {
			return nil, fmt.Errorf("scan dns cluster zone health: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DNSClusterNodeProblems includes pending pins for participants in the
// latest health poll, even before the reconciler builds their first
// snapshot. Former participants can still owe a cleanup snapshot.
func (a *DNSClusterAdapter) DNSClusterNodeProblems(ctx context.Context) ([]DNSClusterNodeRow, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT n.id, n.name, COALESCE(n.id = ANY(p.participants), false),
		       COALESCE(s.last_state, ''), COALESCE(s.last_reason, ''), COALESCE(s.attempts, 0), s.problem_since,
		       COALESCE(s.incompatible, false), COALESCE(s.incompatible_version, ''),
		       COALESCE(i.state, ''), COALESCE(i.reason, ''), COALESCE(i.state_changed_at, NOW()),
		       i.pending_pin IS NOT NULL
		  FROM nodes n
		  LEFT JOIN dns_cluster_node_state s ON s.node_id = n.id
		  LEFT JOIN dns_cluster_health_poll p ON true
		  LEFT JOIN node_dns_identity i ON i.node_id = n.id
		 WHERE (i.pending_pin IS NOT NULL AND n.id = ANY(p.participants))
		    OR s.attempts > 0
		    OR (s.desired_generation > 0 AND (s.incompatible OR s.last_state = 'rejected'
		        OR i.state IN ('blocked', 'prerequisites_missing', 'invalid_identity', 'degraded')))
		 ORDER BY n.id`)
	if err != nil {
		return nil, fmt.Errorf("query dns cluster node state: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []DNSClusterNodeRow
	for rows.Next() {
		var r DNSClusterNodeRow
		if err := rows.Scan(&r.NodeID, &r.NodeName, &r.Participant, &r.ApplyState, &r.ApplyReason, &r.Attempts, &r.ProblemSince,
			&r.Incompatible, &r.IncompatibleVersion, &r.IdentityState, &r.IdentityReason, &r.IdentitySince, &r.PendingPin); err != nil {
			return nil, fmt.Errorf("scan dns cluster node state: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DNSClusterHealthPoll returns the health poller's progress.
func (a *DNSClusterAdapter) DNSClusterHealthPoll(ctx context.Context) (DNSClusterPollRow, error) {
	var p DNSClusterPollRow
	if err := a.db.QueryRowContext(ctx, `SELECT last_poll_at, last_error, cardinality(participants)
		FROM dns_cluster_health_poll`).Scan(&p.LastPollAt, &p.LastError, &p.Participants); err != nil {
		return DNSClusterPollRow{}, fmt.Errorf("query dns cluster health poll: %w", err)
	}
	return p, nil
}

// DNSClusterCleanupFailures returns, per node and zone, the oldest
// unconfirmed deletion whose last attempt failed.
func (a *DNSClusterAdapter) DNSClusterCleanupFailures(ctx context.Context) ([]DNSClusterCleanupRow, error) {
	rows, err := a.db.QueryContext(ctx, `
		SELECT DISTINCT ON (t.node_id, t.zone) t.node_id, n.name, t.zone, t.last_error, t.attempts, t.created_at
		  FROM dns_cluster_tombstones t JOIN nodes n ON n.id = t.node_id
		 WHERE t.acked_at IS NULL AND t.last_error <> ''
		 ORDER BY t.node_id, t.zone, t.created_at`)
	if err != nil {
		return nil, fmt.Errorf("query dns cluster pending deletions: %w", err)
	}
	defer rows.Close() //nolint:errcheck
	var out []DNSClusterCleanupRow
	for rows.Next() {
		var r DNSClusterCleanupRow
		if err := rows.Scan(&r.NodeID, &r.NodeName, &r.Zone, &r.LastError, &r.Attempts, &r.Since); err != nil {
			return nil, fmt.Errorf("scan dns cluster pending deletion: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadChannels returns a ChannelLister backed by repo.AlertChannelRepo.
// Each call refreshes the channel list — channel counts are tiny
// (typically O(1)–O(10)) so a per-tick query is cheaper than any cache
// invalidation scheme.
func LoadChannels(channels *repo.AlertChannelRepo) ChannelLister {
	return func(ctx context.Context) ([]Channel, error) {
		rows, err := channels.ListEnabled(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]Channel, 0, len(rows))
		for _, c := range rows {
			ch, err := BuildChannel(c)
			if err != nil {
				// One malformed channel must not break the rest. Log via
				// the caller's logger by returning a typed error wrapping
				// the channel id.
				return out, fmt.Errorf("build channel %s: %w", c.ID, err)
			}
			out = append(out, ch)
		}
		return out, nil
	}
}

// BuildChannel turns a stored row into a runtime Channel. The notifier
// and the "Send test alert" handler both build channels here. Today only
// `webhook` is supported; the switch arm is the only place new kinds
// (smtp etc.) need to be wired in.
func BuildChannel(c models.AlertChannel) (Channel, error) {
	switch c.Kind {
	case models.AlertChannelKindWebhook:
		var cfg struct {
			URL    string `json:"url"`
			Secret string `json:"secret"`
			Format string `json:"format"`
		}
		if err := json.Unmarshal(c.Config, &cfg); err != nil {
			return nil, fmt.Errorf("unmarshal webhook config: %w", err)
		}
		if cfg.URL == "" {
			return nil, errors.New("webhook config missing url")
		}
		if !ValidWebhookFormat(cfg.Format) {
			return nil, fmt.Errorf("unsupported webhook format %q", cfg.Format)
		}
		ch := NewWebhookChannel(c.ID, c.MinSeverity, cfg.URL, cfg.Secret, nil)
		ch.Format = cfg.Format
		return ch, nil
	default:
		return nil, fmt.Errorf("unsupported channel kind %q", c.Kind)
	}
}

// SilenceID type re-export so handlers don't need to import uuid via
// the alerts package surface.
type SilenceID = uuid.UUID
