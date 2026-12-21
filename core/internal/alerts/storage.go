package alerts

import (
	"context"
	"fmt"
	"math/bits"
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

// Use a double-width product to avoid overflow and rounding up at thresholds.
// The receiver has already checked that used + free fits in a uint64.
func storagePercent(used, free uint64) int {
	total := used + free
	if total == 0 {
		return 0
	}
	hi, lo := bits.Mul64(used, 100)
	pct, _ := bits.Div64(hi, lo, total)
	return int(pct) // #nosec G115 -- percentage bounded by 100
}

func storageFact(node NodeRow, v models.StorageVolume) Fact {
	roles := strings.Join(v.Roles, ", ")
	f := Fact{
		NodeID:   &node.ID,
		ScopeKey: node.ID.String() + ":" + v.Roles[0],
		Severity: models.AlertSeverityError,
		Metadata: map[string]any{"volume": v, "observed_at": node.StorageObservedAt}}
	if v.Unavailable {
		f.Metadata["unavailable"] = true
		f.Message = fmt.Sprintf("Static node %s has unavailable storage (%s). Check the mount and permissions immediately.", node.Name, roles)
		return f
	}
	space := storagePercent(v.UsedBytes, v.AvailableBytes)
	inodes := storagePercent(v.UsedInodes, v.FreeInodes)
	var action string
	peak := max(space, inodes)
	switch {
	case peak >= 95:
		f.Metadata["threshold"] = 95
		action = "Check capacity immediately."
	case peak >= 85:
		f.Metadata["threshold"] = 85
		action = "Arrange additional capacity soon."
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
