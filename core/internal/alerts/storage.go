package alerts

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

// StaticStorageRule keeps a single scope per node and primary filesystem
// role. The level changes in place, preserving history and operator silence.
type StaticStorageRule struct{ Nodes NodeReader }

func (*StaticStorageRule) Name() string { return "static_storage_capacity" }

func (r *StaticStorageRule) Evaluate(ctx context.Context, _ time.Time) ([]Fact, error) {
	nodes, err := r.Nodes.ListActiveNodesForAlerts(ctx)
	if err != nil {
		return nil, err
	}
	var facts []Fact
	for _, node := range nodes {
		if !node.Static || node.LastHeartbeatAt == nil {
			continue
		}
		// A liveness-only heartbeat is not evidence that pressure has cleared.
		// Leave the last reading active and report sustained loss of coverage.
		if len(node.Storage) == 0 || (node.StorageObservedAt != nil && node.LastHeartbeatAt.Sub(*node.StorageObservedAt) > 5*time.Minute) {
			facts = append(facts, Fact{
				NodeID:   &node.ID,
				ScopeKey: node.ID.String() + ":telemetry",
				Metadata: map[string]any{"node_name": node.Name, "telemetry_missing": true},
				Severity: models.AlertSeverityWarn,
				Message:  fmt.Sprintf("Static node %s has no current storage readings. Check the agent version and heartbeat sampler.", node.Name)})
		}
		for _, v := range node.Storage {
			if len(v.Roles) == 0 {
				continue
			}
			f := storageFact(node, v)
			if f.Message != "" {
				facts = append(facts, f)
			}
		}
	}
	return facts, nil
}

func storageFact(node NodeRow, v models.StorageVolume) Fact {
	roles := strings.Join(v.Roles, ", ")
	f := Fact{
		NodeID:   &node.ID,
		ScopeKey: node.ID.String() + ":" + v.Roles[0],
		Severity: models.AlertSeverityError,
		Metadata: map[string]any{"node_name": node.Name, "volume": v, "observed_at": node.StorageObservedAt}}
	if v.Unavailable {
		f.Metadata["unavailable"] = true
		f.Message = fmt.Sprintf("Static node %s has unavailable storage (%s). Check the mount and permissions immediately.", node.Name, roles)
		return f
	}
	space, inodes := v.UsagePercent()
	f.Metadata["space_percent"] = space
	f.Metadata["inode_percent"] = inodes
	var action string
	peak := max(space, inodes)
	switch {
	case peak >= models.StaticOrderPausePercent:
		f.Metadata["threshold"] = models.StaticOrderPausePercent
		action = "New Static orders are paused on this node. Expand capacity manually."
	case peak >= 90:
		f.Metadata["threshold"] = 90
		action = "Critical storage pressure. Expand capacity before new orders pause at 95%."
	case peak >= 80:
		f.Metadata["threshold"] = 80
		action = "Expand storage manually now."
	case peak >= 70:
		f.Metadata["threshold"] = 70
		f.Severity = models.AlertSeverityWarn
		action = "Plan additional capacity."
	default:
		return Fact{}
	}
	usage := fmt.Sprintf("%d%% of space used (%.2f GiB available)", space, float64(v.AvailableBytes)/(1<<30))
	if v.UsedInodes+v.FreeInodes > 0 {
		usage += fmt.Sprintf(", %d%% of inodes used (%d free)", inodes, v.FreeInodes)
	}
	f.Message = fmt.Sprintf("Static node %s (%s) last reported %s. %s", node.Name, roles, usage, action)
	return f
}
