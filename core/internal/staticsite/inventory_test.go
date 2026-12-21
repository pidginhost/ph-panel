package staticsite

import (
	"testing"

	"github.com/stretchr/testify/require"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
)

func TestInventoryProtocol(t *testing.T) {
	_, err := inventoryResponse(&agentv1.ListSiteReleasesResponse{InventoryFormat: "phd1", InventoryComplete: true})
	require.Error(t, err)
	id := "550e8400-e29b-41d4-a716-446655440000"
	for _, tc := range []struct {
		format, base string
		n            int
		ok           bool
	}{
		{"", "", 0, false}, {"phd1", "", 0, true}, {"phd1", id, 32, true}, {"phd1", "", 32, false},
		{"phd1", "invalid", 32, false}, {"phd1", id, 33, false}, {"phd1", id, 50001 * 32, false},
	} {
		got, err := inventoryResponse(&agentv1.ListSiteReleasesResponse{InventoryFormat: tc.format, InventoryBase: tc.base, InventoryHashes: make([]byte, tc.n)})
		if tc.ok {
			require.NoError(t, err)
			require.Equal(t, tc.base, got.Base)
		} else {
			require.Error(t, err)
		}
	}
}
