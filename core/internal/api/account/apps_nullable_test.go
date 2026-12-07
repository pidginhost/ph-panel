package account_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

// Optional fields in legacy rows may be SQL NULL, even though the current
// writer uses empty strings. Reading them must not block the agent fallback.
func TestGetAppSessionFallsBackForNullableRefusedRow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", testAccountPublicURL)
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	t.Cleanup(func() {
		_, err := db.Exec("DELETE FROM app_connections WHERE account_id = $1", accountID)
		require.NoError(t, err)
	})

	for _, app := range []string{"file-manager", "db-manager", "webmail"} {
		for _, tc := range []struct {
			name     string
			username any
			rootPath any
		}{
			{"null username", nil, "/stored-root"},
			{"null root path", "stored-user", nil},
			{"both null", nil, nil},
		} {
			t.Run(app+"/"+tc.name, func(t *testing.T) {
				_, err := db.Exec(`INSERT INTO app_connections
					(account_id, app, protocol, host, port, username, root_path)
					VALUES ($1, $2, 'sftp', 'stored.example.test', 22, $3, $4)
					ON CONFLICT (account_id, app) DO UPDATE SET username = $3, root_path = $4`,
					accountID, app, tc.username, tc.rootPath)
				require.NoError(t, err)

				req := httptest.NewRequest(http.MethodGet, "/apps/"+app+"/session", nil)
				req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

				var resp struct {
					Token string `json:"token"`
				}
				decodeData(t, rec.Body.Bytes(), &resp)
				claims, err := appsdk.ValidateBootstrapToken(config.Load().JWTSecret, resp.Token)
				require.NoError(t, err)
				assert.Equal(t, app, claims.App)
				assert.Equal(t, map[string]any{
					"protocol":         "agent",
					"panel_url":        testAccountPublicURL,
					"origin_panel_url": testAccountPublicURL,
					"api_token":        claims.Credentials["api_token"],
				}, claims.Credentials)
				assert.NotEmpty(t, claims.Credentials["api_token"])
			})
		}
	}
}
