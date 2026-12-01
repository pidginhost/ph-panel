// Package orphans implements the panel's periodic orphan-scan job.
// It diffs what the agent reports it has (via
// ProvisioningService.ListResources) against what the panel's own
// tables say should be there, and emits node_events for drift in
// either direction so operators can adopt or clean up.
//
// The package is split:
//
//   - diff.go — pure, table-driven diff primitive. Unit-testable with
//     no DB dependency.
//   - scanner.go — service orchestration: loads healthy nodes,
//     fetches panel and agent views, runs Diff, emits events.
package orphans

import "sort"

// Ref is a node-agnostic identifier for a provisioned resource. It
// mirrors agent.v1.ResourceRef without coupling the orphans package
// to the proto types, so both the pure diff and the tests it needs
// stay import-light.
type Ref struct {
	TenantID     string
	ResourceType string
	ResourceID   string
}

// DiffResult is the per-node outcome of a scan.
type DiffResult struct {
	// AgentOnly are refs the agent believes it has that the panel
	// has no record of. Candidates for "agent-side orphan: adopt
	// or clean up" events.
	AgentOnly []Ref

	// PanelOnly are refs the panel has but the agent does not
	// report. Candidates for "resource missing from agent" events
	// — typically means the agent hasn't caught up on a recent
	// change or has lost local state.
	PanelOnly []Ref
}

// Diff computes the two-way difference between panel and agent views
// of a single node's resources. Order of input is irrelevant; output
// slices are sorted by (tenant_id, resource_type, resource_id) so
// downstream emitters produce stable events run-over-run.
//
// The algorithm is O((n+m) log (n+m)) via sorting; we intentionally
// avoid allocating a map keyed by a composite string because run
// counts are bounded (< 10k per node in realistic fleets) and sort
// primitives keep the memory profile small.
func Diff(panel, agent []Ref) DiffResult {
	panelSorted := cloneSort(panel)
	agentSorted := cloneSort(agent)

	var res DiffResult
	i, j := 0, 0
	for i < len(panelSorted) && j < len(agentSorted) {
		switch cmp(panelSorted[i], agentSorted[j]) {
		case 0:
			i++
			j++
		case -1:
			// panel has something agent does not
			res.PanelOnly = append(res.PanelOnly, panelSorted[i])
			i++
		case 1:
			// agent has something panel does not
			res.AgentOnly = append(res.AgentOnly, agentSorted[j])
			j++
		}
	}
	// Drain leftovers.
	res.PanelOnly = append(res.PanelOnly, panelSorted[i:]...)
	res.AgentOnly = append(res.AgentOnly, agentSorted[j:]...)
	return res
}

// cloneSort returns a sorted copy of refs. The copy means Diff never
// mutates caller-owned slices, which matters when the same input is
// fed into multiple diffs (tests, A/B comparisons).
func cloneSort(refs []Ref) []Ref {
	out := make([]Ref, len(refs))
	copy(out, refs)
	sort.Slice(out, func(i, j int) bool {
		return cmp(out[i], out[j]) < 0
	})
	return out
}

// cmp returns -1/0/1 under the lexicographic order (tenant_id,
// resource_type, resource_id). Extracted so sort.Slice and the
// merge loop share the comparator exactly — a subtle mismatch there
// would produce wrong diffs silently.
func cmp(a, b Ref) int {
	if a.TenantID != b.TenantID {
		if a.TenantID < b.TenantID {
			return -1
		}
		return 1
	}
	if a.ResourceType != b.ResourceType {
		if a.ResourceType < b.ResourceType {
			return -1
		}
		return 1
	}
	if a.ResourceID != b.ResourceID {
		if a.ResourceID < b.ResourceID {
			return -1
		}
		return 1
	}
	return 0
}
