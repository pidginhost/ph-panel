package admin_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func TestAdminRuntimeChoicesForNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	nodeID := seedRuntimeNode(t, db, "choices-"+uuid.NewString(), []string{"edge"})
	version := "c" + uuid.NewString()[:8]
	seedRuntimeRow(t, db, "php", version, []string{"other"})
	seedRuntimeRow(t, db, "custom", "1.0+build", nil)

	get := func(path string, status int) []models.Runtime {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, rec.Body.String())
		var rows []models.Runtime
		if status == http.StatusOK {
			decodeData(t, rec.Body.Bytes(), &rows)
		}
		return rows
	}
	path := "/runtimes?node_id=" + nodeID.String()
	// No heartbeat and old-agent heartbeats both keep built-in choices.
	for _, capabilities := range [][]string{nil, {"waf"}, {"runtime-static-1", "runtime-php-8_5", service.RuntimeCapability("php", version)}} {
		if capabilities != nil {
			require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
				NodeID: nodeID, Capabilities: capabilities,
			}))
		}
		rows := get(path, http.StatusOK)
		choices := make(map[string][]string)
		for _, row := range rows {
			choices[row.Name] = append(choices[row.Name], row.Version)
		}
		require.NotContains(t, choices["php"], version, "node labels still apply")
		if len(capabilities) > 1 {
			require.Equal(t, map[string][]string{"php": {"8.5"}, "static": {"1"}}, choices)
		} else {
			require.Contains(t, choices["php"], "8.4")
			require.Contains(t, choices["custom"], "1.0+build")
		}
	}
	require.Greater(t, len(get("/runtimes", http.StatusOK)), 2, "catalog management remains fleet-wide")
	get("/runtimes?node_id=invalid", http.StatusBadRequest)
	get("/runtimes?node_id="+uuid.NewString(), http.StatusNotFound)
}

func TestAdminRuntimeUpdatesPreserveUnavailableCurrentRuntime(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _ := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	nodeID := seedRuntimeNode(t, db, "runtime-edit-"+uuid.NewString(), []string{})
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: nodeID, Capabilities: []string{"runtime-php-8_5"},
	}))
	accountID := seedRuntimeAccount(t, db, ownerID, nodeID, "runtime-edit-"+uuid.NewString()[:8], "php", "8.4")
	otherNode := seedRuntimeNode(t, db, "runtime-other-"+uuid.NewString(), []string{})
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: otherNode, Capabilities: []string{"runtime-static-1"},
	}))

	for _, tc := range []struct {
		name, body, version string
		status              int
	}{
		{"unchanged runtime", `{"runtime_name":"php","runtime_version":"8.4","override_disk_space_mb":2048}`, "8.4", 200},
		{"unavailable switch", `{"runtime_name":"php","runtime_version":"8.3"}`, "8.4", 422},
		{"incomplete tuple", `{"runtime_name":"php"}`, "8.4", 422},
		{"available switch", `{"runtime_name":"php","runtime_version":"8.5"}`, "8.5", 200},
		{"same runtime on another node", `{"node_id":"` + otherNode.String() + `","runtime_name":"php","runtime_version":"8.5"}`, "8.5", 422},
		{"node-only move", `{"node_id":"` + otherNode.String() + `"}`, "8.5", 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/accounts/"+accountID.String(), bytes.NewBufferString(tc.body))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.Equal(t, tc.version, account.RuntimeVersion)
			require.Equal(t, nodeID, *account.NodeID)
			require.NotNil(t, account.OverrideDiskSpaceMB)
			require.EqualValues(t, 2048, *account.OverrideDiskSpaceMB)
		})
	}
}
