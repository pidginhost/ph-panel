package panelbackup

import (
	"context"
	"encoding/json"
	"fmt"
)

// Snapshot is a restic snapshot of the panel database, trimmed to the
// fields an operator needs to pick a restore target.
type Snapshot struct {
	ID      string   `json:"id"`
	ShortID string   `json:"short_id"`
	Time    string   `json:"time"`
	Tags    []string `json:"tags"`
}

// ListSnapshots returns the panel-db snapshots in the repository in
// restic's own order (oldest first). Presentation is left to the
// caller.
func (s *Service) ListSnapshots(ctx context.Context) ([]Snapshot, error) {
	return s.listSnapshots(ctx)
}

func (s *Service) listSnapshots(ctx context.Context, snapshotIDs ...string) ([]Snapshot, error) {
	args := []string{"snapshots", "--json", "--tag", snapshotScopeTag}
	args = append(args, snapshotIDs...)
	out, err := s.runRestic(ctx, args...)
	if err != nil {
		return nil, err
	}
	var snaps []Snapshot
	if err := json.Unmarshal([]byte(out), &snaps); err != nil {
		return nil, fmt.Errorf("panelbackup: parse restic snapshots: %w", err)
	}
	filtered := snaps[:0]
	for _, snap := range snaps {
		if hasSnapshotTag(snap, snapshotScopeTag) {
			filtered = append(filtered, snap)
		}
	}
	return filtered, nil
}

func hasSnapshotTag(s Snapshot, tag string) bool {
	for _, got := range s.Tags {
		if got == tag {
			return true
		}
	}
	return false
}
