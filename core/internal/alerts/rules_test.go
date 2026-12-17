package alerts_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
)

// stubNodes / stubPKI / stubEvents implement the narrow interfaces the
// rules consume. Each field is settable per-test for table-driven cases.

type stubNodes struct {
	rows []alerts.NodeRow
	err  error
}

func (s *stubNodes) ListActiveNodesForAlerts(_ context.Context) ([]alerts.NodeRow, error) {
	return s.rows, s.err
}

type stubPKI struct {
	expiry time.Time
	err    error
}

func (s *stubPKI) PanelCertExpiry(_ context.Context) (time.Time, error) {
	return s.expiry, s.err
}

type stubEvents struct {
	services     []alerts.ServiceStateRow
	orphans      []alerts.OrphanRow
	certRenewals []alerts.CertRenewalRow
	resources    []alerts.ResourceStateRow
	err          error
}

func (s *stubEvents) LatestServiceState(_ context.Context) ([]alerts.ServiceStateRow, error) {
	return s.services, s.err
}
func (s *stubEvents) UnresolvedOrphansBefore(_ context.Context, _ time.Time) ([]alerts.OrphanRow, error) {
	return s.orphans, s.err
}
func (s *stubEvents) LatestCertRenewalState(_ context.Context) ([]alerts.CertRenewalRow, error) {
	return s.certRenewals, s.err
}

// LatestResourceState filters like the real query: only rows of the
// requested state pair come back.
func (s *stubEvents) LatestResourceState(_ context.Context, eventTypes []string) ([]alerts.ResourceStateRow, error) {
	if s.err != nil {
		return nil, s.err
	}
	var out []alerts.ResourceStateRow
	for _, row := range s.resources {
		if slices.Contains(eventTypes, row.EventType) {
			out = append(out, row)
		}
	}
	return out, nil
}

func TestCertExpiringRule(t *testing.T) {
	now := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	threshold := 7 * 24 * time.Hour

	nodeA := uuid.New()
	nodeB := uuid.New()
	expSoon := now.Add(48 * time.Hour)
	expFar := now.Add(60 * 24 * time.Hour)

	cases := []struct {
		name       string
		nodes      []alerts.NodeRow
		pkiExp     time.Time
		pkiErr     error
		wantScopes []string
	}{
		{
			name: "no facts when nothing within window",
			nodes: []alerts.NodeRow{
				{ID: nodeA, Name: "a", AgentCertNotAfter: &expFar},
			},
			pkiExp: expFar,
		},
		{
			name:       "panel cert in window fires",
			nodes:      nil,
			pkiExp:     expSoon,
			wantScopes: []string{"panel"},
		},
		{
			name: "agent cert in window fires",
			nodes: []alerts.NodeRow{
				{ID: nodeA, Name: "a", AgentCertNotAfter: &expSoon},
				{ID: nodeB, Name: "b", AgentCertNotAfter: &expFar},
			},
			pkiExp:     expFar,
			wantScopes: []string{"node:" + nodeA.String() + ":agent"},
		},
		{
			name:       "PKI not configured does not break the rule",
			nodes:      []alerts.NodeRow{{ID: nodeA, Name: "a", AgentCertNotAfter: &expSoon}},
			pkiErr:     alerts.ErrPKINotConfigured,
			wantScopes: []string{"node:" + nodeA.String() + ":agent"},
		},
		{
			name:   "node without an agent cert is skipped",
			nodes:  []alerts.NodeRow{{ID: nodeA, Name: "a"}},
			pkiExp: expFar,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pki := &stubPKI{expiry: c.pkiExp, err: c.pkiErr}
			r := &alerts.CertExpiringRule{
				Nodes:     &stubNodes{rows: c.nodes},
				PKI:       pki,
				Threshold: threshold,
			}
			got, err := r.Evaluate(context.Background(), now)
			require.NoError(t, err)
			scopes := make([]string, len(got))
			for i, f := range got {
				scopes[i] = f.ScopeKey
			}
			assert.ElementsMatch(t, c.wantScopes, scopes)
		})
	}
}

func TestCertExpiringRule_RejectsBadThreshold(t *testing.T) {
	r := &alerts.CertExpiringRule{Threshold: 0}
	_, err := r.Evaluate(context.Background(), time.Now())
	assert.Error(t, err)
}

func TestServiceDownRule(t *testing.T) {
	now := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	threshold := time.Hour
	nodeA := uuid.New()

	cases := []struct {
		name string
		rows []alerts.ServiceStateRow
		want int
	}{
		{
			name: "service_up does not fire even if old",
			rows: []alerts.ServiceStateRow{
				{NodeID: nodeA, ServiceName: "nginx", EventType: "service_up", OccurredAt: now.Add(-2 * time.Hour)},
			},
		},
		{
			name: "service_down within threshold does not fire",
			rows: []alerts.ServiceStateRow{
				{NodeID: nodeA, ServiceName: "nginx", EventType: "service_down", OccurredAt: now.Add(-30 * time.Minute)},
			},
		},
		{
			name: "service_down older than threshold fires",
			rows: []alerts.ServiceStateRow{
				{NodeID: nodeA, ServiceName: "nginx", EventType: "service_down", OccurredAt: now.Add(-2 * time.Hour)},
			},
			want: 1,
		},
		{
			name: "multiple services treated independently",
			rows: []alerts.ServiceStateRow{
				{NodeID: nodeA, ServiceName: "nginx", EventType: "service_down", OccurredAt: now.Add(-2 * time.Hour)},
				{NodeID: nodeA, ServiceName: "postfix", EventType: "service_up", OccurredAt: now.Add(-30 * time.Minute)},
				{NodeID: nodeA, ServiceName: "dovecot", EventType: "service_down", OccurredAt: now.Add(-90 * time.Minute)},
			},
			want: 2,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &alerts.ServiceDownRule{
				Events:      &stubEvents{services: c.rows},
				Threshold:   threshold,
				DocsBaseURL: "https://docs.example.test/phpanel/",
			}
			got, err := r.Evaluate(context.Background(), now)
			require.NoError(t, err)
			assert.Len(t, got, c.want)
			for _, f := range got {
				assert.Equal(t, "error", f.Severity)
				assert.Equal(t, "service-health", f.Metadata["runbook_key"])
				assert.Equal(t, "alerting.html#service-health-runbook", f.Metadata["runbook_path"])
				assert.Equal(t, "https://docs.example.test/phpanel/alerting.html#service-health-runbook", f.Metadata["runbook_url"])
			}
		})
	}
}

func TestOrphanUnresolvedRule_PassesAllRows(t *testing.T) {
	now := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	nodeA := uuid.New()

	rows := []alerts.OrphanRow{
		{NodeID: nodeA, ResourceType: "domain", ResourceID: "x.com", OccurredAt: now.Add(-48 * time.Hour), Message: "orphan x.com"},
		{NodeID: nodeA, ResourceType: "database", ResourceID: "db1", OccurredAt: now.Add(-72 * time.Hour), Message: "orphan db1"},
	}
	r := &alerts.OrphanUnresolvedRule{
		Events:    &stubEvents{orphans: rows},
		Threshold: 24 * time.Hour,
	}
	got, err := r.Evaluate(context.Background(), now)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "warn", got[0].Severity)
}

func TestOrphanUnresolvedRule_PropagatesQueryError(t *testing.T) {
	stub := &stubEvents{err: errors.New("db down")}
	r := &alerts.OrphanUnresolvedRule{Events: stub, Threshold: time.Hour}
	_, err := r.Evaluate(context.Background(), time.Now())
	assert.Error(t, err)
}

func TestCertRenewalFailedRule(t *testing.T) {
	now := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	threshold := time.Hour
	nodeA := uuid.New()
	nodeB := uuid.New()

	cases := []struct {
		name         string
		rows         []alerts.CertRenewalRow
		wantScopes   []string
		wantSeverity map[string]string // scope -> severity
	}{
		{
			name: "cert_renewed latest does not fire even if old",
			rows: []alerts.CertRenewalRow{
				{NodeID: nodeA, BundleID: "b1", Domains: "x.com", EventType: "cert_renewed", OccurredAt: now.Add(-2 * time.Hour)},
			},
		},
		{
			name: "cert_renewal_failed within threshold does not fire",
			rows: []alerts.CertRenewalRow{
				{NodeID: nodeA, BundleID: "b1", Domains: "x.com", EventType: "cert_renewal_failed", OccurredAt: now.Add(-30 * time.Minute), ConsecutiveFailures: 1},
			},
		},
		{
			name: "cert_renewal_failed older than threshold fires as warn",
			rows: []alerts.CertRenewalRow{
				{NodeID: nodeA, BundleID: "b1", Domains: "x.com", EventType: "cert_renewal_failed", OccurredAt: now.Add(-2 * time.Hour), ConsecutiveFailures: 1, Severity: "warn"},
			},
			wantScopes:   []string{"node:" + nodeA.String() + ":cert_renewal:b1"},
			wantSeverity: map[string]string{"node:" + nodeA.String() + ":cert_renewal:b1": "warn"},
		},
		{
			name: "consecutive_failures>=3 escalates to error",
			rows: []alerts.CertRenewalRow{
				{NodeID: nodeA, BundleID: "b1", Domains: "x.com", EventType: "cert_renewal_failed", OccurredAt: now.Add(-2 * time.Hour), ConsecutiveFailures: 3, Severity: "warn"},
			},
			wantScopes:   []string{"node:" + nodeA.String() + ":cert_renewal:b1"},
			wantSeverity: map[string]string{"node:" + nodeA.String() + ":cert_renewal:b1": "error"},
		},
		{
			name: "event severity error escalates regardless of count",
			rows: []alerts.CertRenewalRow{
				{NodeID: nodeA, BundleID: "b1", Domains: "x.com", EventType: "cert_renewal_failed", OccurredAt: now.Add(-2 * time.Hour), ConsecutiveFailures: 1, Severity: "error"},
			},
			wantScopes:   []string{"node:" + nodeA.String() + ":cert_renewal:b1"},
			wantSeverity: map[string]string{"node:" + nodeA.String() + ":cert_renewal:b1": "error"},
		},
		{
			name: "multiple bundles tracked independently per node",
			rows: []alerts.CertRenewalRow{
				{NodeID: nodeA, BundleID: "b1", Domains: "x.com", EventType: "cert_renewal_failed", OccurredAt: now.Add(-2 * time.Hour), ConsecutiveFailures: 1},
				{NodeID: nodeA, BundleID: "b2", Domains: "y.com", EventType: "cert_renewed", OccurredAt: now.Add(-2 * time.Hour)},
				{NodeID: nodeB, BundleID: "b3", Domains: "z.com", EventType: "cert_renewal_failed", OccurredAt: now.Add(-2 * time.Hour), ConsecutiveFailures: 5},
			},
			wantScopes: []string{
				"node:" + nodeA.String() + ":cert_renewal:b1",
				"node:" + nodeB.String() + ":cert_renewal:b3",
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := &alerts.CertRenewalFailedRule{
				Events:    &stubEvents{certRenewals: c.rows},
				Threshold: threshold,
			}
			got, err := r.Evaluate(context.Background(), now)
			require.NoError(t, err)
			scopes := make([]string, len(got))
			for i, f := range got {
				scopes[i] = f.ScopeKey
			}
			assert.ElementsMatch(t, c.wantScopes, scopes)
			for _, f := range got {
				if want, ok := c.wantSeverity[f.ScopeKey]; ok {
					assert.Equal(t, want, f.Severity, "severity for %s", f.ScopeKey)
				}
			}
		})
	}
}

func TestCertRenewalFailedRule_RejectsBadThreshold(t *testing.T) {
	r := &alerts.CertRenewalFailedRule{Threshold: 0}
	_, err := r.Evaluate(context.Background(), time.Now())
	assert.Error(t, err)
}

func TestCertRenewalFailedRule_PropagatesQueryError(t *testing.T) {
	stub := &stubEvents{err: errors.New("db down")}
	r := &alerts.CertRenewalFailedRule{Events: stub, Threshold: time.Hour}
	_, err := r.Evaluate(context.Background(), time.Now())
	assert.Error(t, err)
}

func TestRuntimeDownRule(t *testing.T) {
	now := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	nodeA := uuid.New()
	events := &stubEvents{resources: []alerts.ResourceStateRow{
		{NodeID: nodeA, ResourceID: "tenant-down", EventType: "runtime_degraded", OccurredAt: now.Add(-10 * time.Minute), Message: "php 8.3 runtime for alice stopped restarting after 5 consecutive failures"},
		{NodeID: nodeA, ResourceID: "tenant-back", EventType: "runtime_recovered", OccurredAt: now.Add(-time.Minute)},
		{NodeID: nodeA, ResourceID: "example.com", EventType: "dns_zone_expiring", OccurredAt: now.Add(-time.Hour)},
	}}

	got, err := (&alerts.RuntimeDownRule{Events: events}).Evaluate(context.Background(), now)
	require.NoError(t, err)
	require.Len(t, got, 1)
	f := got[0]
	assert.Equal(t, "node:"+nodeA.String()+":runtime:tenant-down", f.ScopeKey)
	assert.Equal(t, "error", f.Severity)
	require.NotNil(t, f.NodeID)
	assert.Equal(t, nodeA, *f.NodeID)
	assert.Equal(t, "tenant-down", f.Metadata["tenant_id"])
	assert.Equal(t, "php 8.3 runtime for alice stopped restarting after 5 consecutive failures", f.Metadata["event_detail"])
	assert.Contains(t, f.Message, "php 8.3 runtime for alice")
	assert.Equal(t, alerts.RuleRuntimeDown, (&alerts.RuntimeDownRule{}).Name())
}

func TestDNSZoneExpiringRule(t *testing.T) {
	now := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	nodeA := uuid.New()
	events := &stubEvents{resources: []alerts.ResourceStateRow{
		{NodeID: nodeA, ResourceID: "example.com", EventType: "dns_zone_expiring", OccurredAt: now.Add(-5 * time.Minute)},
		{NodeID: nodeA, ResourceID: "example.net", EventType: "dns_zone_ok", OccurredAt: now.Add(-time.Minute)},
		{NodeID: nodeA, ResourceID: "tenant-1", EventType: "runtime_degraded", OccurredAt: now.Add(-time.Hour)},
	}}

	got, err := (&alerts.DNSZoneExpiringRule{Events: events}).Evaluate(context.Background(), now)
	require.NoError(t, err)
	require.Len(t, got, 1)
	f := got[0]
	assert.Equal(t, "node:"+nodeA.String()+":dns_zone:example.com", f.ScopeKey)
	assert.Equal(t, "error", f.Severity)
	assert.Equal(t, "example.com", f.Metadata["zone"])
	assert.Contains(t, f.Message, "example.com")
	assert.Equal(t, alerts.RuleDNSZoneExpiring, (&alerts.DNSZoneExpiringRule{}).Name())
}

func TestStateRulesPropagateQueryError(t *testing.T) {
	events := &stubEvents{err: errors.New("db down")}
	for _, rule := range []alerts.Rule{
		&alerts.RuntimeDownRule{Events: events},
		&alerts.DNSZoneExpiringRule{Events: events},
	} {
		_, err := rule.Evaluate(context.Background(), time.Now())
		require.Error(t, err, rule.Name())
	}
}

func TestNodeOfflineRule(t *testing.T) {
	now := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	threshold := 5 * time.Minute
	at := func(d time.Duration) *time.Time {
		ts := now.Add(-d)
		return &ts
	}
	fresh, stale, boundary, never := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	nodes := &stubNodes{rows: []alerts.NodeRow{
		{ID: fresh, Name: "fresh", LastHeartbeatAt: at(time.Minute)},
		{ID: stale, Name: "stale", LastHeartbeatAt: at(20 * time.Minute)},
		{ID: boundary, Name: "boundary", LastHeartbeatAt: at(threshold)},
		// A node that never sent a heartbeat runs without the control
		// channel; staleness says nothing about it.
		{ID: never, Name: "never"},
	}}

	got, err := (&alerts.NodeOfflineRule{Nodes: nodes, Threshold: threshold}).Evaluate(context.Background(), now)
	require.NoError(t, err)
	scopes := make([]string, 0, len(got))
	for _, f := range got {
		scopes = append(scopes, f.ScopeKey)
		assert.Equal(t, "error", f.Severity)
	}
	assert.ElementsMatch(t, []string{
		"node:" + stale.String() + ":offline",
		"node:" + boundary.String() + ":offline",
	}, scopes)
	for _, f := range got {
		if f.ScopeKey == "node:"+stale.String()+":offline" {
			assert.Equal(t, "stale", f.Metadata["node_name"])
			assert.Equal(t, now.Add(-20*time.Minute).Format(time.RFC3339), f.Metadata["last_heartbeat_at"])
			assert.Contains(t, f.Message, "stale")
		}
	}
	assert.Equal(t, alerts.RuleNodeOffline, (&alerts.NodeOfflineRule{}).Name())
}

func TestNodeOfflineRule_RejectsBadThreshold(t *testing.T) {
	_, err := (&alerts.NodeOfflineRule{Nodes: &stubNodes{}}).Evaluate(context.Background(), time.Now())
	require.Error(t, err)
}

func TestNodeOfflineRule_PropagatesQueryError(t *testing.T) {
	_, err := (&alerts.NodeOfflineRule{Nodes: &stubNodes{err: errors.New("db down")}, Threshold: time.Minute}).
		Evaluate(context.Background(), time.Now())
	require.Error(t, err)
}

type stubDNSCluster struct {
	zones   []alerts.DNSClusterZoneRow
	nodes   []alerts.DNSClusterNodeRow
	cleanup []alerts.DNSClusterCleanupRow
	poll    alerts.DNSClusterPollRow
	err     error
}

func (s *stubDNSCluster) DNSClusterHealthPoll(context.Context) (alerts.DNSClusterPollRow, error) {
	return s.poll, s.err
}

func (s *stubDNSCluster) DNSClusterZoneProblems(_ context.Context, states ...string) ([]alerts.DNSClusterZoneRow, error) {
	var rows []alerts.DNSClusterZoneRow
	for _, z := range s.zones {
		if slices.Contains(states, z.State) {
			rows = append(rows, z)
		}
	}
	return rows, s.err
}
func (s *stubDNSCluster) DNSClusterNodeProblems(context.Context) ([]alerts.DNSClusterNodeRow, error) {
	return s.nodes, s.err
}
func (s *stubDNSCluster) DNSClusterCleanupFailures(context.Context) ([]alerts.DNSClusterCleanupRow, error) {
	return s.cleanup, s.err
}

func factScopes(facts []alerts.Fact) map[string]alerts.Fact {
	out := map[string]alerts.Fact{}
	for _, f := range facts {
		out[f.ScopeKey] = f
	}
	return out
}

func dnsScope(node uuid.UUID, subject, condition string) string {
	return "node:" + node.String() + ":dns_cluster:" + subject + ":" + condition
}

func TestDNSClusterZoneMissingRule(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	n := uuid.New()
	health := &stubDNSCluster{zones: []alerts.DNSClusterZoneRow{
		{NodeID: n, NodeName: "ns2", Zone: "a.example.com", State: "missing", Reason: "the node does not serve this zone", CheckedAt: now},
		{NodeID: n, NodeName: "ns2", Zone: "b.example.com", State: "expired", Reason: "the copy expired", CheckedAt: now},
		{NodeID: n, NodeName: "ns2", Zone: "c.example.com", State: "behind", FirstLagAt: &now, CheckedAt: now},
	}}
	got, err := (&alerts.DNSClusterZoneMissingRule{Health: health}).Evaluate(t.Context(), now)
	require.NoError(t, err)
	facts := factScopes(got)
	require.Len(t, facts, 2)
	missing := facts[dnsScope(n, "a.example.com", "missing")]
	assert.Equal(t, "error", missing.Severity)
	assert.Equal(t, &n, missing.NodeID)
	assert.Contains(t, missing.Message, "a.example.com")
	assert.Contains(t, missing.Message, "ns2")
	assert.Contains(t, missing.Message, "the node does not serve this zone")
	expired := facts[dnsScope(n, "b.example.com", "expired")]
	assert.Equal(t, "error", expired.Severity)
	assert.Contains(t, expired.Message, "expired")
	assert.Equal(t, alerts.RuleDNSClusterZoneMissing, (&alerts.DNSClusterZoneMissingRule{}).Name())
}

// Lag is a warning only once it lasted 15 minutes since it was first
// observed; ahead (inconsistent) copies count as lag too.
func TestDNSClusterZoneLagRuleWindow(t *testing.T) {
	first := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	n := uuid.New()
	health := &stubDNSCluster{zones: []alerts.DNSClusterZoneRow{
		{NodeID: n, NodeName: "ns2", Zone: "a.example.com", State: "behind", Reason: "serial 1 is behind the primary's 2", FirstLagAt: &first},
		{NodeID: n, NodeName: "ns2", Zone: "b.example.com", State: "ahead", Reason: "inconsistent", FirstLagAt: &first},
		{NodeID: n, NodeName: "ns2", Zone: "c.example.com", State: "missing", FirstLagAt: &first},
	}}
	rule := &alerts.DNSClusterZoneLagRule{Health: health, Threshold: 15 * time.Minute}

	got, err := rule.Evaluate(t.Context(), first.Add(15*time.Minute-time.Second))
	require.NoError(t, err)
	assert.Empty(t, got, "lag under 15 minutes does not alert")

	got, err = rule.Evaluate(t.Context(), first.Add(15*time.Minute))
	require.NoError(t, err)
	facts := factScopes(got)
	require.Len(t, facts, 2)
	lag := facts[dnsScope(n, "a.example.com", "lag")]
	assert.Equal(t, "warn", lag.Severity)
	assert.Contains(t, lag.Message, "serial 1 is behind the primary's 2")
	assert.Equal(t, "warn", facts[dnsScope(n, "b.example.com", "lag")].Severity)
	assert.Equal(t, alerts.RuleDNSClusterZoneLag, (&alerts.DNSClusterZoneLagRule{}).Name())

	_, err = (&alerts.DNSClusterZoneLagRule{Health: health}).Evaluate(t.Context(), first)
	require.Error(t, err, "a zero threshold is refused")
}

// Failed applies, conflicts, a degraded agent and stuck cleanups are
// errors once they persisted for one poll interval; a rejected snapshot
// is final and alerts at once. A single heartbeat or a retry that
// succeeded never alerts.
func TestDNSClusterApplyFailedRule(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time {
		ts := now.Add(-d)
		return &ts
	}
	failed, fresh, rejected, conflicts, degraded, briefly, ok := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	health := &stubDNSCluster{
		nodes: []alerts.DNSClusterNodeRow{
			{NodeID: failed, NodeName: "p1", Participant: true, ApplyState: "failed", ApplyReason: "knotc commit failed", Attempts: 3, ProblemSince: ago(5 * time.Minute), IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
			{NodeID: fresh, NodeName: "p2", Participant: true, ApplyState: "failed", ApplyReason: "knotc commit failed", Attempts: 1, ProblemSince: ago(time.Minute), IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
			{NodeID: rejected, NodeName: "p3", Participant: true, ApplyState: "rejected", ApplyReason: "agent rejected the snapshot: bad key", IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
			{NodeID: conflicts, NodeName: "p4", Participant: true, ApplyState: "conflicts", ApplyReason: "2 zones conflict", Attempts: 4, ProblemSince: ago(10 * time.Minute), IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
			{NodeID: degraded, NodeName: "p5", Participant: true, ApplyState: "applied", IdentityState: "degraded", IdentityReason: "csm rules drifted; repairing", IdentitySince: now.Add(-6 * time.Minute)},
			{NodeID: briefly, NodeName: "p6", Participant: true, ApplyState: "applied", IdentityState: "degraded", IdentityReason: "peer probe failed", IdentitySince: now.Add(-30 * time.Second)},
			{NodeID: ok, NodeName: "p7", Participant: true, ApplyState: "applied", IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
		},
		cleanup: []alerts.DNSClusterCleanupRow{
			{NodeID: failed, NodeName: "p1", Zone: "gone.example.com", LastError: "the node still answers for the zone", Attempts: 4, Since: now.Add(-10 * time.Minute)},
			{NodeID: fresh, NodeName: "p2", Zone: "new.example.com", LastError: "the node still answers for the zone", Attempts: 1, Since: now.Add(-time.Minute)},
		},
	}
	got, err := (&alerts.DNSClusterApplyFailedRule{Health: health, After: 5 * time.Minute}).Evaluate(t.Context(), now)
	require.NoError(t, err)
	facts := factScopes(got)
	assert.ElementsMatch(t, []string{
		dnsScope(failed, "node", "apply_failed"),
		dnsScope(rejected, "node", "apply_failed"),
		dnsScope(conflicts, "node", "conflicts"),
		dnsScope(degraded, "node", "degraded"),
		dnsScope(failed, "gone.example.com", "cleanup"),
	}, slices.Collect(maps.Keys(facts)))
	for _, f := range got {
		assert.Equal(t, "error", f.Severity, f.ScopeKey)
	}
	assert.Contains(t, facts[dnsScope(failed, "node", "apply_failed")].Message, "knotc commit failed")
	assert.Contains(t, facts[dnsScope(degraded, "node", "degraded")].Message, "csm rules drifted; repairing")
	assert.Contains(t, facts[dnsScope(failed, "gone.example.com", "cleanup")].Message, "the node still answers for the zone")
	assert.Equal(t, alerts.RuleDNSClusterApplyFailed, (&alerts.DNSClusterApplyFailedRule{}).Name())

	_, err = (&alerts.DNSClusterApplyFailedRule{Health: health}).Evaluate(t.Context(), now)
	require.Error(t, err, "a zero window is refused")
}

// Blocked agents, a snapshot the panel cannot send (prerequisites,
// capacity) and incompatible agents are errors with the agent's reason.
// The prerequisite timeout an agent reports right after start alerts
// only if it lasts a poll interval.
func TestDNSClusterBlockedRule(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time {
		ts := now.Add(-d)
		return &ts
	}
	const port853 = "port 853 open to everyone: set firewall.tcp_in (and tcp6_in if used) explicitly without 853"
	agentBlocked, starting, applyBlocked, capacity, incompatible, ready := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	health := &stubDNSCluster{nodes: []alerts.DNSClusterNodeRow{
		{NodeID: agentBlocked, NodeName: "p1", Participant: true, ApplyState: "applied", IdentityState: "blocked", IdentityReason: port853, IdentitySince: now.Add(-5 * time.Minute)},
		{NodeID: starting, NodeName: "p2", Participant: true, ApplyState: "applied", IdentityState: "prerequisites_missing", IdentityReason: "prerequisite check timed out", IdentitySince: now.Add(-20 * time.Second)},
		{NodeID: applyBlocked, NodeName: "p3", Participant: true, ApplyState: "blocked", ApplyReason: "foreign listener on 0.0.0.0:853", Attempts: 5, ProblemSince: ago(6 * time.Minute), IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
		{NodeID: capacity, NodeName: "p4", Participant: true, ApplyState: "applied", ApplyReason: "DNS cluster snapshot capacity exceeded; reduce the proposed change", Attempts: 7, ProblemSince: ago(time.Hour), IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
		{NodeID: incompatible, NodeName: "p5", Participant: true, ApplyState: "idle", Incompatible: true, IncompatibleVersion: "1.0.0", ApplyReason: "agent 1.0.0 does not implement DNS cluster configuration", IdentityState: "unavailable", IdentitySince: now},
		{NodeID: ready, NodeName: "p6", Participant: true, ApplyState: "applied", IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
	}}
	got, err := (&alerts.DNSClusterBlockedRule{Health: health, After: 5 * time.Minute}).Evaluate(t.Context(), now)
	require.NoError(t, err)
	facts := factScopes(got)
	assert.ElementsMatch(t, []string{
		dnsScope(agentBlocked, "node", "prerequisites"),
		dnsScope(applyBlocked, "node", "blocked"),
		dnsScope(capacity, "node", "waiting"),
		dnsScope(incompatible, "node", "incompatible"),
	}, slices.Collect(maps.Keys(facts)))
	for _, f := range got {
		assert.Equal(t, "error", f.Severity, f.ScopeKey)
	}
	assert.Contains(t, facts[dnsScope(agentBlocked, "node", "prerequisites")].Message, port853)
	assert.Contains(t, facts[dnsScope(applyBlocked, "node", "blocked")].Message, "foreign listener on 0.0.0.0:853")
	assert.Contains(t, facts[dnsScope(capacity, "node", "waiting")].Message, "capacity exceeded")
	assert.Contains(t, facts[dnsScope(incompatible, "node", "incompatible")].Message, "1.0.0")
	assert.Equal(t, alerts.RuleDNSClusterBlocked, (&alerts.DNSClusterBlockedRule{}).Name())
}

// A node that reports a transfer key other than the approved one alerts
// at once because its peers still trust the approved key.
func TestDNSClusterBlockedRulePendingPin(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	pending, former, ok := uuid.New(), uuid.New(), uuid.New()
	health := &stubDNSCluster{nodes: []alerts.DNSClusterNodeRow{
		{NodeID: pending, NodeName: "ns1", Participant: true, ApplyState: "applied", PendingPin: true, IdentityState: "ready", IdentitySince: now},
		{NodeID: former, NodeName: "old", ApplyState: "applied", PendingPin: true, IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
		{NodeID: ok, NodeName: "ns2", Participant: true, ApplyState: "applied", IdentityState: "ready", IdentitySince: now.Add(-time.Hour)},
	}}
	got, err := (&alerts.DNSClusterBlockedRule{Health: health, After: 5 * time.Minute}).Evaluate(t.Context(), now)
	require.NoError(t, err)
	facts := factScopes(got)
	assert.ElementsMatch(t, []string{dnsScope(pending, "node", "pin_pending")}, slices.Collect(maps.Keys(facts)))
	f := facts[dnsScope(pending, "node", "pin_pending")]
	assert.Equal(t, "error", f.Severity)
	assert.Contains(t, f.Message, "ns1")
	assert.Contains(t, f.Message, "new transfer key")
}

// Nodes that left the cluster only alert for a cleanup snapshot they
// fail or reject; their agent's prerequisites and other states do not.
func TestDNSClusterRulesForFormerMembers(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	rejected, failing, waiting := uuid.New(), uuid.New(), uuid.New()
	health := &stubDNSCluster{nodes: []alerts.DNSClusterNodeRow{
		{NodeID: rejected, NodeName: "c1", ApplyState: "rejected", ApplyReason: "agent rejected the snapshot: bad peer",
			IdentityState: "prerequisites_missing", IdentityReason: "port 853 open to everyone", IdentitySince: since},
		{NodeID: failing, NodeName: "c2", ApplyState: "failed", ApplyReason: "knotc commit failed", Attempts: 4, ProblemSince: &since,
			IdentityState: "degraded", IdentityReason: "csm rules drifted", IdentitySince: since},
		{NodeID: waiting, NodeName: "c3", ApplyState: "waiting", ApplyReason: "CSM firewall is not enabled", Attempts: 4, ProblemSince: &since,
			Incompatible: true, IncompatibleVersion: "1.0.0", IdentityState: "blocked", IdentitySince: since},
	}}
	got, err := (&alerts.DNSClusterApplyFailedRule{Health: health, After: 5 * time.Minute}).Evaluate(t.Context(), now)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{
		dnsScope(rejected, "node", "apply_failed"),
		dnsScope(failing, "node", "apply_failed"),
	}, slices.Collect(maps.Keys(factScopes(got))))
	got, err = (&alerts.DNSClusterBlockedRule{Health: health, After: 5 * time.Minute}).Evaluate(t.Context(), now)
	require.NoError(t, err)
	assert.Empty(t, got)
}

// A copy whose state stays unknown, because its node or its primary
// cannot be read or the zone never reached its primary, alerts once per
// node after the window: an error when the node holds a zone's primary
// copy, a warning on a node that only holds secondary copies. A short
// restart of the primary never alerts.
func TestDNSClusterZoneUnknownRule(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time {
		ts := now.Add(-d)
		return &ts
	}
	const unread = "zone health of node ns1 could not be read: knotc: connection refused"
	primary, secondary, brief, unpublished := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	health := &stubDNSCluster{zones: []alerts.DNSClusterZoneRow{
		{NodeID: primary, NodeName: "ns1", Zone: "a.example.com", State: "unknown", Reason: unread, Primary: true, FirstUnknownAt: ago(16 * time.Minute), CheckedAt: now},
		{NodeID: primary, NodeName: "ns1", Zone: "b.example.com", State: "unknown", Reason: "first transfer pending", FirstUnknownAt: ago(20 * time.Minute), CheckedAt: now},
		{NodeID: secondary, NodeName: "ns2", Zone: "a.example.com", State: "unknown", Reason: "the primary's " + unread, CheckedAt: now, FirstUnknownAt: ago(20 * time.Minute)},
		{NodeID: brief, NodeName: "ns3", Zone: "c.example.com", State: "unknown", Reason: unread, Primary: true, FirstUnknownAt: ago(10 * time.Minute), CheckedAt: now},
		{NodeID: unpublished, NodeName: "ns4", Zone: "d.example.com", State: "unknown", Reason: "not yet published on its primary", Primary: true, FirstUnknownAt: ago(15 * time.Minute), CheckedAt: now},
		{NodeID: unpublished, NodeName: "ns4", Zone: "e.example.com", State: "missing", Reason: "the primary does not serve this zone", Primary: true},
	}}
	rule := &alerts.DNSClusterZoneUnknownRule{Health: health, After: 15 * time.Minute}
	got, err := rule.Evaluate(t.Context(), now.Add(time.Hour))
	require.NoError(t, err)
	facts := factScopes(got)
	assert.ElementsMatch(t, []string{
		dnsScope(primary, "node", "unknown"),
		dnsScope(secondary, "node", "unknown"),
		dnsScope(unpublished, "node", "unknown"),
	}, slices.Collect(maps.Keys(facts)))

	p := facts[dnsScope(primary, "node", "unknown")]
	assert.Equal(t, "error", p.Severity)
	assert.Equal(t, &primary, p.NodeID)
	assert.Contains(t, p.Message, "ns1")
	assert.Contains(t, p.Message, "2 zones")
	assert.Contains(t, p.Message, "20m")
	assert.Contains(t, p.Message, "b.example.com")
	assert.Contains(t, p.Message, "first transfer pending")
	assert.NotContains(t, p.Message, unread)
	assert.Equal(t, 2, p.Metadata["zones"])

	s := facts[dnsScope(secondary, "node", "unknown")]
	assert.Equal(t, "warn", s.Severity, "secondary copies keep answering")
	assert.Contains(t, s.Message, "1 zone")

	u := facts[dnsScope(unpublished, "node", "unknown")]
	assert.Equal(t, "error", u.Severity)
	assert.Contains(t, u.Message, "d.example.com")
	assert.Contains(t, u.Message, "not yet published on its primary")

	// The last poll saw at most 14 minutes of unknown samples. A stalled
	// poller must not turn those observations into a zone outage.
	for i := range health.zones {
		health.zones[i].CheckedAt = now.Add(-6 * time.Minute)
	}
	got, err = rule.Evaluate(t.Context(), now.Add(time.Hour))
	require.NoError(t, err)
	assert.Empty(t, got, "nothing has been unknown for the window yet")
	assert.Equal(t, alerts.RuleDNSClusterZoneUnknown, rule.Name())

	_, err = (&alerts.DNSClusterZoneUnknownRule{Health: health}).Evaluate(t.Context(), now)
	require.Error(t, err, "a zero window is refused")
}

func TestDNSClusterRulesPropagateQueryError(t *testing.T) {
	health := &stubDNSCluster{err: errors.New("db down")}
	for _, rule := range []alerts.Rule{
		&alerts.DNSClusterZoneMissingRule{Health: health},
		&alerts.DNSClusterZoneLagRule{Health: health, Threshold: time.Minute},
		&alerts.DNSClusterZoneUnknownRule{Health: health, After: time.Minute},
		&alerts.DNSClusterApplyFailedRule{Health: health, After: time.Minute},
		&alerts.DNSClusterBlockedRule{Health: health, After: time.Minute},
	} {
		_, err := rule.Evaluate(t.Context(), time.Now())
		require.Error(t, err, rule.Name())
	}
}

func TestDNSClusterHealthStaleRule(t *testing.T) {
	now := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) *time.Time { v := now.Add(-ago); return &v }
	rule := func(poll alerts.DNSClusterPollRow) []alerts.Fact {
		t.Helper()
		got, err := (&alerts.DNSClusterHealthStaleRule{Health: &stubDNSCluster{poll: poll}, After: 15 * time.Minute}).Evaluate(t.Context(), now)
		require.NoError(t, err)
		return got
	}
	assert.Empty(t, rule(alerts.DNSClusterPollRow{LastPollAt: at(5 * time.Minute), Participants: 3}), "a recent poll")
	assert.Empty(t, rule(alerts.DNSClusterPollRow{LastPollAt: at(time.Hour)}), "no cluster to watch")

	got := rule(alerts.DNSClusterPollRow{LastPollAt: at(20 * time.Minute), LastError: "read zone health: timeout", Participants: 3})
	require.Len(t, got, 1)
	assert.Equal(t, "dns_cluster:health_poll:stale", got[0].ScopeKey)
	assert.Equal(t, "error", got[0].Severity)
	assert.Nil(t, got[0].NodeID)
	assert.Contains(t, got[0].Message, "20m")
	assert.Contains(t, got[0].Message, "read zone health: timeout")
	assert.Equal(t, alerts.RuleDNSClusterHealthStale, (&alerts.DNSClusterHealthStaleRule{}).Name())

	_, err := (&alerts.DNSClusterHealthStaleRule{Health: &stubDNSCluster{}}).Evaluate(t.Context(), now)
	require.Error(t, err, "a window is required")
	_, err = (&alerts.DNSClusterHealthStaleRule{Health: &stubDNSCluster{err: errors.New("db down")}, After: time.Minute}).Evaluate(t.Context(), now)
	require.Error(t, err)
}

func TestStaticProfileMissing(t *testing.T) {
	now := time.Now()
	stale := now.Add(-3 * time.Minute)
	id := uuid.New()
	nodes := &stubNodes{rows: []alerts.NodeRow{{ID: id, Static: true, LastHeartbeatAt: &now}, {ID: uuid.New(), LastHeartbeatAt: &now}, {ID: uuid.New(), Static: true, LastHeartbeatAt: &stale}}}
	rule := &alerts.StaticProfileRule{Nodes: nodes}
	require.Equal(t, "static_profile_missing", rule.Name())
	facts, err := rule.Evaluate(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, facts, 1)
	require.Equal(t, id, *facts[0].NodeID)
	require.Equal(t, "warn", facts[0].Severity)
	nodes.rows[0].StaticProfile = true
	facts, err = rule.Evaluate(t.Context(), now)
	require.NoError(t, err)
	require.Empty(t, facts)
}
