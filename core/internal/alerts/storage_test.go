package alerts_test

import (
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/alerts"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestStaticStorageCapacity(t *testing.T) {
	now := time.Now()
	id := uuid.New()
	nodes := &stubNodes{rows: []alerts.NodeRow{{Static: true, ID: id, Name: "static-01", LastHeartbeatAt: &now}}}
	rule := &alerts.StaticStorageRule{Nodes: nodes}
	require.Equal(t, "static_storage_capacity", rule.Name())
	var scope string
	for _, tc := range []struct {
		used     uint64
		level    int
		severity string
	}{{6999, 0, ""}, {7000, 70, "warn"}, {7999, 70, "warn"}, {8000, 80, "error"}, {8999, 80, "error"}, {9000, 90, "error"}, {9499, 90, "error"}, {9500, 95, "error"}, {10000, 95, "error"}, {0, 0, ""}} {
		nodes.rows[0].Storage = []models.StorageVolume{{Roles: []string{"homes", "uploads"}, UsedBytes: tc.used, AvailableBytes: 10000 - tc.used}}
		facts, err := rule.Evaluate(t.Context(), now)
		require.NoError(t, err)
		if tc.level == 0 {
			require.Empty(t, facts)
			continue
		}
		require.Len(t, facts, 1)
		f := facts[0]
		if scope == "" {
			scope = f.ScopeKey
		}
		require.Equal(t, scope, f.ScopeKey)
		require.Equal(t, tc.level, f.Metadata["threshold"])
		require.Equal(t, tc.severity, f.Severity)
		require.Contains(t, f.Message, "static-01")
		require.Contains(t, f.Message, "uploads")
		switch tc.level {
		case 80:
			require.Contains(t, f.Message, "manually")
		case 90:
			require.Contains(t, f.Message, "Critical")
		case 95:
			require.Contains(t, f.Message, "paused")
		}
	}
	nodes.rows[0].Storage = []models.StorageVolume{
		{Roles: []string{"homes"}, UsedBytes: 1, AvailableBytes: 99, UsedInodes: 95, FreeInodes: 5},
		{Roles: []string{"releases"}, Unavailable: true},
	}
	facts, err := rule.Evaluate(t.Context(), now.Add(time.Hour))
	require.NoError(t, err)
	require.Len(t, facts, 2, "offline does not clear a known issue")
	require.Contains(t, facts[0].Message, "inodes")
	require.Contains(t, facts[1].Message, "unavailable")
	require.NotEqual(t, facts[0].ScopeKey, facts[1].ScopeKey)
	nodes.rows[0].Static = false
	facts, err = rule.Evaluate(t.Context(), now)
	require.NoError(t, err)
	require.Empty(t, facts)
}

func TestStaticStorageCoverage(t *testing.T) {
	now := time.Now()
	old := now.Add(-6 * time.Minute)
	nodes := &stubNodes{rows: []alerts.NodeRow{{Static: true, ID: uuid.New(), Name: "static-01", LastHeartbeatAt: &now}}}
	rule := &alerts.StaticStorageRule{Nodes: nodes}
	facts, err := rule.Evaluate(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, facts, 1)
	require.Contains(t, facts[0].Message, "no current storage readings")
	row := &nodes.rows[0]
	row.StorageObservedAt = &old
	row.Storage = []models.StorageVolume{{Roles: []string{"system", "homes", "uploads"}, UsedBytes: math.MaxUint64 - 1, AvailableBytes: 1}}
	facts, err = rule.Evaluate(t.Context(), now)
	require.NoError(t, err)
	require.Len(t, facts, 2)
	require.Equal(t, 95, facts[1].Metadata["threshold"])
	row.StorageObservedAt = &now
	row.Storage[0].UsedBytes = 0
	facts, err = rule.Evaluate(t.Context(), now)
	require.NoError(t, err)
	require.Empty(t, facts)
}
