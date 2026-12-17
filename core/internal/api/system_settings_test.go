package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// dns.nameservers changes only through the validated admin DNS endpoint
// and its seed marker only at startup.
func TestUpdateSettingsRejectsFleetNameservers(t *testing.T) {
	h := NewSystemSettingsHandler(nil, nil)
	for _, key := range []string{"dns.nameservers", "dns.nameservers.seeded", "dns.anything"} {
		req := httptest.NewRequest(http.MethodPut, "/settings", bytes.NewBufferString(`{"`+key+`":"{}"}`))
		rec := httptest.NewRecorder()
		h.HandleUpdateSettings(rec, req)
		assert.Equal(t, http.StatusBadRequest, rec.Code, key)
		assert.Contains(t, rec.Body.String(), "invalid_setting_key", key)
	}
}

// The static site limits can only go down from their defaults, to a
// positive whole number; other keys under the prefix are unknown.
func TestUpdateSettingsChecksStaticSiteLimits(t *testing.T) {
	h := NewSystemSettingsHandler(nil, nil)
	for body, want := range map[string]string{
		`{"static_sites.max_archive_bytes":"536870913"}`:      "invalid_setting_value",
		`{"static_sites.max_archive_bytes":"0"}`:              "invalid_setting_value",
		`{"static_sites.max_extracted_bytes":"lots"}`:         "invalid_setting_value",
		`{"static_sites.max_entries":"50001"}`:                "invalid_setting_value",
		`{"static_sites.max_entries":"-5"}`:                   "invalid_setting_value",
		`{"static_sites.max_slice_bytes":"1"}`:                "invalid_setting_key",
		`{"branding.name":"x","static_sites.max_entries":""}`: "invalid_setting_value",
	} {
		req := httptest.NewRequest(http.MethodPut, "/settings", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		h.HandleUpdateSettings(rec, req)
		status := http.StatusUnprocessableEntity
		if want == "invalid_setting_key" {
			status = http.StatusBadRequest
		}
		assert.Equal(t, status, rec.Code, body)
		assert.JSONEq(t, `{"error":"`+want+`"}`, rec.Body.String(), body)
	}
}

func TestUpdateSettingsStoresALowerStaticSiteLimit_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() { _ = redis.Close() })
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM system_settings WHERE key='static_sites.max_entries'`)
		_ = db.Close()
	})
	h := NewSystemSettingsHandler(repo.NewSystemSettingsRepo(db), nil)
	req := httptest.NewRequest(http.MethodPut, "/settings", bytes.NewBufferString(`{"static_sites.max_entries":"1000"}`))
	rec := httptest.NewRecorder()
	h.HandleUpdateSettings(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	value, err := repo.NewSystemSettingsRepo(db).Get(t.Context(), "static_sites.max_entries")
	require.NoError(t, err)
	assert.Equal(t, "1000", value)
}
