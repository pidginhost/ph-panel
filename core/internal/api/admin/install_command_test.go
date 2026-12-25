package admin_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/ca/catest"
	"github.com/pidginhost/ph-panel/core/internal/config"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// setupInstallCommandRouter wires the admin handler with a CA, so the
// bootstrap endpoints are live, and the given PHPANEL_PUBLIC_URL.
func setupInstallCommandRouter(t *testing.T, publicURL string) (*chi.Mux, *sql.DB, uuid.UUID) {
	t.Helper()
	_, db, ownerID := setupTestRouter(t)

	cfg := &config.Config{
		EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		PublicURL:     publicURL,
	}
	// URL generation needs a CA, but must not load or replace the database's
	// singleton PKI material, which may belong to another fixture or keyring.
	caMgr := catest.NewFleet(t).Manager

	userRepo := repo.NewUserRepo(db)
	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, userRepo, nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	audit := service.NewAuditLogger(db)
	t.Cleanup(audit.Flush)
	handler := admin.NewHandler(db, cfg, audit, service.NewEventDispatcher(), caMgr, nil)
	t.Cleanup(handler.Shutdown)
	handler.Routes(r)
	return r, db, ownerID
}

// issueInstallCommand posts the request the way a spoofing client would:
// a forged Host and forwarding headers naming an attacker's origin.
func issueInstallCommand(t *testing.T, r http.Handler, token string, nodeID uuid.UUID) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/nodes/"+nodeID.String()+"/install-command", nil)
	req.Host = "attacker.example"
	req.Header.Set("X-Forwarded-Host", "attacker.example")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func countBootstrapTokens(t *testing.T, db *sql.DB, nodeID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM bootstrap_tokens WHERE node_id = $1`, nodeID).Scan(&n))
	return n
}

// TestIssueInstallCommand_UsesConfiguredPublicURL_Integration: the one-liner
// an operator pastes as root on a new server is built from
// PHPANEL_PUBLIC_URL, never from the request's Host or forwarding headers.
func TestIssueInstallCommand_UsesConfiguredPublicURL_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupInstallCommandRouter(t, "https://panel.example.test/")
	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	w := issueInstallCommand(t, r, ownerToken(t, ownerID), nodeID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "attacker.example")

	var resp struct {
		Data struct {
			InstallURL     string `json:"install_url"`
			InstallCommand string `json:"install_command"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.True(t, strings.HasPrefix(resp.Data.InstallURL, "https://panel.example.test/api/install/agent.sh?token="),
		"install_url %q", resp.Data.InstallURL)
	require.Contains(t, resp.Data.InstallCommand, resp.Data.InstallURL)
}

// TestIssueInstallCommand_RefusesWithoutPublicURL_Integration: with no
// configured origin the panel refuses instead of trusting the request, and
// mints no token for a command it cannot build.
func TestIssueInstallCommand_RefusesWithoutPublicURL_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupInstallCommandRouter(t, "")
	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	w := issueInstallCommand(t, r, ownerToken(t, ownerID), nodeID)
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "public_url_not_configured")
	require.NotContains(t, w.Body.String(), "attacker.example")
	require.Zero(t, countBootstrapTokens(t, db, nodeID), "a refused request minted a bootstrap token")
}

func TestBootstrapFixtures_PreservePKI_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, _ := setupTestRouter(t)
	// Populate an otherwise empty store without replacing existing material.
	// The fixture must not need to decrypt these unrelated keys.
	marker := []byte(uuid.NewString())
	_, err := db.Exec(`INSERT INTO pki_material
		(kind, cert_pem, private_key_encrypted, not_before, not_after)
		VALUES ('ca_root', 'fixture sentinel', $1, NOW(), NOW() + INTERVAL '1 year'),
		       ('panel_cert', 'fixture sentinel', $1, NOW(), NOW() + INTERVAL '1 year')
		ON CONFLICT (kind) DO NOTHING`, marker)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM pki_material WHERE private_key_encrypted = $1`, marker)
		require.NoError(t, err)
	})
	snapshot := func(t *testing.T) string {
		t.Helper()
		var rows string
		require.NoError(t, db.QueryRow(`SELECT COALESCE(jsonb_agg(to_jsonb(p) ORDER BY kind), '[]'::jsonb)::text
			FROM pki_material p`).Scan(&rows))
		return rows
	}
	before := snapshot(t)
	t.Run("install command", func(t *testing.T) {
		r, fixtureDB, ownerID := setupInstallCommandRouter(t, "https://panel.example.test")
		require.Equal(t, before, snapshot(t), "fixture setup changed unrelated PKI")
		nodeID, cleanup := seedFleetNode(t, fixtureDB, nil)
		t.Cleanup(cleanup)
		w := issueInstallCommand(t, r, ownerToken(t, ownerID), nodeID)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	})
	require.Equal(t, before, snapshot(t), "fixture cleanup changed unrelated PKI")
	t.Run("provider provisioning", func(t *testing.T) {
		r, fixtureDB, ownerID := setupProvisionerRouter(t, "")
		require.Equal(t, before, snapshot(t), "fixture setup changed unrelated PKI")
		nodeID, cleanup := seedFleetNode(t, fixtureDB, nil)
		t.Cleanup(cleanup)
		w := doRequest(t, r, ownerToken(t, ownerID), "POST", "/nodes/"+nodeID.String()+"/provision/retry", nil)
		require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	})
	require.Equal(t, before, snapshot(t), "fixture cleanup changed unrelated PKI")
}
