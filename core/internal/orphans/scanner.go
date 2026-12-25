package orphans

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// Well-known event types emitted by the scanner. Panel dashboards and
// alerting rules key off these strings, so keep them stable.
const (
	EventOrphanDetected  = "orphan_detected"
	EventResourceMissing = "resource_missing"
	EventScanFailed      = "orphan_scan_failed"
)

// listTimeout bounds one inventory call. Nodes are visited one after another,
// so one that never answers would end the scan for the rest.
const listTimeout = 30 * time.Second

// ScannableNode is the subset of a Node the Scanner needs: an id for
// events + a way to dial the agent.
type ScannableNode struct {
	ID       uuid.UUID
	AgentURL string
}

// AgentLister is the narrow interface the scanner uses to fetch the
// agent's resource inventory. Matches agentclient.Client.ListResources
// so the real client drops straight in; stubs are trivial for tests.
type AgentLister interface {
	ListResources(ctx context.Context) (*agentv1.ListResourcesResponse, error)
	Close() error
}

// PanelLister returns the panel's authoritative view of which
// resources SHOULD exist on nodeID, covering every resource kind the
// agent's ListResources reports.
type PanelLister func(ctx context.Context, nodeID uuid.UUID) ([]Ref, error)

// HealthChecker reports whether a node's last heartbeat is fresh
// enough that the scanner should bother reaching out to it. Offline
// nodes are skipped: their view is probably stale and they might
// not respond anyway.
type HealthChecker func(ctx context.Context, nodeID uuid.UUID) (bool, error)

// NodeDialer opens a gRPC client to node. The returned client is
// owned by the caller (the Scanner), which will Close() after the
// scan finishes.
type NodeDialer func(ctx context.Context, node ScannableNode) (AgentLister, error)

// EventEmitter stores scan-originated events so operators see them
// in the same feed agents push into. Implementations wrap a
// NodeEventRepo.
type EventEmitter func(ctx context.Context, ev *models.NodeEvent) error

// DriftKey is one finding of a scan: the event type it was reported as and
// the resource it is about.
type DriftKey struct {
	EventType string
	Ref       Ref
}

// StaleResolver resolves every unresolved orphan_detected /
// resource_missing event on nodeID whose finding is not in current, the
// complete drift a scan of that node just found. Findings received after
// startedAt are newer than the inventories and must survive this scan.
type StaleResolver func(ctx context.Context, nodeID uuid.UUID, current []DriftKey, startedAt time.Time) (int64, error)

// ScannerDeps bundles the Scanner's injection points. Using a struct
// rather than positional arguments keeps construction readable as
// the list grows.
type ScannerDeps struct {
	ListNodes      func(ctx context.Context) ([]ScannableNode, error)
	PanelResources PanelLister
	IsHealthy      HealthChecker
	Dial           NodeDialer
	Emit           EventEmitter
	ResolveStale   StaleResolver
	// ScanStartedAt uses the event store's clock, so its cutoff compares
	// correctly with received_at even when the panel's clock differs.
	ScanStartedAt func(context.Context) (time.Time, error)
	// Repair, when set, re-sends the panel state of each account with a
	// resource the agent does not report, naming the domains of its
	// missing mailboxes. Optional.
	Repair   func(accountID uuid.UUID, mailDomains ...string)
	Interval time.Duration
	Logger   *slog.Logger

	// nowFn is an overridable clock used by tests. Production
	// leaves it nil so time.Now is used.
	nowFn func() time.Time
}

// Scanner orchestrates periodic orphan scans across every reachable
// node in the fleet. A single instance runs one scan at a time; if a
// scan takes longer than Interval the next tick is absorbed by the
// ticker so scans never overlap.
type Scanner struct {
	deps ScannerDeps
}

// NewScanner constructs a Scanner. Every dependency on ScannerDeps
// (except nowFn and Logger) must be non-nil — missing function
// pointers surface here rather than as nil-pointer panics at scan
// time.
func NewScanner(deps ScannerDeps) (*Scanner, error) {
	if deps.ListNodes == nil {
		return nil, errors.New("orphans: ListNodes is required")
	}
	if deps.PanelResources == nil {
		return nil, errors.New("orphans: PanelResources is required")
	}
	if deps.IsHealthy == nil {
		return nil, errors.New("orphans: IsHealthy is required")
	}
	if deps.Dial == nil {
		return nil, errors.New("orphans: Dial is required")
	}
	if deps.Emit == nil {
		return nil, errors.New("orphans: Emit is required")
	}
	if deps.ResolveStale == nil {
		return nil, errors.New("orphans: ResolveStale is required")
	}
	if deps.ScanStartedAt == nil {
		return nil, errors.New("orphans: ScanStartedAt is required")
	}
	if deps.Interval <= 0 {
		return nil, fmt.Errorf("orphans: Interval must be positive, got %s", deps.Interval)
	}
	if deps.Logger == nil {
		deps.Logger = slog.Default()
	}
	if deps.nowFn == nil {
		deps.nowFn = time.Now
	}
	return &Scanner{deps: deps}, nil
}

// Run blocks until ctx is canceled, kicking off one Scan per tick.
// It does NOT run a scan on entry — agent startup churn means the
// immediate scan would produce spurious drift until agents have had
// their first heartbeat. Waiting one interval is the price of a
// quieter alerting feed.
func (s *Scanner) Run(ctx context.Context) {
	ticker := time.NewTicker(s.deps.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Scan(ctx); err != nil {
				s.deps.Logger.Error("orphan scan iteration failed", "error", err)
			}
		}
	}
}

// Scan runs a single pass across all nodes. Exposed (not just called
// from Run) so operators can trigger an out-of-schedule scan via an
// admin endpoint later without having to reach into the loop.
func (s *Scanner) Scan(ctx context.Context) error {
	nodes, err := s.deps.ListNodes(ctx)
	if err != nil {
		return fmt.Errorf("list nodes: %w", err)
	}
	for _, node := range nodes {
		s.scanNode(ctx, node)
	}
	return nil
}

// scanNode handles one node's scan. Errors are logged and turned
// into orphan_scan_failed events so operators see them — they do
// not abort the outer loop, because a single unreachable agent
// should not block the rest of the fleet from being reconciled.
func (s *Scanner) scanNode(ctx context.Context, node ScannableNode) {
	fresh, err := s.deps.IsHealthy(ctx, node.ID)
	if err != nil {
		s.deps.Logger.Warn("orphan scan health check failed",
			"node_id", node.ID, "error", err)
		return
	}
	if !fresh {
		return // offline; skip silently
	}
	startedAt, err := s.deps.ScanStartedAt(ctx)
	if err != nil {
		s.emitScanFailed(ctx, node.ID, "event_clock", err)
		return
	}

	client, err := s.deps.Dial(ctx, node)
	if err != nil {
		s.emitScanFailed(ctx, node.ID, "dial", err)
		return
	}
	defer func() { _ = client.Close() }()

	callCtx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	agentResp, err := client.ListResources(callCtx)
	if err != nil {
		s.emitScanFailed(ctx, node.ID, "list_resources", err)
		return
	}
	agentRefs := refsFromProto(agentResp.GetResources())

	panelRefs, err := s.deps.PanelResources(ctx, node.ID)
	if err != nil {
		s.emitScanFailed(ctx, node.ID, "panel_resources", err)
		return
	}

	diff := Diff(panelRefs, agentRefs)

	current := make([]DriftKey, 0, len(diff.AgentOnly)+len(diff.PanelOnly))
	for _, r := range diff.AgentOnly {
		if err := s.emit(ctx, node.ID, EventOrphanDetected, models.EventSeverityWarn, r,
			"resource exists on agent but not in panel"); err != nil {
			return
		}
		current = append(current, DriftKey{EventType: EventOrphanDetected, Ref: r})
	}
	for _, r := range diff.PanelOnly {
		if err := s.emit(ctx, node.ID, EventResourceMissing, models.EventSeverityWarn, r,
			"resource in panel but not reported by agent"); err != nil {
			return
		}
		current = append(current, DriftKey{EventType: EventResourceMissing, Ref: r})
	}
	s.repairMissing(diff.PanelOnly)

	// Only older findings can be resolved from these inventories. Events
	// arriving during the scan may describe changes after either snapshot.
	resolved, err := s.deps.ResolveStale(ctx, node.ID, current, startedAt)
	if err != nil {
		s.deps.Logger.Warn("resolve stale orphan events failed",
			"node_id", node.ID, "error", err)
		return
	}
	if resolved > 0 {
		s.deps.Logger.Info("resolved stale orphan events",
			"node_id", node.ID, "resolved", resolved)
	}
}

// repairMissing hands every account with a resource missing on the agent to
// the repairer once. The scan is the recovery for changes lost after the
// panel's own retries ended, including across a panel restart. A missing
// mailbox is created again, so its domain is owed mail DNS like a new one.
func (s *Scanner) repairMissing(missing []Ref) {
	if s.deps.Repair == nil {
		return
	}
	var accounts []uuid.UUID
	mailDomains := make(map[uuid.UUID][]string)
	for _, r := range missing {
		id, err := uuid.Parse(r.TenantID)
		if err != nil {
			continue
		}
		if _, seen := mailDomains[id]; !seen {
			accounts = append(accounts, id)
			mailDomains[id] = nil
		}
		if at := strings.LastIndexByte(r.ResourceID, '@'); r.ResourceType == "email" && at >= 0 {
			mailDomains[id] = append(mailDomains[id], r.ResourceID[at+1:])
		}
	}
	for _, id := range accounts {
		s.deps.Repair(id, mailDomains[id]...)
	}
}

// emit builds a NodeEvent for a single diff entry. event_id is
// deterministic across runs so repeated scans that find the same
// drift land on one node_events row — operators see the drift once,
// not every 10 minutes.
func (s *Scanner) emit(ctx context.Context, nodeID uuid.UUID, eventType, severity string, ref Ref, message string) error {
	ev := &models.NodeEvent{
		NodeID:       nodeID,
		EventID:      scanEventID(eventType, ref),
		EventType:    eventType,
		Severity:     severity,
		ResourceType: ref.ResourceType,
		ResourceID:   ref.ResourceID,
		Message:      message,
		Metadata:     encodeMetadata(map[string]string{"tenant_id": ref.TenantID}),
		OccurredAt:   s.deps.nowFn(),
	}
	if err := s.deps.Emit(ctx, ev); err != nil {
		s.deps.Logger.Warn("emit orphan event failed",
			"node_id", nodeID, "event_type", eventType, "error", err)
		return err
	}
	return nil
}

// emitScanFailed emits a single event summarising a scan-time error
// for the given node. Phase-grained rather than per-resource because
// the failure is node-wide: we didn't even get an agent response.
func (s *Scanner) emitScanFailed(ctx context.Context, nodeID uuid.UUID, phase string, cause error) {
	ev := &models.NodeEvent{
		NodeID:     nodeID,
		EventID:    "orphan-scan-" + phase + "-" + s.deps.nowFn().UTC().Format("20060102T150405"),
		EventType:  EventScanFailed,
		Severity:   models.EventSeverityWarn,
		Message:    fmt.Sprintf("orphan scan failed in %s phase: %v", phase, cause),
		Metadata:   encodeMetadata(map[string]string{"phase": phase, "error": cause.Error()}),
		OccurredAt: s.deps.nowFn(),
	}
	if err := s.deps.Emit(ctx, ev); err != nil {
		s.deps.Logger.Warn("emit scan-failed event also failed",
			"node_id", nodeID, "original_phase", phase, "error", err)
	}
}

// scanEventID produces a stable identifier so repeated scans finding
// the same drift collapse to one row in node_events (the DB's
// (node_id, event_id) unique index dedupes). Using a hash-free
// composition keeps event_id human-readable in the admin UI.
func scanEventID(eventType string, ref Ref) string {
	return "scan:" + eventType + ":" + ref.TenantID + ":" + ref.ResourceType + ":" + ref.ResourceID
}

// refsFromProto converts the agent's wire-format list into the
// orphans package's node-local Ref type. Nil refs (shouldn't happen
// but defend anyway) are skipped.
func refsFromProto(p []*agentv1.ResourceRef) []Ref {
	if len(p) == 0 {
		return nil
	}
	out := make([]Ref, 0, len(p))
	for _, r := range p {
		if r == nil {
			continue
		}
		out = append(out, Ref{
			TenantID:     r.GetTenantId(),
			ResourceType: r.GetResourceType(),
			ResourceID:   r.GetResourceId(),
		})
	}
	return out
}

// encodeMetadata mirrors the helper in internal/control so event
// metadata is encoded consistently regardless of which subsystem
// emits. Kept unexported — callers use it indirectly via emit().
func encodeMetadata(m map[string]string) json.RawMessage {
	if len(m) == 0 {
		return json.RawMessage("{}")
	}
	// Sort keys so the output is stable across runs. Callers treat
	// metadata as opaque but stable ordering keeps snapshot tests
	// and logs clean.
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var sb strings.Builder
	sb.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		vb, _ := json.Marshal(m[k])
		sb.Write(kb)
		sb.WriteByte(':')
		sb.Write(vb)
	}
	sb.WriteByte('}')
	return json.RawMessage(sb.String())
}
