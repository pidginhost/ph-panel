package admin_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestRuntimeSocketPathIsNotAccepted_Integration: the agent owns socket
// placement, so a socket_path sent by an older client is neither stored nor
// returned; the catalog row carries no socket path at all.
func TestRuntimeSocketPathIsNotAccepted_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	version := "sock" + uuid.NewString()[:8]
	w := doRequest(t, r, token, "POST", "/runtimes", map[string]any{
		"name": "php", "version": version, "socket_type": "unix",
		"socket_path": "/run/phpanel/{tenant}/php-fpm.sock",
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	defer db.Exec(`DELETE FROM runtimes WHERE name = 'php' AND version = $1`, version) //nolint:errcheck

	var created struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.NotContains(t, created.Data, "socket_path")

	var columns int
	require.NoError(t, db.QueryRow(`
		SELECT count(*) FROM information_schema.columns
		 WHERE table_name = 'runtimes' AND column_name = 'socket_path'`).Scan(&columns))
	require.Zero(t, columns, "runtimes still has a socket_path column")

	w = doRequest(t, r, token, "GET", "/runtimes", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "socket_path")
}
