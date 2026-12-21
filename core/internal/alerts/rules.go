// Package alerts derives operator-visible alerts from the existing
// node_events / pki_material / nodes tables and dispatches them to
// configured delivery channels.
//
// The evaluator runs a single ticker (5 minutes by default). Each
// rule produces a Set of Facts keyed by ScopeKey; the evaluator
// diffs that set against the alerts table to drive transitions:
// insert on first fire, refresh on still-firing, mark resolved when
// the fact disappears.
//
// Adding a rule:
//  1. Implement the Rule interface (Name + Evaluate).
//  2. Wire it into DefaultRules in wire.go.
//  3. Pick a stable ScopeKey format and document it next to the rule.
package alerts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Fact is one occurrence of a rule firing — i.e. one (rule, scope) pair
// the evaluator should ensure has an open `alerts` row.
type Fact struct {
	NodeID   *uuid.UUID
	ScopeKey string
	Severity string
	Message  string
	Metadata map[string]any
}

// Rule produces the current set of facts for one named rule. The
// evaluator calls Evaluate on every tick and reconciles the result with
// the alerts table; rules are stateless from the evaluator's
// perspective.
type Rule interface {
	Name() string
	Evaluate(ctx context.Context, now time.Time) ([]Fact, error)
}

// PKIReader is the narrow read-only interface CertExpiringRule needs.
// Implementations wrap repo.PKIRepo without exposing the encrypted
// private-key surface — the rule only cares about validity windows.
type PKIReader interface {
	PanelCertExpiry(ctx context.Context) (time.Time, error)
}

// NodeReader is the narrow interface CertExpiringRule and NodeOfflineRule
// share for "list nodes the rule should consider". Revoked nodes are
// excluded — their certs are no longer trusted, so an "expiring soon"
// alert would be misleading.
type NodeReader interface {
	ListActiveNodesForAlerts(ctx context.Context) ([]NodeRow, error)
}

// NodeRow is the projection of `nodes` the rules need.
type NodeRow struct {
	Storage           []models.StorageVolume
	StorageObservedAt *time.Time
	Static            bool
	StaticProfile     bool
	ID                uuid.UUID
	Name              string
	AgentCertNotAfter *time.Time
	// LastHeartbeatAt is when the node's latest heartbeat arrived; nil
	// when it has never sent one.
	LastHeartbeatAt *time.Time
}

// EventReader is the narrow interface the event-driven rules share.
// Implementations wrap repo.NodeEventRepo.
type EventReader interface {
	LatestServiceState(ctx context.Context) ([]ServiceStateRow, error)
	UnresolvedOrphansBefore(ctx context.Context, before time.Time) ([]OrphanRow, error)
	LatestCertRenewalState(ctx context.Context) ([]CertRenewalRow, error)
	LatestResourceState(ctx context.Context, eventTypes []string) ([]ResourceStateRow, error)
}

// ServiceStateRow is one (node, service) pair with the most recent
// `service_up` / `service_down` event for it.
type ServiceStateRow struct {
	NodeID      uuid.UUID
	ServiceName string
	EventType   string // "service_up" | "service_down"
	OccurredAt  time.Time
	Message     string
}

// ResourceStateRow is the most recent event of one state pair (for
// example runtime_degraded / runtime_recovered) for a (node, resource_id).
type ResourceStateRow struct {
	NodeID     uuid.UUID
	ResourceID string
	EventType  string
	OccurredAt time.Time
	Message    string
}

// OrphanRow is one unresolved orphan_detected row older than the
// rule's threshold.
type OrphanRow struct {
	NodeID       uuid.UUID
	ResourceType string
	ResourceID   string
	OccurredAt   time.Time
	Message      string
	TenantID     string
}

// CertRenewalRow is the most recent cert_renewal_failed / cert_renewed
// event per (node_id, bundle_id). The rule fires when EventType is
// "cert_renewal_failed" — a subsequent cert_renewed for the same
// bundle replaces this row and the alert resolves on the next tick.
type CertRenewalRow struct {
	NodeID              uuid.UUID
	BundleID            string
	Domains             string
	EventType           string // "cert_renewal_failed" | "cert_renewed"
	Severity            string // event severity ("warn" | "error")
	OccurredAt          time.Time
	Message             string
	ConsecutiveFailures int
}

// CertExpiringRule fires when any node's mTLS leaf or the panel's own
// cert is within Threshold of expiry. Default threshold is 7 days.
//
// ScopeKey format:
//   - panel cert: "panel"
//   - agent cert: "node:<uuid>:agent"
type CertExpiringRule struct {
	Nodes     NodeReader
	PKI       PKIReader
	Threshold time.Duration
}

const RuleCertExpiring = "cert_expiring"

func (r *CertExpiringRule) Name() string { return RuleCertExpiring }

func (r *CertExpiringRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.Threshold <= 0 {
		return nil, errors.New("alerts: cert_expiring threshold must be positive")
	}
	cutoff := now.Add(r.Threshold)

	var out []Fact

	// Panel cert. PKI may not be configured (HTTP-only deployments) —
	// treat ErrPKINotConfigured as "no fact" rather than an error so
	// the rule degrades cleanly.
	if r.PKI != nil {
		exp, err := r.PKI.PanelCertExpiry(ctx)
		switch {
		case err == nil:
			if exp.Before(cutoff) {
				out = append(out, Fact{
					ScopeKey: "panel",
					Severity: "warn",
					Message:  fmt.Sprintf("panel TLS cert expires in %s (at %s)", humanizeDuration(exp.Sub(now)), exp.UTC().Format(time.RFC3339)),
					Metadata: map[string]any{
						"cert_kind":  "panel",
						"expires_at": exp.UTC().Format(time.RFC3339),
					},
				})
			}
		case errors.Is(err, ErrPKINotConfigured):
			// no-op: panel runs HTTP-only, panel cert irrelevant.
		default:
			return nil, fmt.Errorf("read panel cert expiry: %w", err)
		}
	}

	// Per-node agent certs.
	nodes, err := r.Nodes.ListActiveNodesForAlerts(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active nodes: %w", err)
	}
	for _, n := range nodes {
		if n.AgentCertNotAfter == nil {
			continue // unbootstrapped or never-issued node
		}
		if n.AgentCertNotAfter.After(cutoff) {
			continue
		}
		nodeID := n.ID
		out = append(out, Fact{
			NodeID:   &nodeID,
			ScopeKey: "node:" + n.ID.String() + ":agent",
			Severity: "warn",
			Message:  fmt.Sprintf("agent cert on %s expires in %s", n.Name, humanizeDuration(n.AgentCertNotAfter.Sub(now))),
			Metadata: map[string]any{
				"cert_kind":  "agent",
				"node_id":    n.ID.String(),
				"node_name":  n.Name,
				"expires_at": n.AgentCertNotAfter.UTC().Format(time.RFC3339),
			},
		})
	}
	return out, nil
}

// ServiceDownRule fires when the most recent service_up/service_down
// event for a (node, service) is service_down and older than Threshold.
// Default threshold is 1 hour.
//
// ScopeKey format: "node:<uuid>:service:<service-name>"
type ServiceDownRule struct {
	Events      EventReader
	Threshold   time.Duration
	DocsBaseURL string
}

const RuleServiceDown = "service_down"

const serviceHealthRunbookPath = "alerting.html#service-health-runbook"

func (r *ServiceDownRule) Name() string { return RuleServiceDown }

func (r *ServiceDownRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.Threshold <= 0 {
		return nil, errors.New("alerts: service_down threshold must be positive")
	}
	rows, err := r.Events.LatestServiceState(ctx)
	if err != nil {
		return nil, fmt.Errorf("latest service state: %w", err)
	}
	cutoff := now.Add(-r.Threshold)

	var out []Fact
	for _, row := range rows {
		if row.EventType != "service_down" {
			continue
		}
		if row.OccurredAt.After(cutoff) {
			continue // not yet over the threshold
		}
		nodeID := row.NodeID
		metadata := map[string]any{
			"node_id":      row.NodeID.String(),
			"service":      row.ServiceName,
			"down_since":   row.OccurredAt.UTC().Format(time.RFC3339),
			"event_detail": row.Message,
			"runbook_key":  "service-health",
			"runbook_path": serviceHealthRunbookPath,
		}
		if url := runbookURL(r.DocsBaseURL, serviceHealthRunbookPath); url != "" {
			metadata["runbook_url"] = url
		}
		out = append(out, Fact{
			NodeID:   &nodeID,
			ScopeKey: "node:" + row.NodeID.String() + ":service:" + row.ServiceName,
			Severity: "error",
			Message:  fmt.Sprintf("service %s down on node %s for %s", row.ServiceName, row.NodeID, humanizeDuration(now.Sub(row.OccurredAt))),
			Metadata: metadata,
		})
	}
	return out, nil
}

func runbookURL(baseURL, path string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	path = strings.TrimLeft(strings.TrimSpace(path), "/")
	if baseURL == "" || path == "" {
		return ""
	}
	return baseURL + "/" + path
}

// OrphanUnresolvedRule fires for `orphan_detected` rows in node_events
// that have been unresolved for longer than Threshold. Default
// threshold is 24 hours.
//
// ScopeKey format: "node:<uuid>:orphan:<resource-type>:<resource-id>"
type OrphanUnresolvedRule struct {
	Events    EventReader
	Threshold time.Duration
}

const RuleOrphanUnresolved = "orphan_unresolved"

func (r *OrphanUnresolvedRule) Name() string { return RuleOrphanUnresolved }

func (r *OrphanUnresolvedRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.Threshold <= 0 {
		return nil, errors.New("alerts: orphan_unresolved threshold must be positive")
	}
	cutoff := now.Add(-r.Threshold)
	rows, err := r.Events.UnresolvedOrphansBefore(ctx, cutoff)
	if err != nil {
		return nil, fmt.Errorf("unresolved orphans: %w", err)
	}

	var out []Fact
	for _, row := range rows {
		nodeID := row.NodeID
		out = append(out, Fact{
			NodeID:   &nodeID,
			ScopeKey: "node:" + row.NodeID.String() + ":orphan:" + row.ResourceType + ":" + row.ResourceID,
			Severity: "warn",
			Message:  fmt.Sprintf("orphan %s %q on node %s unresolved for %s", row.ResourceType, row.ResourceID, row.NodeID, humanizeDuration(now.Sub(row.OccurredAt))),
			Metadata: map[string]any{
				"node_id":       row.NodeID.String(),
				"resource_type": row.ResourceType,
				"resource_id":   row.ResourceID,
				"detected_at":   row.OccurredAt.UTC().Format(time.RFC3339),
				"tenant_id":     row.TenantID,
			},
		})
	}
	return out, nil
}

// CertRenewalFailedRule fires when the most recent renewal-related
// event for a (node, bundle) pair is `cert_renewal_failed` and is
// older than Threshold. A subsequent `cert_renewed` replaces the row
// and the alert resolves automatically. Default threshold is 1 hour
// — long enough for the agent's 12-hour retry to clear a transient
// ACME rate-limit before the operator gets paged.
//
// ScopeKey format: "node:<uuid>:cert_renewal:<bundle_id>"
type CertRenewalFailedRule struct {
	Events    EventReader
	Threshold time.Duration
}

const RuleCertRenewalFailed = "cert_renewal_failed"

func (r *CertRenewalFailedRule) Name() string { return RuleCertRenewalFailed }

func (r *CertRenewalFailedRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.Threshold <= 0 {
		return nil, errors.New("alerts: cert_renewal_failed threshold must be positive")
	}
	rows, err := r.Events.LatestCertRenewalState(ctx)
	if err != nil {
		return nil, fmt.Errorf("latest cert renewal state: %w", err)
	}
	cutoff := now.Add(-r.Threshold)

	var out []Fact
	for _, row := range rows {
		if row.EventType != "cert_renewal_failed" {
			continue
		}
		if row.OccurredAt.After(cutoff) {
			continue
		}
		// Severity escalates to "error" once the agent has retried
		// at least three times — by then a transient cause (DNS
		// glitch, CA blip) has had multiple windows to clear, so
		// the failure is structural and the operator must act.
		severity := "warn"
		if row.ConsecutiveFailures >= 3 || row.Severity == "error" {
			severity = "error"
		}
		nodeID := row.NodeID
		domains := row.Domains
		if domains == "" {
			domains = "(unknown)"
		}
		out = append(out, Fact{
			NodeID:   &nodeID,
			ScopeKey: "node:" + row.NodeID.String() + ":cert_renewal:" + row.BundleID,
			Severity: severity,
			Message:  fmt.Sprintf("ACME renewal failing for %s on %s (%d consecutive)", domains, row.NodeID, row.ConsecutiveFailures),
			Metadata: map[string]any{
				"node_id":              row.NodeID.String(),
				"bundle_id":            row.BundleID,
				"domains":              domains,
				"consecutive_failures": row.ConsecutiveFailures,
				"failed_at":            row.OccurredAt.UTC().Format(time.RFC3339),
				"event_detail":         row.Message,
			},
		})
	}
	return out, nil
}

// RuntimeDownRule fires while the most recent runtime_degraded /
// runtime_recovered event for a (node, tenant) is runtime_degraded: the
// agent stopped restarting a crashing runtime, so the tenant's sites are
// down. The agent reports runtime_recovered once a reconcile has the
// runtime running again, or the tenant is suspended, removed or made
// static. No threshold: the agent already retried five times.
//
// ScopeKey format: "node:<uuid>:runtime:<tenant-id>"
type RuntimeDownRule struct {
	Events EventReader
}

const RuleRuntimeDown = "runtime_down"

func (r *RuntimeDownRule) Name() string { return RuleRuntimeDown }

func (r *RuntimeDownRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	rows, err := r.Events.LatestResourceState(ctx, []string{"runtime_degraded", "runtime_recovered"})
	if err != nil {
		return nil, fmt.Errorf("latest runtime state: %w", err)
	}
	var out []Fact
	for _, row := range rows {
		if row.EventType != "runtime_degraded" {
			continue
		}
		nodeID := row.NodeID
		out = append(out, Fact{
			NodeID:   &nodeID,
			ScopeKey: "node:" + row.NodeID.String() + ":runtime:" + row.ResourceID,
			Severity: "error",
			Message: fmt.Sprintf("tenant runtime down on node %s for %s: %s",
				row.NodeID, humanizeDuration(now.Sub(row.OccurredAt)), row.Message),
			Metadata: map[string]any{
				"node_id":      row.NodeID.String(),
				"tenant_id":    row.ResourceID,
				"down_since":   row.OccurredAt.UTC().Format(time.RFC3339),
				"event_detail": row.Message,
			},
		})
	}
	return out, nil
}

// DNSZoneExpiringRule fires while the most recent dns_zone_expiring /
// dns_zone_ok event for a (node, zone) is dns_zone_expiring: a secondary
// zone is within an hour of its SOA expire because transfers from the
// primary are failing. Once it expires the secondary stops answering for
// the zone. The agent reports dns_zone_ok when the zone is refreshed or
// no longer served.
//
// ScopeKey format: "node:<uuid>:dns_zone:<zone>"
type DNSZoneExpiringRule struct {
	Events EventReader
}

const RuleDNSZoneExpiring = "dns_zone_expiring"

func (r *DNSZoneExpiringRule) Name() string { return RuleDNSZoneExpiring }

func (r *DNSZoneExpiringRule) Evaluate(ctx context.Context, _ time.Time) ([]Fact, error) {
	rows, err := r.Events.LatestResourceState(ctx, []string{"dns_zone_expiring", "dns_zone_ok"})
	if err != nil {
		return nil, fmt.Errorf("latest dns zone state: %w", err)
	}
	var out []Fact
	for _, row := range rows {
		if row.EventType != "dns_zone_expiring" {
			continue
		}
		nodeID := row.NodeID
		out = append(out, Fact{
			NodeID:   &nodeID,
			ScopeKey: "node:" + row.NodeID.String() + ":dns_zone:" + row.ResourceID,
			Severity: "error",
			Message: fmt.Sprintf("secondary zone %s on node %s is close to expiry: transfers from the primary are failing",
				row.ResourceID, row.NodeID),
			Metadata: map[string]any{
				"node_id":      row.NodeID.String(),
				"zone":         row.ResourceID,
				"reported_at":  row.OccurredAt.UTC().Format(time.RFC3339),
				"event_detail": row.Message,
			},
		})
	}
	return out, nil
}

// NodeOfflineRule fires when a node that has sent heartbeats has not sent
// one for Threshold. A node that never sent one runs without the control
// channel, so its silence says nothing; the fleet dashboard shows it.
// Default threshold is 5 minutes, well past the 30s write-gate window, so
// a short network blip does not page.
//
// ScopeKey format: "node:<uuid>:offline"
type NodeOfflineRule struct {
	Nodes     NodeReader
	Threshold time.Duration
}

const RuleNodeOffline = "node_offline"

func (r *NodeOfflineRule) Name() string { return RuleNodeOffline }

func (r *NodeOfflineRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.Threshold <= 0 {
		return nil, errors.New("alerts: node_offline threshold must be positive")
	}
	nodes, err := r.Nodes.ListActiveNodesForAlerts(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active nodes: %w", err)
	}
	cutoff := now.Add(-r.Threshold)
	var out []Fact
	for _, n := range nodes {
		if n.LastHeartbeatAt == nil || n.LastHeartbeatAt.After(cutoff) {
			continue
		}
		nodeID := n.ID
		out = append(out, Fact{
			NodeID:   &nodeID,
			ScopeKey: "node:" + n.ID.String() + ":offline",
			Severity: "error",
			Message:  fmt.Sprintf("node %s has sent no heartbeat for %s", n.Name, humanizeDuration(now.Sub(*n.LastHeartbeatAt))),
			Metadata: map[string]any{
				"node_id":           n.ID.String(),
				"node_name":         n.Name,
				"last_heartbeat_at": n.LastHeartbeatAt.UTC().Format(time.RFC3339),
			},
		})
	}
	return out, nil
}

// DNSClusterReader is the read-only DNS cluster health the cluster rules
// need: the persisted zone health sample, per-node apply and agent state,
// and zone deletions a node has not confirmed.
type DNSClusterReader interface {
	DNSClusterZoneProblems(ctx context.Context, states ...string) ([]DNSClusterZoneRow, error)
	DNSClusterNodeProblems(ctx context.Context) ([]DNSClusterNodeRow, error)
	DNSClusterCleanupFailures(ctx context.Context) ([]DNSClusterCleanupRow, error)
	DNSClusterHealthPoll(ctx context.Context) (DNSClusterPollRow, error)
}

// DNSClusterPollRow is the health poller's progress: its last complete
// sample, why the latest attempt failed, and how many nodes the last
// sample found in the cluster.
type DNSClusterPollRow struct {
	LastPollAt   *time.Time
	LastError    string
	Participants int
}

// DNSClusterZoneRow is one zone copy the latest health poll found missing,
// expired, behind or ahead of its primary, or could not judge.
type DNSClusterZoneRow struct {
	NodeID     uuid.UUID
	NodeName   string
	Zone       string
	State      string // "missing" | "expired" | "behind" | "ahead" | "unknown"
	Reason     string
	FirstLagAt *time.Time
	// FirstUnknownAt is when the copy was first seen unknown in its
	// current run of unknown samples.
	FirstUnknownAt *time.Time
	// Primary identifies an unknown copy on the zone's primary.
	Primary   bool
	CheckedAt time.Time
}

// DNSClusterNodeRow is a cluster node's last apply outcome and the
// cluster state its agent reports.
type DNSClusterNodeRow struct {
	NodeID   uuid.UUID
	NodeName string
	// Participant is set when the latest health poll found the node in
	// the cluster. A node that left still owes the cleanup snapshot.
	Participant bool
	ApplyState  string // dns_cluster_node_state.last_state
	ApplyReason string
	// Attempts counts the current run of retries; ProblemSince is when
	// it began, nil when the last outcome scheduled no retry.
	Attempts            int
	ProblemSince        *time.Time
	Incompatible        bool
	IncompatibleVersion string
	IdentityState       string
	IdentityReason      string
	IdentitySince       time.Time // when IdentityState was first reported
	// PendingPin is set until approval or a report of the approved key.
	PendingPin bool
}

// DNSClusterCleanupRow is a zone deletion a node has not confirmed and
// whose last attempt failed.
type DNSClusterCleanupRow struct {
	NodeID    uuid.UUID
	NodeName  string
	Zone      string
	LastError string
	Attempts  int
	Since     time.Time // when the deletion was recorded
}

const (
	RuleDNSClusterZoneMissing = "dns_cluster_zone_missing"
	RuleDNSClusterZoneLag     = "dns_cluster_zone_lag"
	RuleDNSClusterZoneUnknown = "dns_cluster_zone_unknown"
	RuleDNSClusterApplyFailed = "dns_cluster_apply_failed"
	RuleDNSClusterBlocked     = "dns_cluster_blocked"
	RuleDNSClusterHealthStale = "dns_cluster_health_stale"
)

// dnsClusterScope is "node:<uuid>:dns_cluster:<zone|node>:<condition>".
func dnsClusterScope(node uuid.UUID, subject, condition string) string {
	return "node:" + node.String() + ":dns_cluster:" + subject + ":" + condition
}

func dnsClusterFact(node uuid.UUID, name, subject, condition, severity, message string) Fact {
	id := node
	return Fact{
		NodeID:   &id,
		ScopeKey: dnsClusterScope(node, subject, condition),
		Severity: severity,
		Message:  message,
		Metadata: map[string]any{
			"node_id":   node.String(),
			"node_name": name,
			"subject":   subject,
			"condition": condition,
		},
	}
}

// lasted reports whether a condition that began at since held for d by now.
func lasted(since *time.Time, now time.Time, d time.Duration) bool {
	return since != nil && !now.Before(since.Add(d))
}

// DNSClusterZoneMissingRule fires when the latest health poll found a zone
// copy missing on its primary or on a publisher that applied it, still
// empty 15 minutes into its first transfer, or expired after it was once
// equal. It fires on the first poll that saw it and resolves on the
// first poll that finds the copy again.
//
// ScopeKey format: "node:<uuid>:dns_cluster:<zone>:missing" or ":expired"
type DNSClusterZoneMissingRule struct {
	Health DNSClusterReader
}

func (r *DNSClusterZoneMissingRule) Name() string { return RuleDNSClusterZoneMissing }

func (r *DNSClusterZoneMissingRule) Evaluate(ctx context.Context, _ time.Time) ([]Fact, error) {
	rows, err := r.Health.DNSClusterZoneProblems(ctx, "missing", "expired")
	if err != nil {
		return nil, fmt.Errorf("dns cluster zone health: %w", err)
	}
	var out []Fact
	for _, z := range rows {
		f := dnsClusterFact(z.NodeID, z.NodeName, z.Zone, z.State, "error",
			fmt.Sprintf("DNS zone %s is %s on node %s: %s", z.Zone, z.State, z.NodeName, z.Reason))
		f.Metadata["checked_at"] = z.CheckedAt.UTC().Format(time.RFC3339)
		out = append(out, f)
	}
	return out, nil
}

// DNSClusterZoneLagRule fires when a zone copy has been behind or ahead of
// its primary for Threshold (15 minutes by default) since the poll that
// first saw it.
//
// ScopeKey format: "node:<uuid>:dns_cluster:<zone>:lag"
type DNSClusterZoneLagRule struct {
	Health    DNSClusterReader
	Threshold time.Duration
}

func (r *DNSClusterZoneLagRule) Name() string { return RuleDNSClusterZoneLag }

func (r *DNSClusterZoneLagRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.Threshold <= 0 {
		return nil, errors.New("alerts: dns_cluster_zone_lag threshold must be positive")
	}
	rows, err := r.Health.DNSClusterZoneProblems(ctx, "behind", "ahead")
	if err != nil {
		return nil, fmt.Errorf("dns cluster zone health: %w", err)
	}
	var out []Fact
	for _, z := range rows {
		if !lasted(z.FirstLagAt, now, r.Threshold) {
			continue
		}
		f := dnsClusterFact(z.NodeID, z.NodeName, z.Zone, "lag", "warn",
			fmt.Sprintf("DNS zone %s on node %s has differed from its primary for %s: %s",
				z.Zone, z.NodeName, humanizeDuration(now.Sub(*z.FirstLagAt)), z.Reason))
		f.Metadata["first_lag_at"] = z.FirstLagAt.UTC().Format(time.RFC3339)
		out = append(out, f)
	}
	return out, nil
}

// DNSClusterZoneUnknownRule fires once per node when copies on it have
// stayed unknown across health polls spanning After (15 minutes by
// default). Only completed samples establish the duration. It is an
// error if an affected copy is a primary, and a warning otherwise.
//
// ScopeKey format: "node:<uuid>:dns_cluster:node:unknown"
type DNSClusterZoneUnknownRule struct {
	Health DNSClusterReader
	After  time.Duration
}

func (r *DNSClusterZoneUnknownRule) Name() string { return RuleDNSClusterZoneUnknown }

func (r *DNSClusterZoneUnknownRule) Evaluate(ctx context.Context, _ time.Time) ([]Fact, error) {
	if r.After <= 0 {
		return nil, errors.New("alerts: dns_cluster_zone_unknown window must be positive")
	}
	rows, err := r.Health.DNSClusterZoneProblems(ctx, "unknown")
	if err != nil {
		return nil, fmt.Errorf("dns cluster zone health: %w", err)
	}
	type nodeUnknown struct {
		name    string
		zones   int
		primary bool
		oldest  DNSClusterZoneRow
	}
	byNode := map[uuid.UUID]*nodeUnknown{}
	var order []uuid.UUID
	for _, z := range rows {
		if !lasted(z.FirstUnknownAt, z.CheckedAt, r.After) {
			continue
		}
		n := byNode[z.NodeID]
		if n == nil {
			n = &nodeUnknown{name: z.NodeName, oldest: z}
			byNode[z.NodeID] = n
			order = append(order, z.NodeID)
		}
		n.zones++
		n.primary = n.primary || z.Primary
		if z.FirstUnknownAt.Before(*n.oldest.FirstUnknownAt) {
			n.oldest = z
		}
	}
	out := make([]Fact, 0, len(order))
	for _, id := range order {
		n := byNode[id]
		severity := "warn"
		if n.primary {
			severity = "error"
		}
		zones := "1 zone"
		if n.zones > 1 {
			zones = fmt.Sprintf("%d zones", n.zones)
		}
		f := dnsClusterFact(id, n.name, "node", "unknown", severity,
			fmt.Sprintf("DNS state unknown for %s on node %s. Longest affected: %s for %s (%s)",
				zones, n.name, n.oldest.Zone, humanizeDuration(n.oldest.CheckedAt.Sub(*n.oldest.FirstUnknownAt)), n.oldest.Reason))
		f.Metadata["zones"] = n.zones
		f.Metadata["first_unknown_at"] = n.oldest.FirstUnknownAt.UTC().Format(time.RFC3339)
		out = append(out, f)
	}
	return out, nil
}

// dnsClusterApplyFailing are outcomes of a snapshot the agent did not
// apply; a run of retries in them alerts once it lasted the window.
var dnsClusterApplyFailing = []string{"failed", "sending", "in_progress", "stale"}

// DNSClusterApplyFailedRule fires when a node could not apply its cluster
// snapshot, applied it with conflicts, its agent reports degraded, or a
// zone deletion keeps failing on it. Each must last After (one poll
// interval) so a single attempt or heartbeat never alerts; a rejected
// snapshot is final and fires at once. A node that left the cluster only
// alerts for its cleanup snapshot failing or being rejected.
//
// ScopeKey format: "node:<uuid>:dns_cluster:node:apply_failed",
// ":node:conflicts", ":node:degraded", ":<zone>:cleanup"
type DNSClusterApplyFailedRule struct {
	Health DNSClusterReader
	After  time.Duration
}

func (r *DNSClusterApplyFailedRule) Name() string { return RuleDNSClusterApplyFailed }

func (r *DNSClusterApplyFailedRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.After <= 0 {
		return nil, errors.New("alerts: dns_cluster_apply_failed window must be positive")
	}
	nodes, err := r.Health.DNSClusterNodeProblems(ctx)
	if err != nil {
		return nil, fmt.Errorf("dns cluster node state: %w", err)
	}
	var out []Fact
	for _, n := range nodes {
		retrying := n.Attempts > 0 && lasted(n.ProblemSince, now, r.After)
		switch {
		case n.ApplyState == "rejected" || (retrying && slices.Contains(dnsClusterApplyFailing, n.ApplyState)):
			out = append(out, dnsClusterFact(n.NodeID, n.NodeName, "node", "apply_failed", "error",
				fmt.Sprintf("node %s could not apply its DNS cluster configuration: %s", n.NodeName, n.ApplyReason)))
		case retrying && n.ApplyState == "conflicts" && n.Participant:
			out = append(out, dnsClusterFact(n.NodeID, n.NodeName, "node", "conflicts", "error",
				fmt.Sprintf("node %s applied its DNS cluster configuration with conflicts: %s", n.NodeName, n.ApplyReason)))
		}
		if n.Participant && n.IdentityState == "degraded" && lasted(&n.IdentitySince, now, r.After) {
			out = append(out, dnsClusterFact(n.NodeID, n.NodeName, "node", "degraded", "error",
				fmt.Sprintf("node %s reports its DNS cluster setup degraded: %s", n.NodeName, n.IdentityReason)))
		}
	}
	cleanups, err := r.Health.DNSClusterCleanupFailures(ctx)
	if err != nil {
		return nil, fmt.Errorf("dns cluster pending deletions: %w", err)
	}
	for _, c := range cleanups {
		if !lasted(&c.Since, now, r.After) {
			continue
		}
		f := dnsClusterFact(c.NodeID, c.NodeName, c.Zone, "cleanup", "error",
			fmt.Sprintf("node %s has not confirmed the removal of DNS zone %s after %d attempts: %s",
				c.NodeName, c.Zone, c.Attempts, c.LastError))
		out = append(out, f)
	}
	return out, nil
}

// dnsClusterAgentBlocked are agent-reported states that keep a node out of
// the cluster until the operator fixes its prerequisites.
var dnsClusterAgentBlocked = []string{"blocked", "prerequisites_missing", "invalid_identity"}

// DNSClusterBlockedRule fires when a node cannot take part in the cluster:
// its agent reports missing prerequisites or a block (for example port 853
// open to everyone), the agent refused the snapshot as blocked, the panel
// cannot send it (prerequisites not met, capacity, node unreachable), or
// the agent is incompatible or has a pending transfer key. Incompatible
// agents and pending keys alert at once. Other conditions must last After.
// Only nodes the latest health poll found in the cluster are considered.
//
// ScopeKey format: "node:<uuid>:dns_cluster:node:prerequisites",
// ":node:blocked", ":node:waiting", ":node:incompatible", ":node:pin_pending"
type DNSClusterBlockedRule struct {
	Health DNSClusterReader
	After  time.Duration
}

func (r *DNSClusterBlockedRule) Name() string { return RuleDNSClusterBlocked }

func (r *DNSClusterBlockedRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.After <= 0 {
		return nil, errors.New("alerts: dns_cluster_blocked window must be positive")
	}
	nodes, err := r.Health.DNSClusterNodeProblems(ctx)
	if err != nil {
		return nil, fmt.Errorf("dns cluster node state: %w", err)
	}
	var out []Fact
	for _, n := range nodes {
		if !n.Participant {
			continue
		}
		retrying := n.Attempts > 0 && lasted(n.ProblemSince, now, r.After)
		switch {
		case n.Incompatible:
			out = append(out, dnsClusterFact(n.NodeID, n.NodeName, "node", "incompatible", "error",
				fmt.Sprintf("node %s runs agent %s, which does not implement DNS clustering", n.NodeName, cmp.Or(n.IncompatibleVersion, "unknown"))))
		case retrying && n.ApplyState == "blocked":
			out = append(out, dnsClusterFact(n.NodeID, n.NodeName, "node", "blocked", "error",
				fmt.Sprintf("node %s blocked its DNS cluster configuration: %s", n.NodeName, n.ApplyReason)))
		case retrying && !slices.Contains(dnsClusterApplyFailing, n.ApplyState) && n.ApplyState != "conflicts":
			// The panel keeps the snapshot back: prerequisites, capacity or
			// reachability; the reason says which.
			out = append(out, dnsClusterFact(n.NodeID, n.NodeName, "node", "waiting", "error",
				fmt.Sprintf("node %s cannot receive its DNS cluster configuration: %s", n.NodeName, n.ApplyReason)))
		}
		if n.PendingPin {
			out = append(out, dnsClusterFact(n.NodeID, n.NodeName, "node", "pin_pending", "error",
				fmt.Sprintf("node %s has a new transfer key awaiting approval. Peers still trust the previously approved key.", n.NodeName)))
		}
		if slices.Contains(dnsClusterAgentBlocked, n.IdentityState) && lasted(&n.IdentitySince, now, r.After) {
			out = append(out, dnsClusterFact(n.NodeID, n.NodeName, "node", "prerequisites", "error",
				fmt.Sprintf("node %s cannot take part in the DNS cluster: %s", n.NodeName, n.IdentityReason)))
		}
	}
	return out, nil
}

// DNSClusterHealthStaleRule fires when the DNS cluster health poller has
// not completed a sample for After (15 minutes by default, three polls)
// while the last sample found a cluster: every other DNS cluster alert
// reads that sample, so they would all go quiet. It resolves on the next
// complete poll.
//
// ScopeKey format: "dns_cluster:health_poll:stale"
type DNSClusterHealthStaleRule struct {
	Health DNSClusterReader
	After  time.Duration
}

func (r *DNSClusterHealthStaleRule) Name() string { return RuleDNSClusterHealthStale }

func (r *DNSClusterHealthStaleRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	if r.After <= 0 {
		return nil, errors.New("alerts: dns_cluster_health_stale window must be positive")
	}
	p, err := r.Health.DNSClusterHealthPoll(ctx)
	if err != nil {
		return nil, fmt.Errorf("dns cluster health poll: %w", err)
	}
	if p.Participants == 0 || (p.LastPollAt != nil && !lasted(p.LastPollAt, now, r.After)) {
		return nil, nil
	}
	msg := "DNS cluster health has not been sampled"
	meta := map[string]any{}
	if p.LastPollAt != nil {
		msg += " for " + humanizeDuration(now.Sub(*p.LastPollAt))
		meta["last_poll_at"] = p.LastPollAt.UTC().Format(time.RFC3339)
	}
	if p.LastError != "" {
		msg += ": " + p.LastError
	}
	return []Fact{{ScopeKey: "dns_cluster:health_poll:stale", Severity: "error", Message: msg, Metadata: meta}}, nil
}

// ErrPKINotConfigured signals to CertExpiringRule that the panel runs
// in HTTP-only mode and there is no panel cert to evaluate. The rule
// degrades gracefully rather than producing a spurious failure.
var ErrPKINotConfigured = errors.New("alerts: PKI not configured")

// humanizeDuration produces a compact "Nd Mh" string for messages.
// Falls back to the stdlib formatter for sub-hour durations so we still
// get the standard "Xm" / "Xs" representation when needed.
func humanizeDuration(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	if d >= 24*time.Hour {
		days := int(d / (24 * time.Hour))
		hours := int((d % (24 * time.Hour)) / time.Hour)
		return fmt.Sprintf("%dd %dh", days, hours)
	}
	if d >= time.Hour {
		hours := int(d / time.Hour)
		minutes := int((d % time.Hour) / time.Minute)
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	return d.Round(time.Second).String()
}

// StaticProfileRule reports a node that is online but cannot accept its
// assigned kind of tenant. The offline rule covers lost heartbeats.
type StaticProfileRule struct{ Nodes NodeReader }

func (*StaticProfileRule) Name() string { return "static_profile_missing" }
func (r *StaticProfileRule) Evaluate(ctx context.Context, now time.Time) ([]Fact, error) {
	rows, err := r.Nodes.ListActiveNodesForAlerts(ctx)
	if err != nil {
		return nil, fmt.Errorf("list static nodes: %w", err)
	}
	var facts []Fact
	for _, row := range rows {
		if row.Static && !row.StaticProfile && row.LastHeartbeatAt != nil && row.LastHeartbeatAt.After(now.Add(-2*time.Minute)) {
			facts = append(facts, Fact{NodeID: &row.ID, ScopeKey: row.ID.String(), Severity: models.AlertSeverityWarn, Message: fmt.Sprintf("Static node %s did not report the static profile. Check the installed agent and profile.", row.Name)})
		}
	}
	return facts, nil
}
