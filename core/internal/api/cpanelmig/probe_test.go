package cpanelmig_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/cpanelmig"
	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/models"
)

// The probe answers a reseller with a fixed reason code, never the error
// text, which would name the resolved address and quote the target.
func TestProbeAnswersWithAFixedReason(t *testing.T) {
	deny := func(context.Context) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.10")}, nil
	}
	h := cpanelmig.New(cpanelmig.Deps{Service: cpanel.NewMigrationService(cpanel.MigrationDeps{Deny: deny})})

	for _, tc := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"source_host":"93.184.216.10","source_username":"bob","source_token":"secret"}`, http.StatusBadGateway, "source_not_public"},
		{`{"source_host":"127.0.0.1","source_port":2083,"source_username":"bob","source_token":"secret"}`, http.StatusBadGateway, "source_not_public"},
		{`{"source_host":"93.184.216.34","source_port":22,"source_username":"bob","source_token":"secret"}`, http.StatusUnprocessableEntity, "source_port_not_allowed"},
		{`{"source_host":"bad host/","source_username":"bob","source_token":"secret"}`, http.StatusUnprocessableEntity, "source_invalid"},
		{`{"source_host":"93.184.216.34","source_username":"root","source_token":"secret"}`, http.StatusUnprocessableEntity, "source_username_invalid"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.Probe(rec, httptest.NewRequest(http.MethodPost, "/cpanel-migrations/probe", strings.NewReader(tc.body)))

			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			var resp struct {
				Error string `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.Equal(t, tc.code, resp.Error)
			require.NotContains(t, rec.Body.String(), "93.184.216")
			require.NotContains(t, rec.Body.String(), "127.0.0.1")
		})
	}
}

type readinessSource struct {
	cpanel.SourceClient
	probe *cpanel.SourceProbe
}

func (s readinessSource) Probe(context.Context) (*cpanel.SourceProbe, error) { return s.probe, nil }

// A source that answers but cannot hold its own backup is a 200 with a reason
// code and the two numbers the sentence needs.
func TestProbeNamesAShortQuotaWithACodeAndNumbers(t *testing.T) {
	h := cpanelmig.New(cpanelmig.Deps{Service: cpanel.NewMigrationService(cpanel.MigrationDeps{
		Source: func(models.CpanelMigration, string) (cpanel.SourceClient, error) {
			return readinessSource{probe: &cpanel.SourceProbe{
				MainDomain: "example.com", BackupFeature: cpanel.FeatureOn, QuotaMBUsed: 600, QuotaMBLimit: 1000,
			}}, nil
		},
	})})

	rec := httptest.NewRecorder()
	h.Probe(rec, httptest.NewRequest(http.MethodPost, "/cpanel-migrations/probe",
		strings.NewReader(`{"source_host":"cpanel.example.test","source_username":"bob","source_token":"secret"}`)))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var resp struct {
		Data struct {
			Ready          bool     `json:"ready"`
			Reason         string   `json:"reason"`
			QuotaFreeMB    *float64 `json:"quota_free_mb"`
			BackupNeededMB *float64 `json:"backup_needed_mb"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.False(t, resp.Data.Ready)
	require.Equal(t, "source_quota_too_small", resp.Data.Reason)
	require.NotNil(t, resp.Data.QuotaFreeMB)
	require.NotNil(t, resp.Data.BackupNeededMB)
	require.InDelta(t, 400, *resp.Data.QuotaFreeMB, 0.001)
	require.InDelta(t, 600, *resp.Data.BackupNeededMB, 0.001)
	require.NotContains(t, rec.Body.String(), "cpanel migration")
}
