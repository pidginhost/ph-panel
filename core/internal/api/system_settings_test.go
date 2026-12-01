package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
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
