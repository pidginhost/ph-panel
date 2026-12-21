package service

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func TestTrafficPauseRequiresExclusiveBandwidthHold(t *testing.T) {
	a := &models.Account{Status: models.StatusSuspended, SuspensionReason: models.SuspensionReasonBandwidth}
	require.True(t, trafficPause(a))
	a.BillingHold = true
	require.False(t, trafficPause(a))
	a.BillingHold = false
	a.Status = models.StatusActive
	require.False(t, trafficPause(a))
	a.Status = models.StatusSuspended
	a.SuspensionReason = "owner"
	require.False(t, trafficPause(a))
}
