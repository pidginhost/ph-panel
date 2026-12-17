package serviceaccess

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestLimits(t *testing.T) {
	p := &models.Plan{MaxDomains: 5, DiskSpaceMB: 50, BandwidthMB: 100}
	for _, l := range []Limits{{0, 1, 1}, {5, 51, 100}, {6, 50, 100}, {5, 50, 101}, {1, -2, 1}, {1, 1, 0}} {
		require.False(t, l.valid(p))
	}
	require.True(t, Limits{5, 50, 100}.valid(p))
	require.True(t, Limits{1, 1, 1}.valid(nil))
}
func TestIndependentHolds(t *testing.T) {
	for _, reason := range []string{"", "bandwidth", "reseller"} {
		a := models.Account{Status: "suspended", SuspensionReason: reason, BillingHold: true}
		require.Equal(t, "suspended", a.EffectiveStatus())
		a.BillingHold = false
		require.Equal(t, "suspended", a.EffectiveStatus())
		a.Status = "active"
		a.BillingHold = true
		require.Equal(t, "suspended", a.EffectiveStatus())
		a.BillingHold = false
		require.Equal(t, "active", a.EffectiveStatus())
	}
}
