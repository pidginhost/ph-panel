package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/agentstub"
	"github.com/pidginhost/ph-panel/core/internal/bootstrap"
	"github.com/pidginhost/ph-panel/core/internal/ca"
	coredb "github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// A reinstall of a static node keeps its DNS server only if the script
// names it in agent.yaml.
func TestAgentInstallerFollowsStaticNodeDNS(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		dsn = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := coredb.Connect(dsn)
	if err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, coredb.RunMigrations(dsn, os.DirFS("../../migrations")))

	caManager, err := ca.LoadOrGenerate(t.Context(), newRouterPKIRepo())
	require.NoError(t, err)
	deps := testDeps("")
	deps.DB, deps.CA = db, caManager
	deps.Config.PublicURL = "https://panel.example.com"
	deps.AgentBinaryPath = agentstub.Build(t)
	dir := t.TempDir()
	writeTestFile(t, dir, "tool", "tool")
	writeTestFile(t, dir, "cgexec", "cgexec")
	deps.AgentToolBinaryPath = filepath.Join(dir, "tool")
	deps.AgentCgexecBinaryPath = filepath.Join(dir, "cgexec")
	router := NewRouter(deps)
	tokens := bootstrap.NewTokenService(repo.NewBootstrapTokenRepo(db), caManager)

	for _, dns := range []bool{true, false} {
		node := &models.Node{
			Name: "sinst-" + uuid.NewString()[:8], Hostname: "sinst.example.test", IPAddress: "192.0.2.87",
			Mode: models.NodeModeAllInOne, NodeType: models.NodeTypeStatic,
			Status: models.NodeStatusActive, DNSEnabled: dns,
		}
		require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID) })
		token, _, err := tokens.Issue(t.Context(), node.ID, time.Minute)
		require.NoError(t, err)

		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/install/agent.sh?token="+token, nil))
		require.Equalf(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		script := rec.Body.String()
		assert.Contains(t, script, `profile: "static"`)
		if dns {
			assert.Contains(t, script, "  web: \"nginx\"\n  dns: \"knot\"\n")
		} else {
			assert.NotContains(t, script, `dns: "knot"`)
		}
	}
}
