package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Node service templates are copied into every tenant's app connection, so
// the admin API applies the same per-app protocol allowlist the reseller
// connection API does.
func TestNodeServiceProtocolAllowlist(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	node := &models.Node{
		Name:        "svc-allowlist-" + uuid.NewString(),
		Hostname:    "svc-allowlist-host",
		IPAddress:   "192.0.2.41",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 10,
		AgentURL:    "https://192.0.2.41:9090",
		AgentToken:  "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", node.ID) })
	services := repo.NewNodeServiceRepo(db)

	send := func(method, path string, body map[string]any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req := httptest.NewRequest(method, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	servicesPath := "/nodes/" + node.ID.String() + "/services"

	for _, tc := range []struct{ serviceType, protocol string }{
		{models.ServiceTypeFileManager, "local"},
		{models.ServiceTypeFileManager, "sftp"},
		{models.ServiceTypeDatabase, "agent"},
	} {
		t.Run("create "+tc.serviceType+"/"+tc.protocol, func(t *testing.T) {
			rec := send(http.MethodPost, servicesPath, map[string]any{
				"service_type": tc.serviceType,
				"protocol":     tc.protocol,
				"host":         "files.example.test",
				"port":         21,
				"is_default":   true,
			})
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "protocol")

			stored, err := services.ListByNode(t.Context(), node.ID)
			require.NoError(t, err)
			assert.Empty(t, stored, "a refused template must not be stored")
		})
	}

	var created struct {
		Data models.NodeService `json:"data"`
	}
	rec := send(http.MethodPost, servicesPath, map[string]any{
		"service_type": models.ServiceTypeFileManager,
		"protocol":     "ftp",
		"host":         "files.example.test",
		"port":         21,
		"is_default":   true,
	})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))

	t.Run("update to a refused protocol", func(t *testing.T) {
		rec := send(http.MethodPut, servicesPath+"/"+created.Data.ID.String(), map[string]any{
			"protocol":   "local",
			"root_path":  "/",
			"is_default": true,
		})
		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())

		stored, err := services.FindByID(t.Context(), created.Data.ID)
		require.NoError(t, err)
		require.NotNil(t, stored)
		assert.Equal(t, "ftp", stored.Protocol)
	})
}
