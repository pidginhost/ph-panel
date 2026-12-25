package control_test

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// JSON cannot carry NaN or an infinity, so one stored value empties every
// response that includes the row.
func TestHeartbeatStoresNonFiniteLoadAsUnknown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	client := startTestServer(t, db)

	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId: nodeID.String(),
		SentAt: timestamppb.New(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)),
		Load:   &panelv1.HostLoad{CpuPct: math.NaN(), MemPct: math.Inf(1), DiskPct: 12.5},
	})
	require.NoError(t, err, "a bad sample must not cost the node its liveness")

	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	require.NoError(t, err)
	assert.False(t, h.AgentSentAt.Valid)
	assert.False(t, h.CPUPct.Valid)
	assert.False(t, h.MemPct.Valid)
	assert.Equal(t, 12.5, h.DiskPct.Float64)
}

func TestHeartbeatPreservesLastValidTimestamp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck
	nodeID, cleanup := createTestNode(t, db)
	defer cleanup()
	client := startTestServer(t, db)
	last := time.Date(9999, 12, 31, 23, 59, 59, 999999999, time.UTC)
	_, err := client.Heartbeat(t.Context(), &panelv1.HeartbeatRequest{
		NodeId: nodeID.String(), SentAt: timestamppb.New(last),
	})
	require.NoError(t, err)
	h, err := repo.NewNodeHealthRepo(db).Get(t.Context(), nodeID)
	require.NoError(t, err)
	require.True(t, h.AgentSentAt.Valid)
	require.Equal(t, last.Truncate(time.Microsecond), h.AgentSentAt.Time.UTC())
}
