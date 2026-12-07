package cpanel

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
)

func probeWith(t *testing.T, probe *SourceProbe) *ProbeReport {
	t.Helper()
	svc := NewMigrationService(MigrationDeps{
		Source: func(models.CpanelMigration, string) (SourceClient, error) {
			return &fakeSource{probe: probe}, nil
		},
	})
	report, err := svc.Probe(t.Context(), ProbeInput{Host: "cpanel.example.test", Username: "bob", Token: "SECRETTOKEN"})
	require.NoError(t, err)
	return report
}

// A source that cannot produce a backup is named by a code the UI translates,
// with the numbers that sentence needs, never by a Go error string.
func TestProbeReportsWhyASourceIsNotReadyAsACode(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		report := probeWith(t, okProbe())
		assert.True(t, report.Ready)
		assert.Empty(t, report.Reason)
		assert.Nil(t, report.QuotaFreeMB)
		assert.Nil(t, report.BackupNeededMB)
	})

	t.Run("backup feature off", func(t *testing.T) {
		probe := okProbe()
		probe.BackupFeature = FeatureOff
		report := probeWith(t, probe)
		assert.False(t, report.Ready)
		assert.Equal(t, "backup_feature_off", report.Reason)
		assert.Nil(t, report.QuotaFreeMB)
		assert.Nil(t, report.BackupNeededMB)
	})

	t.Run("quota too small", func(t *testing.T) {
		probe := okProbe()
		probe.QuotaMBUsed, probe.QuotaMBLimit = 600, 1000
		report := probeWith(t, probe)
		assert.False(t, report.Ready)
		assert.Equal(t, "source_quota_too_small", report.Reason)
		require.NotNil(t, report.QuotaFreeMB)
		require.NotNil(t, report.BackupNeededMB)
		assert.InDelta(t, 400, *report.QuotaFreeMB, 0.001)
		assert.InDelta(t, 600, *report.BackupNeededMB, 0.001)

		raw, err := json.Marshal(report)
		require.NoError(t, err)
		assert.Contains(t, string(raw), `"quota_free_mb":400`)
		assert.Contains(t, string(raw), `"backup_needed_mb":600`)
		assert.NotContains(t, string(raw), "cpanel migration")
	})

	t.Run("over quota reports no free space, not a negative one", func(t *testing.T) {
		probe := okProbe()
		probe.QuotaMBUsed, probe.QuotaMBLimit = 1200, 1000
		report := probeWith(t, probe)
		assert.Equal(t, "source_quota_too_small", report.Reason)
		require.NotNil(t, report.QuotaFreeMB)
		assert.Zero(t, *report.QuotaFreeMB)
	})
}

// The imported tenant takes the source account's name, so a name that cannot
// be a tenant is refused on the source step, before the source is contacted.
func TestProbeRefusesAUsernameThatCannotBeATenant(t *testing.T) {
	contacted := false
	svc := NewMigrationService(MigrationDeps{
		Source: func(models.CpanelMigration, string) (SourceClient, error) {
			contacted = true
			return &fakeSource{probe: okProbe()}, nil
		},
	})
	_, err := svc.Probe(t.Context(), ProbeInput{Host: "cpanel.example.test", Username: "root", Token: "SECRETTOKEN"})
	require.Error(t, err)
	assert.Equal(t, "source_username_invalid", ProbeFailureReason(err))
	assert.False(t, contacted, "the source must not be contacted for a refused username")
}

func TestCreateFailureReason(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mutate    func(*CreateMigrationInput)
		noKeyring bool
		reason    string
	}{
		{name: "no host", mutate: func(in *CreateMigrationInput) { in.SourceHost = "" }, reason: "source_incomplete"},
		{name: "no username", mutate: func(in *CreateMigrationInput) { in.SourceUsername = "" }, reason: "source_incomplete"},
		{name: "no token", mutate: func(in *CreateMigrationInput) { in.SourceToken = "" }, reason: "source_incomplete"},
		{name: "reserved username", mutate: func(in *CreateMigrationInput) { in.SourceUsername = "root" }, reason: "source_username_invalid"},
		{name: "username with other characters", mutate: func(in *CreateMigrationInput) { in.SourceUsername = "Bob Smith" }, reason: "source_username_invalid"},
		{name: "port that is not cPanel's", mutate: func(in *CreateMigrationInput) { in.SourcePort = 22 }, reason: "source_port_not_allowed"},
		{name: "unknown source kind", mutate: func(in *CreateMigrationInput) { in.SourceKind = "carrier-pigeon" }, reason: "source_kind_invalid"},
		{name: "no encryption key", mutate: func(*CreateMigrationInput) {}, noKeyring: true, reason: "encryption_not_configured"},
		// Not something an operator can fix, so it has no reason of its own.
		{name: "no creator", mutate: func(in *CreateMigrationInput) { in.CreatedBy = uuid.Nil }, reason: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := validCreateInput()
			tc.mutate(&in)
			deps := MigrationDeps{Store: &recordingStore{}}
			if !tc.noKeyring {
				deps.Keyring = testKeyring(t)
			}
			_, err := NewMigrationService(deps).Create(t.Context(), in)
			require.Error(t, err)
			assert.Equal(t, tc.reason, CreateFailureReason(err))
		})
	}
}
