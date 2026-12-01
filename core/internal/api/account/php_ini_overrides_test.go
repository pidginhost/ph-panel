package account_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Rejected overrides must leave the stored map unchanged, including when
// a request mixes a valid override with one that exceeds a limit or could
// inject a directive into the php-fpm pool file.
func TestPHPIniOverrides_Validation_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, userID, accountID := setupAccountRouter(t)
	defer db.Close() //nolint:errcheck
	token := accountToken(t, userID)

	put := func(overrides map[string]string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{"overrides": overrides})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("PUT", "/runtime/ini-overrides", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	stored := func(id uuid.UUID) map[string]string {
		var raw []byte
		if err := db.QueryRow(`SELECT COALESCE(php_ini_overrides, '{}'::jsonb) FROM accounts WHERE id = $1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	valid := map[string]string{"date.timezone": "Europe/Bucharest", "memory_limit": "256M"}
	rec := put(valid)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, valid, stored(accountID))

	for _, bad := range []struct{ key, value string }{
		{"date.timezone", "UTC\nlisten = /run/phpanel/victim.sock"},
		{"date.timezone", "UTC ; comment"},
		{"date.timezone", "[www]"},
		{"date.timezone", "${HOME}"},
		{"date.timezone", strings.Repeat("A", 129)},
		{"memory_limit", strings.Repeat("0", 128) + "1"},
		{"max_execution_time", strings.Repeat("0", 128) + "1"},
		{"memory_limit", "18014398509481984G"},
		{"memory_limit", "2147483649"},
		{"memory_limit", "2097153K"},
	} {
		rec := put(map[string]string{bad.key: bad.value, "post_max_size": "32M"})
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s=%q: got %d %s, want 422", bad.key, bad.value, rec.Code, rec.Body.String())
		}
		assert.Equal(t, valid, stored(accountID), "rejected %s=%q", bad.key, bad.value)
	}

	padded := strings.Repeat("0", 127) + "1"
	rec = put(map[string]string{"date.timezone": "  ", "memory_limit": " 2147483648 ", "max_execution_time": padded})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, map[string]string{"memory_limit": "2147483648", "max_execution_time": padded}, stored(accountID))
}
