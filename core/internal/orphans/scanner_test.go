package orphans_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/orphans"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// fakeAgent returns a canned ListResources response and records
// whether Close was called.
type fakeAgent struct {
	resp   *agentv1.ListResourcesResponse
	err    error
	closed bool
}

func (f *fakeAgent) ListResources(_ context.Context) (*agentv1.ListResourcesResponse, error) {
	return f.resp, f.err
}
func (f *fakeAgent) Close() error { f.closed = true; return nil }

// eventRecorder captures every event the scanner emits.
type eventRecorder struct {
	mu     sync.Mutex
	events []models.NodeEvent
}

func (e *eventRecorder) emit(_ context.Context, ev *models.NodeEvent) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, *ev)
	return nil
}

func (e *eventRecorder) snapshot() []models.NodeEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]models.NodeEvent, len(e.events))
	copy(out, e.events)
	return out
}

// resolveRecorder captures what the scanner asks the StaleResolver to keep.
type resolveRecorder struct {
	mu    sync.Mutex
	calls [][]orphans.DriftKey
}

func (r *resolveRecorder) resolve(_ context.Context, _ uuid.UUID, current []orphans.DriftKey, _ time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, append([]orphans.DriftKey(nil), current...))
	return 0, nil
}

func (r *resolveRecorder) snapshot() [][]orphans.DriftKey {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]orphans.DriftKey(nil), r.calls...)
}

func noopResolve(context.Context, uuid.UUID, []orphans.DriftKey, time.Time) (int64, error) {
	return 0, nil
}

func testScanStartedAt(context.Context) (time.Time, error) { return time.Now(), nil }

// baseScanner builds a Scanner wired to deterministic stubs. Tests
// override individual fields on the returned ScannerDeps, then call
// orphans.NewScanner themselves. This keeps each test's intent
// visible rather than hidden behind a builder mini-DSL.
func baseScanner(t *testing.T, recorder *eventRecorder, node orphans.ScannableNode, agent orphans.AgentLister, panelRefs []orphans.Ref) *orphans.Scanner {
	t.Helper()
	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes: func(_ context.Context) ([]orphans.ScannableNode, error) {
			return []orphans.ScannableNode{node}, nil
		},
		PanelResources: func(_ context.Context, _ uuid.UUID) ([]orphans.Ref, error) {
			return panelRefs, nil
		},
		IsHealthy: func(_ context.Context, _ uuid.UUID) (bool, error) { return true, nil },
		Dial: func(_ context.Context, _ orphans.ScannableNode) (orphans.AgentLister, error) {
			return agent, nil
		},
		Emit:          recorder.emit,
		ResolveStale:  noopResolve,
		ScanStartedAt: testScanStartedAt,
		Interval:      time.Hour, // ticker irrelevant for Scan() calls
		Logger:        quietLogger(),
	})
	if err != nil {
		t.Fatalf("new scanner: %v", err)
	}
	return s
}

func TestNewScanner_RejectsMissingDeps(t *testing.T) {
	full := func() orphans.ScannerDeps {
		return orphans.ScannerDeps{
			ListNodes:      func(context.Context) ([]orphans.ScannableNode, error) { return nil, nil },
			PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) { return nil, nil },
			IsHealthy:      func(context.Context, uuid.UUID) (bool, error) { return true, nil },
			Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
				return nil, nil
			},
			Emit:          func(context.Context, *models.NodeEvent) error { return nil },
			ResolveStale:  noopResolve,
			ScanStartedAt: testScanStartedAt,
			Interval:      time.Second,
			Logger:        quietLogger(),
		}
	}
	mustFail := func(t *testing.T, d orphans.ScannerDeps, name string) {
		t.Helper()
		if _, err := orphans.NewScanner(d); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	d := full()
	d.ListNodes = nil
	mustFail(t, d, "ListNodes")

	d = full()
	d.PanelResources = nil
	mustFail(t, d, "PanelResources")

	d = full()
	d.IsHealthy = nil
	mustFail(t, d, "IsHealthy")

	d = full()
	d.Dial = nil
	mustFail(t, d, "Dial")

	d = full()
	d.Emit = nil
	mustFail(t, d, "Emit")

	d = full()
	d.ResolveStale = nil
	mustFail(t, d, "ResolveStale")

	d = full()
	d.ScanStartedAt = nil
	mustFail(t, d, "ScanStartedAt")

	d = full()
	d.Interval = 0
	mustFail(t, d, "Interval=0")
}

func TestScan_NoDriftEmitsNoEvents(t *testing.T) {
	node := orphans.ScannableNode{ID: uuid.New(), AgentURL: "agent:1"}
	rec := &eventRecorder{}

	identical := []*agentv1.ResourceRef{
		{TenantId: "t1", ResourceType: "tenant", ResourceId: "t1"},
		{TenantId: "t1", ResourceType: "domain", ResourceId: "example.com"},
	}
	agent := &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: identical}}

	panel := []orphans.Ref{
		{TenantID: "t1", ResourceType: "tenant", ResourceID: "t1"},
		{TenantID: "t1", ResourceType: "domain", ResourceID: "example.com"},
	}

	s := baseScanner(t, rec, node, agent, panel)
	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan: %v", err)
	}

	if got := rec.snapshot(); len(got) != 0 {
		t.Errorf("no-drift scan emitted %d events: %+v", len(got), got)
	}
	if !agent.closed {
		t.Error("agent client must be Close'd after scan")
	}
}

func TestScan_AgentSideOrphanEmitsEvent(t *testing.T) {
	node := orphans.ScannableNode{ID: uuid.New(), AgentURL: "agent:1"}
	rec := &eventRecorder{}

	agent := &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: []*agentv1.ResourceRef{
		{TenantId: "t1", ResourceType: "tenant", ResourceId: "t1"},
		{TenantId: "t1", ResourceType: "domain", ResourceId: "leftover.com"},
	}}}

	panel := []orphans.Ref{
		{TenantID: "t1", ResourceType: "tenant", ResourceID: "t1"},
	}

	s := baseScanner(t, rec, node, agent, panel)
	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan: %v", err)
	}

	evs := rec.snapshot()
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d: %+v", len(evs), evs)
	}
	if evs[0].EventType != orphans.EventOrphanDetected {
		t.Errorf("event_type: want %s, got %s", orphans.EventOrphanDetected, evs[0].EventType)
	}
	if evs[0].Severity != models.EventSeverityWarn {
		t.Errorf("severity: want warn, got %s", evs[0].Severity)
	}
	if evs[0].ResourceType != "domain" || evs[0].ResourceID != "leftover.com" {
		t.Errorf("resource not attached: %+v", evs[0])
	}
}

func TestScan_PanelOnlyResourceEmitsMissingEvent(t *testing.T) {
	node := orphans.ScannableNode{ID: uuid.New(), AgentURL: "agent:1"}
	rec := &eventRecorder{}

	agent := &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: []*agentv1.ResourceRef{
		{TenantId: "t1", ResourceType: "tenant", ResourceId: "t1"},
	}}}

	panel := []orphans.Ref{
		{TenantID: "t1", ResourceType: "tenant", ResourceID: "t1"},
		{TenantID: "t1", ResourceType: "database", ResourceID: "wp_db"},
	}

	s := baseScanner(t, rec, node, agent, panel)
	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan: %v", err)
	}

	evs := rec.snapshot()
	if len(evs) != 1 {
		t.Fatalf("expected 1 event, got %d", len(evs))
	}
	if evs[0].EventType != orphans.EventResourceMissing {
		t.Errorf("event_type: want %s, got %s", orphans.EventResourceMissing, evs[0].EventType)
	}
}

func TestScan_SkipsUnhealthyNode(t *testing.T) {
	// Agent and panel disagree wildly; but the node is unhealthy, so
	// the scanner must walk away without emitting anything AND
	// without dialing the agent.
	dialCalled := false
	agent := &fakeAgent{}
	panel := []orphans.Ref{{TenantID: "t1", ResourceType: "tenant", ResourceID: "t1"}}

	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes: func(context.Context) ([]orphans.ScannableNode, error) {
			return []orphans.ScannableNode{{ID: uuid.New()}}, nil
		},
		PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) {
			return panel, nil
		},
		IsHealthy: func(context.Context, uuid.UUID) (bool, error) { return false, nil },
		Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
			dialCalled = true
			return agent, nil
		},
		Emit:          func(context.Context, *models.NodeEvent) error { return nil },
		ResolveStale:  noopResolve,
		ScanStartedAt: testScanStartedAt,
		Interval:      time.Hour, Logger: quietLogger(),
	})
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if dialCalled {
		t.Error("unhealthy node must be skipped without dialing its agent")
	}
}

func TestScan_AgentDialFailureEmitsScanFailedEvent(t *testing.T) {
	nodeID := uuid.New()
	rec := &eventRecorder{}

	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes: func(context.Context) ([]orphans.ScannableNode, error) {
			return []orphans.ScannableNode{{ID: nodeID, AgentURL: "agent:1"}}, nil
		},
		PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) { return nil, nil },
		IsHealthy:      func(context.Context, uuid.UUID) (bool, error) { return true, nil },
		Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
			return nil, errors.New("connection refused")
		},
		Emit:          rec.emit,
		ResolveStale:  noopResolve,
		ScanStartedAt: testScanStartedAt,
		Interval:      time.Hour, Logger: quietLogger(),
	})
	if err != nil {
		t.Fatalf("new: %v", err)
	}

	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan: %v", err)
	}

	evs := rec.snapshot()
	if len(evs) != 1 {
		t.Fatalf("expected 1 scan-failed event, got %d", len(evs))
	}
	if evs[0].EventType != orphans.EventScanFailed {
		t.Errorf("event_type: want %s, got %s", orphans.EventScanFailed, evs[0].EventType)
	}
}

func TestScan_RepeatedDriftDedupesViaStableEventID(t *testing.T) {
	// Same drift detected on two consecutive scans. Because the
	// scanner computes event_id deterministically from (type, ref),
	// the DB's (node_id, event_id) unique index would dedupe. The
	// test asserts the event_ids match across runs.
	node := orphans.ScannableNode{ID: uuid.New(), AgentURL: "agent:1"}
	rec := &eventRecorder{}

	agent := &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: []*agentv1.ResourceRef{
		{TenantId: "t1", ResourceType: "tenant", ResourceId: "t1"},
		{TenantId: "t1", ResourceType: "domain", ResourceId: "x.example.com"},
	}}}
	panel := []orphans.Ref{{TenantID: "t1", ResourceType: "tenant", ResourceID: "t1"}}

	s := baseScanner(t, rec, node, agent, panel)

	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan 1: %v", err)
	}
	// The fakeAgent was Close()d; reset for the second scan.
	agent.closed = false
	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan 2: %v", err)
	}

	evs := rec.snapshot()
	if len(evs) != 2 {
		t.Fatalf("two scans should emit two events (recorder doesn't dedup), got %d", len(evs))
	}
	if evs[0].EventID != evs[1].EventID {
		t.Errorf("event_id not stable across scans: %q vs %q", evs[0].EventID, evs[1].EventID)
	}
}

func TestScan_HandsCompleteDriftToResolver(t *testing.T) {
	// The resolver closes every open drift row the scan did not
	// reproduce, so it must receive exactly the findings of this scan:
	// a missing entry would resolve live drift, an extra one would keep
	// stale drift open.
	node := orphans.ScannableNode{ID: uuid.New(), AgentURL: "agent:1"}
	agent := &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: []*agentv1.ResourceRef{
		{TenantId: "t1", ResourceType: "tenant", ResourceId: "t1"},
		{TenantId: "t1", ResourceType: "cron_job", ResourceId: "job-1"},
	}}}
	panel := []orphans.Ref{
		{TenantID: "t1", ResourceType: "tenant", ResourceID: "t1"},
		{TenantID: "t1", ResourceType: "subdomain", ResourceID: "blog.example.com"},
	}
	resolver := &resolveRecorder{}
	storeTime := time.Unix(1, 0) // Deliberately different from the panel clock.
	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes:      func(context.Context) ([]orphans.ScannableNode, error) { return []orphans.ScannableNode{node}, nil },
		PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) { return panel, nil },
		IsHealthy:      func(context.Context, uuid.UUID) (bool, error) { return true, nil },
		Dial:           func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) { return agent, nil },
		Emit:           (&eventRecorder{}).emit,
		ResolveStale: func(ctx context.Context, id uuid.UUID, current []orphans.DriftKey, startedAt time.Time) (int64, error) {
			if !startedAt.Equal(storeTime) {
				t.Errorf("resolver cutoff must use the event store's clock: got %s", startedAt)
			}
			return resolver.resolve(ctx, id, current, startedAt)
		},
		ScanStartedAt: func(context.Context) (time.Time, error) { return storeTime, nil },
		Interval:      time.Hour,
		Logger:        quietLogger(),
	})
	if err != nil {
		t.Fatalf("new scanner: %v", err)
	}
	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan: %v", err)
	}

	calls := resolver.snapshot()
	if len(calls) != 1 {
		t.Fatalf("expected one resolver call per scanned node, got %d", len(calls))
	}
	want := []orphans.DriftKey{
		{EventType: orphans.EventOrphanDetected, Ref: orphans.Ref{TenantID: "t1", ResourceType: "cron_job", ResourceID: "job-1"}},
		{EventType: orphans.EventResourceMissing, Ref: orphans.Ref{TenantID: "t1", ResourceType: "subdomain", ResourceID: "blog.example.com"}},
	}
	if len(calls[0]) != len(want) {
		t.Fatalf("resolver keep-set: want %+v, got %+v", want, calls[0])
	}
	for i := range want {
		if calls[0][i] != want[i] {
			t.Errorf("resolver keep-set[%d]: want %+v, got %+v", i, want[i], calls[0][i])
		}
	}
}

func TestScan_FailedScanResolvesNothing(t *testing.T) {
	// Without both inventories the scan cannot tell stale drift from
	// live drift, so a failure in any phase must leave the feed alone.
	cases := map[string]orphans.ScannerDeps{
		"event_clock": {
			PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) { return nil, nil },
			Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
				return &fakeAgent{resp: &agentv1.ListResourcesResponse{}}, nil
			},
			ScanStartedAt: func(context.Context) (time.Time, error) { return time.Time{}, errors.New("db down") },
		},
		"dial": {
			PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) { return nil, nil },
			Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
				return nil, errors.New("connection refused")
			},
		},
		"list_resources": {
			PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) { return nil, nil },
			Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
				return &fakeAgent{err: errors.New("unavailable")}, nil
			},
		},
		"panel_resources": {
			PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) {
				return nil, errors.New("db down")
			},
			Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
				return &fakeAgent{resp: &agentv1.ListResourcesResponse{}}, nil
			},
		},
	}
	for name, deps := range cases {
		t.Run(name, func(t *testing.T) {
			resolver := &resolveRecorder{}
			deps.ListNodes = func(context.Context) ([]orphans.ScannableNode, error) {
				return []orphans.ScannableNode{{ID: uuid.New(), AgentURL: "agent:1"}}, nil
			}
			deps.IsHealthy = func(context.Context, uuid.UUID) (bool, error) { return true, nil }
			deps.Emit = (&eventRecorder{}).emit
			deps.ResolveStale = resolver.resolve
			if deps.ScanStartedAt == nil {
				deps.ScanStartedAt = testScanStartedAt
			}
			deps.Interval = time.Hour
			deps.Logger = quietLogger()
			s, err := orphans.NewScanner(deps)
			if err != nil {
				t.Fatalf("new scanner: %v", err)
			}
			if err := s.Scan(context.Background()); err != nil {
				t.Fatalf("scan: %v", err)
			}
			if calls := resolver.snapshot(); len(calls) != 0 {
				t.Errorf("failed %s phase must not resolve drift, resolver got %+v", name, calls)
			}
		})
	}
}

func TestScan_FailedEventWriteResolvesNothing(t *testing.T) {
	// A finding must not disappear when its replacement cannot be stored.
	resolver := &resolveRecorder{}
	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes: func(context.Context) ([]orphans.ScannableNode, error) {
			return []orphans.ScannableNode{{ID: uuid.New()}}, nil
		},
		PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) {
			return []orphans.Ref{{TenantID: "t1", ResourceType: "domain", ResourceID: "example.test"}}, nil
		},
		IsHealthy: func(context.Context, uuid.UUID) (bool, error) { return true, nil },
		Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
			return &fakeAgent{resp: &agentv1.ListResourcesResponse{}}, nil
		},
		Emit:         func(context.Context, *models.NodeEvent) error { return errors.New("write failed") },
		ResolveStale: resolver.resolve, Interval: time.Hour, Logger: quietLogger(),
		ScanStartedAt: testScanStartedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls := resolver.snapshot(); len(calls) != 0 {
		t.Fatalf("failed event write must not resolve older findings, got %v", calls)
	}
}

// Every account with a resource missing on the agent is handed to the
// repairer once per scan; agent-only orphans and accounts in sync are not.
func TestScan_RepairsAccountsWithMissingResources(t *testing.T) {
	node := orphans.ScannableNode{ID: uuid.New(), AgentURL: "agent:1"}
	missing, orphaned, synced := uuid.New(), uuid.New(), uuid.New()
	agent := &fakeAgent{resp: &agentv1.ListResourcesResponse{Resources: []*agentv1.ResourceRef{
		{TenantId: synced.String(), ResourceType: "tenant", ResourceId: synced.String()},
		{TenantId: orphaned.String(), ResourceType: "domain", ResourceId: "leftover.example.com"},
	}}}
	panel := []orphans.Ref{
		{TenantID: synced.String(), ResourceType: "tenant", ResourceID: synced.String()},
		{TenantID: missing.String(), ResourceType: "tenant", ResourceID: missing.String()},
		{TenantID: missing.String(), ResourceType: "domain", ResourceID: "lost.example.com"},
		{TenantID: missing.String(), ResourceType: "email", ResourceID: "alice@lost.example.com"},
		{TenantID: missing.String(), ResourceType: "email_forwarder", ResourceID: "bob@lost.example.com:carol@example.net"},
		{TenantID: "not-an-account", ResourceType: "domain", ResourceID: "bad.example.com"},
	}
	var repaired []uuid.UUID
	var owed []string
	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes: func(context.Context) ([]orphans.ScannableNode, error) {
			return []orphans.ScannableNode{node}, nil
		},
		PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) { return panel, nil },
		IsHealthy:      func(context.Context, uuid.UUID) (bool, error) { return true, nil },
		Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
			return agent, nil
		},
		Emit:          (&eventRecorder{}).emit,
		ResolveStale:  noopResolve,
		ScanStartedAt: testScanStartedAt,
		Repair: func(id uuid.UUID, mailDomains ...string) {
			repaired = append(repaired, id)
			owed = append(owed, mailDomains...)
		},
		Interval: time.Hour,
		Logger:   quietLogger(),
	})
	if err != nil {
		t.Fatalf("new scanner: %v", err)
	}
	if err := s.Scan(context.Background()); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(repaired) != 1 || repaired[0] != missing {
		t.Fatalf("repaired %v, want only %s", repaired, missing)
	}
	if len(owed) != 1 || owed[0] != "lost.example.com" {
		t.Fatalf("mail DNS owed for %v, want only the missing mailbox's domain", owed)
	}
}

// hungAgent accepts the call and never answers.
type hungAgent struct{ limit time.Duration }

func (h *hungAgent) ListResources(ctx context.Context) (*agentv1.ListResourcesResponse, error) {
	if deadline, ok := ctx.Deadline(); ok {
		h.limit = time.Until(deadline)
	}
	return nil, context.DeadlineExceeded
}

func (*hungAgent) Close() error { return nil }

// A scan visits nodes one after another, so a node that never answers must
// not hold up the rest.
func TestScanner_LimitsEachInventoryCall(t *testing.T) {
	agent := &hungAgent{}
	var events []*models.NodeEvent
	s, err := orphans.NewScanner(orphans.ScannerDeps{
		ListNodes: func(context.Context) ([]orphans.ScannableNode, error) {
			return []orphans.ScannableNode{{ID: uuid.New(), AgentURL: "https://192.0.2.1:9443"}}, nil
		},
		PanelResources: func(context.Context, uuid.UUID) ([]orphans.Ref, error) { return nil, nil },
		IsHealthy:      func(context.Context, uuid.UUID) (bool, error) { return true, nil },
		Dial: func(context.Context, orphans.ScannableNode) (orphans.AgentLister, error) {
			return agent, nil
		},
		Emit: func(_ context.Context, ev *models.NodeEvent) error {
			events = append(events, ev)
			return nil
		},
		ResolveStale:  func(context.Context, uuid.UUID, []orphans.DriftKey, time.Time) (int64, error) { return 0, nil },
		ScanStartedAt: func(context.Context) (time.Time, error) { return time.Now(), nil },
		Interval:      time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if agent.limit <= 0 || agent.limit > time.Minute {
		t.Errorf("inventory call limit = %s, want one of at most a minute", agent.limit)
	}
	if len(events) != 1 || events[0].EventType != orphans.EventScanFailed {
		t.Errorf("events = %+v, want one scan failure", events)
	}
}
