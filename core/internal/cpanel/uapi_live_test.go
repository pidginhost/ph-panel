package cpanel_test

import (
	"os"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/cpanel"
)

// TestProbeAgainstALiveCpanel checks the client against a real cPanel account
// rather than a fixture.
//
// Every other test in this package asserts against a recorded shape, which is
// only ever as right as the reading that recorded it. This one is how that
// reading gets corrected: it was added after a live run showed has_feature
// answers status 1 with a null payload for a feature the account does not
// have, which the client had been reading as enabled.
//
// Opt-in. Set CPANEL_LIVE_HOST, CPANEL_LIVE_USER and CPANEL_LIVE_TOKEN to an
// account whose Backup feature is on; without them it skips, so it never
// blocks CI or a developer with no source to hand.
func TestProbeAgainstALiveCpanel(t *testing.T) {
	host := os.Getenv("CPANEL_LIVE_HOST")
	user := os.Getenv("CPANEL_LIVE_USER")
	token := os.Getenv("CPANEL_LIVE_TOKEN")
	if host == "" || user == "" || token == "" {
		t.Skip("set CPANEL_LIVE_HOST, CPANEL_LIVE_USER and CPANEL_LIVE_TOKEN to run")
	}
	port := 2083
	if raw := os.Getenv("CPANEL_LIVE_PORT"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		require.NoError(t, err, "CPANEL_LIVE_PORT must be a number")
		port = parsed
	}

	client, err := cpanel.NewUAPIClient(cpanel.UAPIConfig{
		Host:     host,
		Port:     port,
		Username: user,
		Token:    token,
	})
	require.NoError(t, err)

	probe, err := client.Probe(t.Context())
	require.NoError(t, err)

	require.NotEmpty(t, probe.MainDomain, "a live account always has a main domain")
	require.Equal(t, cpanel.FeatureOn, probe.BackupFeature,
		"this account is expected to have the Backup feature; a false Off here is the bug this test exists for")
	require.GreaterOrEqual(t, probe.QuotaMBUsed, float64(0))
	if !probe.QuotaUnlimited {
		require.GreaterOrEqual(t, probe.QuotaMBLimit, float64(0))
	}

	// The archive poll reads the account home. dir="." is what the client
	// sends, and this proves it resolves there against a real account rather
	// than to the filesystem root.
	//
	// Read-only: no backup is triggered. The PID is a placeholder because the
	// poll only uses it to reject an empty request, and an empty baseline
	// means any archive already in the home counts as new. An account with
	// none reports not-ready, which is equally proof the listing succeeded.
	archive, err := client.FindBackupArchive(t.Context(), &cpanel.BackupRequest{PID: "live-contract-check"})
	if err != nil {
		require.ErrorIs(t, err, cpanel.ErrBackupArchiveNotReady,
			"listing the home must either find an archive or report none yet")
		return
	}
	require.NotEmpty(t, archive.Name, "a found archive always has the name cPanel wrote")
	require.Positive(t, archive.Size, "a zero byte archive is reported as not ready, never returned")
}
