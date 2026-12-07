package admin

import (
	"crypto/tls"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

func TestBootstrapDbCluster_DatabaseErrorAfterMTLSConfigured(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable")
	require.NoError(t, err)

	cfg := &config.Config{
		EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	}
	keyring, err := cfg.EncryptionKeyring()
	require.NoError(t, err)
	nodeTLS, err := agentclient.NewNodeTLS(&tls.Config{MinVersion: tls.VersionTLS13})
	require.NoError(t, err)
	h := &Handler{
		dbClusters:   repo.NewDbClusterRepo(db),
		applyPusher:  service.NewApplyChangePusher(db, nil, nodeTLS),
		audit:        service.NewAuditLogger(db),
		encKeyring:   keyring,
		agentDialTLS: nodeTLS,
	}
	require.NoError(t, db.Close())

	r := chi.NewRouter()
	r.Post("/db-clusters/{id}/bootstrap", h.BootstrapDbCluster)
	req := httptest.NewRequest(http.MethodPost, "/db-clusters/"+uuid.NewString()+"/bootstrap", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
}

func TestBootstrapDbCluster_PusherNotConfigured(t *testing.T) {
	nodeTLS, err := agentclient.NewNodeTLS(&tls.Config{MinVersion: tls.VersionTLS13})
	require.NoError(t, err)
	h := &Handler{agentDialTLS: nodeTLS}

	r := chi.NewRouter()
	r.Post("/db-clusters/{id}/bootstrap", h.BootstrapDbCluster)
	req := httptest.NewRequest(http.MethodPost, "/db-clusters/"+uuid.NewString()+"/bootstrap", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "bootstrap_not_configured")
}

func TestDbClusterBootstrapError_NoPrimary(t *testing.T) {
	status, code := dbClusterBootstrapError(service.ErrNoPrimary)
	require.Equal(t, http.StatusUnprocessableEntity, status)
	require.Equal(t, "db_cluster_no_primary", code)
}
