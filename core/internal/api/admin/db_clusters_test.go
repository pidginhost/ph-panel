package admin_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func doRequest(t *testing.T, r http.Handler, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func newDbClusterHandlerForDB(t *testing.T, db *sql.DB) *admin.Handler {
	t.Helper()
	cfg := &config.Config{
		EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	return admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil)
}

func newClosedDbClusterHandler(t *testing.T) *admin.Handler {
	t.Helper()
	db, err := sql.Open("postgres", "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable")
	require.NoError(t, err)
	h := newDbClusterHandlerForDB(t, db)
	require.NoError(t, db.Close())
	return h
}

func TestCreateDbCluster_Success(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	name := "ha-api-" + uuid.NewString()[:8]
	w := doRequest(t, r, token, "POST", "/db-clusters", map[string]any{
		"name":          name,
		"engine":        "postgresql",
		"endpoint_host": "10.0.0.50",
	})
	require.Equal(t, 201, w.Code, w.Body.String())

	var got models.DbCluster
	decodeData(t, w.Body.Bytes(), &got)
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", got.ID) }()

	require.Equal(t, name, got.Name)
	require.Equal(t, "postgresql", got.Engine)
	require.Equal(t, 5000, got.WritePort)
	require.Equal(t, 5001, got.ReadPort)
	require.Equal(t, models.DbClusterSyncModeOn, got.SyncMode)
	require.Equal(t, models.DbClusterEtcdDedicated, got.EtcdTopology)
	require.Equal(t, models.DbClusterStatusActive, got.Status)
}

func TestCreateDbCluster_Validation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	cases := []map[string]any{
		{"engine": "postgresql", "endpoint_host": "h"},         // missing name
		{"name": "x", "endpoint_host": "h"},                    // missing engine
		{"name": "x", "engine": "redis", "endpoint_host": "h"}, // bad engine
		{"name": "x", "engine": "postgresql"},                  // missing endpoint
		{"name": "x", "engine": "postgresql", "endpoint_host": "h", "sync_mode": "bogus"},
	}
	for i, body := range cases {
		w := doRequest(t, r, token, "POST", "/db-clusters", body)
		require.GreaterOrEqualf(t, w.Code, 400, "case %d should be rejected: %s", i, w.Body.String())
		require.Lessf(t, w.Code, 500, "case %d should be a 4xx not 5xx: %s", i, w.Body.String())
	}
}

func TestListDbClusters(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	name := "ha-list-" + uuid.NewString()[:8]
	w := doRequest(t, r, token, "POST", "/db-clusters", map[string]any{
		"name": name, "engine": "postgresql", "endpoint_host": "10.0.0.51",
	})
	require.Equal(t, 201, w.Code, w.Body.String())
	var created models.DbCluster
	decodeData(t, w.Body.Bytes(), &created)
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", created.ID) }()

	w = doRequest(t, r, token, "POST", "/db-clusters", map[string]any{
		"name": "ha-list-disabled-" + uuid.NewString()[:8], "engine": "postgresql", "endpoint_host": "10.0.0.56", "status": "disabled",
	})
	require.Equal(t, 201, w.Code, w.Body.String())
	var disabled models.DbCluster
	decodeData(t, w.Body.Bytes(), &disabled)
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", disabled.ID) }()

	w = doRequest(t, r, token, "GET", "/db-clusters", nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	var list []models.DbCluster
	decodeData(t, w.Body.Bytes(), &list)
	var foundActive, foundDisabled bool
	for _, c := range list {
		if c.ID == created.ID {
			foundActive = true
		}
		if c.ID == disabled.ID {
			foundDisabled = true
		}
	}
	require.True(t, foundActive, "created active cluster missing from list")
	require.True(t, foundDisabled, "created disabled cluster missing from list")
}

func TestGetDbClusterWithMembers_AndAddMember(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	w := doRequest(t, r, token, "POST", "/db-clusters", map[string]any{
		"name": "ha-mem-api-" + uuid.NewString()[:8], "engine": "postgresql", "endpoint_host": "10.0.0.52",
	})
	require.Equal(t, 201, w.Code, w.Body.String())
	var cluster models.DbCluster
	decodeData(t, w.Body.Bytes(), &cluster)
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()

	nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) {
		n.PostgresqlEnabled = true
	})
	defer cleanup()

	// Add a member.
	w = doRequest(t, r, token, "POST", "/db-clusters/"+cluster.ID.String()+"/members", map[string]any{
		"node_id":      nodeID.String(),
		"patroni_name": "pg1",
		"rest_url":     "http://10.0.0.53:8008",
		"role":         "leader",
	})
	require.Equal(t, 201, w.Code, w.Body.String())

	// Node should now be stamped with the cluster id.
	var stamped uuid.UUID
	require.NoError(t, db.QueryRow("SELECT db_cluster_id FROM nodes WHERE id = $1", nodeID).Scan(&stamped))
	require.Equal(t, cluster.ID, stamped)

	// GET cluster returns it with members.
	w = doRequest(t, r, token, "GET", "/db-clusters/"+cluster.ID.String(), nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	var detail struct {
		Cluster models.DbCluster         `json:"cluster"`
		Members []models.DbClusterMember `json:"members"`
	}
	decodeData(t, w.Body.Bytes(), &detail)
	require.Equal(t, cluster.ID, detail.Cluster.ID)
	require.Len(t, detail.Members, 1)
	require.Equal(t, nodeID, detail.Members[0].NodeID)
	require.Equal(t, models.DbClusterMemberRoleLeader, detail.Members[0].Role)
}

func TestAddDbClusterMember_NodeMustSupportClusterEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	w := doRequest(t, r, token, "POST", "/db-clusters", map[string]any{
		"name": "ha-node-cap-" + uuid.NewString()[:8], "engine": "postgresql", "endpoint_host": "10.0.0.57",
	})
	require.Equal(t, 201, w.Code, w.Body.String())
	var cluster models.DbCluster
	decodeData(t, w.Body.Bytes(), &cluster)
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	w = doRequest(t, r, token, "POST", "/db-clusters/"+cluster.ID.String()+"/members", map[string]any{
		"node_id":      nodeID.String(),
		"patroni_name": "pg1",
		"rest_url":     "http://10.0.0.58:8008",
	})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())

	var stamped sql.NullString
	require.NoError(t, db.QueryRow("SELECT db_cluster_id FROM nodes WHERE id = $1", nodeID).Scan(&stamped))
	require.False(t, stamped.Valid, "node without database capability must not be stamped as a member")
}

func TestAddDbClusterMember_UnknownNode(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	w := doRequest(t, r, token, "POST", "/db-clusters", map[string]any{
		"name": "ha-badnode-" + uuid.NewString()[:8], "engine": "postgresql", "endpoint_host": "10.0.0.54",
	})
	require.Equal(t, 201, w.Code, w.Body.String())
	var cluster models.DbCluster
	decodeData(t, w.Body.Bytes(), &cluster)
	defer func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) }()

	w = doRequest(t, r, token, "POST", "/db-clusters/"+cluster.ID.String()+"/members", map[string]any{
		"node_id":      uuid.NewString(),
		"patroni_name": "pg1",
		"rest_url":     "http://10.0.0.55:8008",
	})
	require.GreaterOrEqual(t, w.Code, 400, w.Body.String())
	require.Less(t, w.Code, 500, w.Body.String())
}

func TestCreateDbCluster_DatabaseError(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Post("/db-clusters", h.CreateDbCluster)

	w := doRequest(t, r, "", "POST", "/db-clusters", map[string]any{
		"name": "ha-db-error", "engine": "postgresql", "endpoint_host": "10.0.0.59",
	})
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
}

func TestGetDbCluster_DatabaseError(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Get("/db-clusters/{id}", h.GetDbCluster)

	w := doRequest(t, r, "", "GET", "/db-clusters/"+uuid.NewString(), nil)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
}

func TestAddDbClusterMember_DatabaseError(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Post("/db-clusters/{id}/members", h.AddDbClusterMember)

	w := doRequest(t, r, "", "POST", "/db-clusters/"+uuid.NewString()+"/members", map[string]any{
		"node_id":      uuid.NewString(),
		"patroni_name": "pg1",
		"rest_url":     "http://10.0.0.60:8008",
	})
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
}
