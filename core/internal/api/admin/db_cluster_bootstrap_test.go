package admin_test

import (
	"database/sql"
	"net/http"
	"os"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func createBootstrapCluster(t *testing.T, r http.Handler, db *sql.DB, token string) models.DbCluster {
	t.Helper()
	w := doRequest(t, r, token, "POST", "/db-clusters", map[string]any{
		"name": "ha-boot-" + uuid.NewString()[:8], "engine": "postgresql", "endpoint_host": "10.0.0.70",
	})
	require.Equal(t, 201, w.Code, w.Body.String())
	var cluster models.DbCluster
	decodeData(t, w.Body.Bytes(), &cluster)
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM db_clusters WHERE id = $1", cluster.ID) })
	return cluster
}

func addBootstrapMember(t *testing.T, r http.Handler, db *sql.DB, token, clusterID, name, host string) {
	t.Helper()
	nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) { n.PostgresqlEnabled = true })
	t.Cleanup(cleanup)
	w := doRequest(t, r, token, "POST", "/db-clusters/"+clusterID+"/members", map[string]any{
		"node_id":      nodeID.String(),
		"patroni_name": name,
		"rest_url":     "http://" + host + ":8008",
	})
	require.Equal(t, 201, w.Code, w.Body.String())
}

func testDatabaseURL() string {
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		return dsn
	}
	return "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
}

func setupBootstrapRouterWithCA(t *testing.T) (*chi.Mux, *sql.DB, uuid.UUID) {
	t.Helper()
	_, db, ownerID := setupTestRouter(t)

	cfg := &config.Config{
		EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	keyring, err := cfg.EncryptionKeyring()
	require.NoError(t, err)
	caMgr, err := ca.LoadOrGenerate(t.Context(), repo.NewPKIRepo(db, keyring))
	require.NoError(t, err)
	// LoadOrGenerate persists pki_material (ca_root + panel_cert) sealed under
	// this test's encryption key. The shared integration DB is reused across
	// packages (-p 1), so leaving those rows behind breaks the crypto
	// RotateEncryptionKey tests, which would try to decrypt them with their
	// own key. The caller's deferred db.Close runs before t.Cleanup, so clean
	// up over a fresh connection.
	t.Cleanup(func() {
		cdb, err := sql.Open("postgres", testDatabaseURL())
		if err != nil {
			return
		}
		defer cdb.Close() //nolint:errcheck
		_, _ = cdb.Exec(`DELETE FROM pki_material`)
	})

	userRepo := repo.NewUserRepo(db)
	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, userRepo, nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	handler := admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), caMgr, nil)
	handler.Routes(r)
	return r, db, ownerID
}

func TestBootstrapDbCluster_CANotConfigured(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	w := doRequest(t, r, token, "POST", "/db-clusters/"+uuid.NewString()+"/bootstrap", nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
}

func TestBootstrapDbCluster_NotFound(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupBootstrapRouterWithCA(t)
	token := ownerToken(t, ownerID)

	w := doRequest(t, r, token, "POST", "/db-clusters/"+uuid.NewString()+"/bootstrap", nil)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestBootstrapDbCluster_InsufficientQuorum(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupBootstrapRouterWithCA(t)
	token := ownerToken(t, ownerID)

	cluster := createBootstrapCluster(t, r, db, token)
	addBootstrapMember(t, r, db, token, cluster.ID.String(), "pg1", "10.0.0.71")
	addBootstrapMember(t, r, db, token, cluster.ID.String(), "pg2", "10.0.0.72")

	w := doRequest(t, r, token, "POST", "/db-clusters/"+cluster.ID.String()+"/bootstrap", nil)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
}

func TestBootstrapDbCluster_SingleNodeOverride_SealsAndReports(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupBootstrapRouterWithCA(t)
	token := ownerToken(t, ownerID)

	cluster := createBootstrapCluster(t, r, db, token)
	addBootstrapMember(t, r, db, token, cluster.ID.String(), "pg1", "127.0.0.1")

	w := doRequest(t, r, token, "POST", "/db-clusters/"+cluster.ID.String()+"/bootstrap",
		map[string]any{"allow_single_node": true})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var got struct {
		Bootstrap service.BootstrapResult `json:"bootstrap"`
	}
	decodeData(t, w.Body.Bytes(), &got)
	require.Len(t, got.Bootstrap.Members, 1)
	// The unreachable agent push fails, captured per-member rather than aborting.
	require.NotEmpty(t, got.Bootstrap.Members[0].Error)

	// Secrets were sealed into the cluster row.
	var enc []byte
	require.NoError(t, db.QueryRow("SELECT credentials_enc FROM db_clusters WHERE id = $1", cluster.ID).Scan(&enc))
	require.NotEmpty(t, enc, "etcd PKI must be sealed into credentials_enc")
}

func TestBootstrapDbCluster_InvalidID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, _, ownerID := setupBootstrapRouterWithCA(t)
	token := ownerToken(t, ownerID)

	w := doRequest(t, r, token, "POST", "/db-clusters/not-a-uuid/bootstrap", nil)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

func TestBootstrapDbCluster_CANotConfiguredBeforeDatabase(t *testing.T) {
	h := newClosedDbClusterHandler(t)
	r := chi.NewRouter()
	r.Post("/db-clusters/{id}/bootstrap", h.BootstrapDbCluster)

	w := doRequest(t, r, "", "POST", "/db-clusters/"+uuid.NewString()+"/bootstrap", nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
}
