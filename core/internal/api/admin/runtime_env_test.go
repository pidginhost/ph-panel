package admin_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestUpdateRuntime_InvalidEnv_Integration: an update carrying env the agent
// would refuse is a 422 and leaves the stored row as it was.
func TestUpdateRuntime_InvalidEnv_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	id := seedRuntimeRow(t, db, "php", "env"+uuid.NewString()[:8], nil)

	for _, env := range []map[string]string{
		{"BAD-KEY": "v"},
		{"GOOD": "a\nb"},
		{"GOOD": "a\x00b"},
	} {
		w := doRequest(t, r, token, "PUT", "/runtimes/"+id.String(), map[string]any{
			"binary": "/usr/sbin/php-fpm8.4", "socket_type": "unix", "env": env,
		})
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, "env %q: %s", env, w.Body.String())

		var stored []byte
		require.NoError(t, db.QueryRow(`SELECT env FROM runtimes WHERE id = $1`, id).Scan(&stored))
		var got map[string]string
		require.NoError(t, json.Unmarshal(stored, &got))
		require.Empty(t, got, "env %q: a rejected update changed the stored env", env)
	}

	w := doRequest(t, r, token, "PUT", "/runtimes/"+id.String(), map[string]any{
		"binary": "/usr/sbin/php-fpm8.4", "socket_type": "unix", "env": map[string]string{"LANG": "C.UTF-8"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
