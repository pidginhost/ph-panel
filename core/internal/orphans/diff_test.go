package orphans_test

import (
	"testing"

	"github.com/pidginhost/ph-panel/core/internal/orphans"
)

func ref(tenant, typ, id string) orphans.Ref {
	return orphans.Ref{TenantID: tenant, ResourceType: typ, ResourceID: id}
}

func refSlicesEqual(a, b []orphans.Ref) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestDiff_EmptyInputsProduceEmptyOutput(t *testing.T) {
	got := orphans.Diff(nil, nil)
	if len(got.AgentOnly) != 0 || len(got.PanelOnly) != 0 {
		t.Errorf("empty inputs should yield empty diffs, got %+v", got)
	}
}

func TestDiff_IdenticalListsYieldNoDrift(t *testing.T) {
	list := []orphans.Ref{
		ref("t1", "tenant", "t1"),
		ref("t1", "domain", "example.com"),
	}
	got := orphans.Diff(list, list)
	if len(got.AgentOnly) != 0 || len(got.PanelOnly) != 0 {
		t.Errorf("identical inputs must produce no drift, got %+v", got)
	}
}

func TestDiff_AgentOnlyRefsFlaggedAsAgentSideOrphans(t *testing.T) {
	panel := []orphans.Ref{
		ref("t1", "tenant", "t1"),
	}
	agent := []orphans.Ref{
		ref("t1", "tenant", "t1"),
		ref("t1", "domain", "leftover.example.com"),
	}
	got := orphans.Diff(panel, agent)
	want := []orphans.Ref{ref("t1", "domain", "leftover.example.com")}
	if !refSlicesEqual(got.AgentOnly, want) {
		t.Errorf("AgentOnly: want %+v, got %+v", want, got.AgentOnly)
	}
	if len(got.PanelOnly) != 0 {
		t.Errorf("PanelOnly should be empty, got %+v", got.PanelOnly)
	}
}

func TestDiff_PanelOnlyRefsFlaggedAsAgentMissing(t *testing.T) {
	panel := []orphans.Ref{
		ref("t1", "tenant", "t1"),
		ref("t1", "database", "wp_db"),
	}
	agent := []orphans.Ref{
		ref("t1", "tenant", "t1"),
	}
	got := orphans.Diff(panel, agent)
	want := []orphans.Ref{ref("t1", "database", "wp_db")}
	if !refSlicesEqual(got.PanelOnly, want) {
		t.Errorf("PanelOnly: want %+v, got %+v", want, got.PanelOnly)
	}
	if len(got.AgentOnly) != 0 {
		t.Errorf("AgentOnly should be empty, got %+v", got.AgentOnly)
	}
}

func TestDiff_TwoWayDriftReportedCorrectly(t *testing.T) {
	panel := []orphans.Ref{
		ref("t1", "tenant", "t1"),
		ref("t1", "domain", "a.example.com"),
		ref("t2", "tenant", "t2"),
	}
	agent := []orphans.Ref{
		ref("t1", "tenant", "t1"),
		ref("t1", "domain", "b.example.com"),
		ref("t2", "tenant", "t2"),
		ref("t3", "tenant", "t3"),
	}
	got := orphans.Diff(panel, agent)

	wantPanelOnly := []orphans.Ref{
		ref("t1", "domain", "a.example.com"),
	}
	wantAgentOnly := []orphans.Ref{
		ref("t1", "domain", "b.example.com"),
		ref("t3", "tenant", "t3"),
	}
	if !refSlicesEqual(got.PanelOnly, wantPanelOnly) {
		t.Errorf("PanelOnly: want %+v, got %+v", wantPanelOnly, got.PanelOnly)
	}
	if !refSlicesEqual(got.AgentOnly, wantAgentOnly) {
		t.Errorf("AgentOnly: want %+v, got %+v", wantAgentOnly, got.AgentOnly)
	}
}

func TestDiff_OutputIsStable(t *testing.T) {
	// Unsorted inputs must produce sorted (and therefore
	// deterministic) outputs. Downstream code emits one event per
	// diff entry; stable order means the events arrive in a stable
	// order, which makes log-comparison debugging sane.
	panel := []orphans.Ref{
		ref("zeta", "domain", "z.example"),
		ref("alpha", "tenant", "alpha"),
	}
	agent := []orphans.Ref{
		ref("mu", "domain", "m.example"),
		ref("alpha", "tenant", "alpha"),
	}
	got := orphans.Diff(panel, agent)

	// PanelOnly should be [alpha<...>, zeta<...>] — sorted.
	// Actually both lists contain "alpha tenant alpha" so the common
	// ref is dropped. Expected:
	wantPanelOnly := []orphans.Ref{ref("zeta", "domain", "z.example")}
	wantAgentOnly := []orphans.Ref{ref("mu", "domain", "m.example")}

	if !refSlicesEqual(got.PanelOnly, wantPanelOnly) {
		t.Errorf("PanelOnly order: want %+v, got %+v", wantPanelOnly, got.PanelOnly)
	}
	if !refSlicesEqual(got.AgentOnly, wantAgentOnly) {
		t.Errorf("AgentOnly order: want %+v, got %+v", wantAgentOnly, got.AgentOnly)
	}
}

func TestDiff_DoesNotMutateInputs(t *testing.T) {
	// Diff clones before sorting; the caller's slices must come back
	// in original order. This matters because the scanner calls Diff
	// against an in-memory copy of DB rows it may reuse for logging
	// or metrics before the diff completes.
	panel := []orphans.Ref{
		ref("zeta", "tenant", "zeta"),
		ref("alpha", "tenant", "alpha"),
	}
	agent := []orphans.Ref{
		ref("mu", "tenant", "mu"),
		ref("alpha", "tenant", "alpha"),
	}
	origPanel := append([]orphans.Ref(nil), panel...)
	origAgent := append([]orphans.Ref(nil), agent...)

	_ = orphans.Diff(panel, agent)

	if !refSlicesEqual(panel, origPanel) {
		t.Errorf("panel input mutated: was %+v, now %+v", origPanel, panel)
	}
	if !refSlicesEqual(agent, origAgent) {
		t.Errorf("agent input mutated: was %+v, now %+v", origAgent, agent)
	}
}
