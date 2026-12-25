package admin_test

import (
	"database/sql"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/ca/catest"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// setupProvisionerRouter wires the admin handler with a CA and a provider
// registry, so the auto-provisioner is live, and no PHPANEL_PUBLIC_URL.
func setupProvisionerRouter(t *testing.T, publicURL string) (*chi.Mux, *sql.DB, uuid.UUID) {
	t.Helper()
	_, db, ownerID := setupTestRouter(t)

	cfg := &config.Config{
		EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		PublicURL:     publicURL,
	}
	// Provisioning needs a CA, but the database's singleton PKI material
	// may belong to another fixture or keyring.
	caMgr := catest.NewFleet(t).Manager

	userRepo := repo.NewUserRepo(db)
	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, userRepo, nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	audit := service.NewAuditLogger(db)
	t.Cleanup(audit.Flush)
	handler := admin.NewHandler(db, cfg, audit, service.NewEventDispatcher(), caMgr, provider.NewRegistry())
	t.Cleanup(handler.Shutdown)
	handler.Routes(r)
	return r, db, ownerID
}

// TestProviderProvisioning_RefusesWithoutPublicURL_Integration: provider
// provisioning hands out the same root-run install command as the manual
// flow, so with no PHPANEL_PUBLIC_URL it refuses rather than return a
// relative URL, and creates no node.
func TestProviderProvisioning_RefusesWithoutPublicURL_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupProvisionerRouter(t, "")
	token := ownerToken(t, ownerID)

	name := "prov-" + uuid.NewString()[:8]
	w := doRequest(t, r, token, "POST", "/providers/"+uuid.NewString()+"/nodes", map[string]any{
		"name": name,
		"spec": map[string]any{"provider_id": uuid.NewString(), "hostname": name + ".example.test"},
	})
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "public_url_not_configured")
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM nodes WHERE name = $1`, name).Scan(&n))
	require.Zero(t, n, "a refused provisioning request created a node")

	nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) {
		n.ProvisionState = models.ProvisionStateError
		message := "previous provisioning failure"
		n.ProvisionError = &message
	})
	defer cleanup()
	nodes := repo.NewNodeRepo(db)
	before, err := nodes.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	w = doRequest(t, r, token, "POST", "/nodes/"+nodeID.String()+"/provision/retry", nil)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "public_url_not_configured")
	require.Zero(t, countBootstrapTokens(t, db, nodeID), "a refused retry minted a bootstrap token")
	after, err := nodes.FindByID(t.Context(), nodeID)
	require.NoError(t, err)
	require.Equal(t, before, after, "a refused retry changed the node")
}

// A node that is ready, or still being set up, has no failed run to repeat.
func TestRetryProvisionRefusesANodeThatDidNotFail(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupProvisionerRouter(t, "https://panel.example.test")
	for _, state := range []string{models.ProvisionStateReady, models.ProvisionStateCreating} {
		nodeID, cleanup := seedFleetNode(t, db, func(n *models.Node) { n.ProvisionState = state })
		t.Cleanup(cleanup)
		w := doRequest(t, r, ownerToken(t, ownerID), "POST", "/nodes/"+nodeID.String()+"/provision/retry", nil)
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		require.JSONEq(t, `{"error":"provision_not_retryable"}`, w.Body.String())
		require.Zero(t, countBootstrapTokens(t, db, nodeID), "a refused retry minted a bootstrap token")
	}
}
