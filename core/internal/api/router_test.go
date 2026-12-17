package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
)

type routerPKIRepo struct {
	items map[models.PKIMaterialKind]*models.PKIMaterial
}

func newRouterPKIRepo() *routerPKIRepo {
	return &routerPKIRepo{items: make(map[models.PKIMaterialKind]*models.PKIMaterial)}
}

func (r *routerPKIRepo) Load(_ context.Context, kind models.PKIMaterialKind) (*models.PKIMaterial, error) {
	item, ok := r.items[kind]
	if !ok {
		return nil, ca.ErrPKIRepoNotFound
	}
	return item, nil
}

func (r *routerPKIRepo) Save(_ context.Context, item *models.PKIMaterial) error {
	r.items[item.Kind] = item
	return nil
}

func (r *routerPKIRepo) LoadOrInsert(_ context.Context, kind models.PKIMaterialKind, generate func() (*models.PKIMaterial, error)) (*models.PKIMaterial, error) {
	if item, ok := r.items[kind]; ok {
		return item, nil
	}
	item, err := generate()
	if err != nil {
		return nil, err
	}
	r.items[kind] = item
	return item, nil
}

func testDeps(_ string) Deps {
	return Deps{
		Config: config.Load(),
		// DB and Redis are nil — only SPA/health tests, no auth.
		// The static dir is passed to NewMux directly, not via Deps.
	}
}

func TestNewRouterServesSPAWhenStaticDirExists(t *testing.T) {
	staticDir := t.TempDir()
	writeTestFile(t, staticDir, "index.html", "<html>core</html>")
	writeTestFile(t, staticDir, "assets/app.js", "console.log('core');")

	router := NewMux(testDeps(staticDir), staticDir)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "core") {
		t.Fatalf("expected index content, got %q", rec.Body.String())
	}
}

func TestNewRouterKeepsAPIRequestsOnAPIHandlers(t *testing.T) {
	staticDir := t.TempDir()
	writeTestFile(t, staticDir, "index.html", "<html>core</html>")

	router := NewMux(testDeps(staticDir), staticDir)

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "\"status\":\"ok\"") {
		t.Fatalf("expected health response, got %q", rec.Body.String())
	}
}

func TestAgentInstallerWithoutBinaryReturnsServiceUnavailable(t *testing.T) {
	caManager, err := ca.LoadOrGenerate(t.Context(), newRouterPKIRepo())
	if err != nil {
		t.Fatal(err)
	}
	deps := testDeps("")
	deps.CA = caManager
	router := NewRouter(deps)

	req := httptest.NewRequest(http.MethodGet, "/api/install/agent.sh?token=test-token", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected status 503, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "agent binary not configured") {
		t.Fatalf("unexpected response body %q", rec.Body.String())
	}
}

// The agent package ships phpanel-agent-tool and phpanel-cgexec with the
// agent, and tenant cron fails without cgexec. A panel that can serve only
// some of them must not hand out an install script.
func TestAgentInstallerWithoutCompanionBinaryReturnsServiceUnavailable(t *testing.T) {
	caManager, err := ca.LoadOrGenerate(t.Context(), newRouterPKIRepo())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		missing    string
		tool, cgex string
	}{
		{missing: "phpanel-agent-tool", tool: "", cgex: "/opt/phpanel/agent/phpanel-cgexec-linux-amd64"},
		{missing: "phpanel-cgexec", tool: "/opt/phpanel/agent/phpanel-agent-tool-linux-amd64", cgex: ""},
	} {
		deps := testDeps("")
		deps.CA = caManager
		deps.AgentBinaryPath = "/opt/phpanel/agent/phpanel-agent-linux-amd64"
		deps.AgentToolBinaryPath = tc.tool
		deps.AgentCgexecBinaryPath = tc.cgex
		router := NewRouter(deps)

		req := httptest.NewRequest(http.MethodGet, "/api/install/agent.sh?token=test-token", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s missing: expected status 503, got %d: %s", tc.missing, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "agent binary not configured: "+tc.missing) {
			t.Fatalf("%s missing: unexpected response body %q", tc.missing, rec.Body.String())
		}
	}
}

func TestAgentDownloadsServeEveryPackagedBinary(t *testing.T) {
	dir := t.TempDir()
	deps := testDeps("")
	deps.AgentBinaryPath = filepath.Join(dir, "phpanel-agent-linux-amd64")
	deps.AgentToolBinaryPath = filepath.Join(dir, "phpanel-agent-tool-linux-amd64")
	deps.AgentCgexecBinaryPath = filepath.Join(dir, "phpanel-cgexec-linux-amd64")
	served := map[string]string{
		"/api/downloads/agent/linux-amd64":      deps.AgentBinaryPath,
		"/api/downloads/agent-tool/linux-amd64": deps.AgentToolBinaryPath,
		"/api/downloads/cgexec/linux-amd64":     deps.AgentCgexecBinaryPath,
	}
	for route, path := range served {
		writeTestFile(t, dir, filepath.Base(path), "payload for "+route)
	}
	router := NewRouter(deps)

	for route := range served {
		req := httptest.NewRequest(http.MethodGet, route, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected status 200, got %d", route, rec.Code)
		}
		if rec.Body.String() != "payload for "+route {
			t.Fatalf("%s: body = %q", route, rec.Body.String())
		}
	}
}

// API tokens are scoped per route only inside /api/account. Every other
// authenticated group must refuse them outright, or a narrow token would
// carry no scope limit there.
func TestAPITokensAreRefusedOutsideAccountRoutes(t *testing.T) {
	raw, _, err := auth.GenerateAPIToken()
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(testDeps(""))

	for _, path := range []string{
		"/api/admin/plans",
		"/api/reseller/accounts",
		"/api/auth/me",
		"/api/auth/me/sessions",
		"/api/auth/me/preferences/core",
		"/api/auth/2fa/status",
		"/api/whitelabel/effective",
		"/api/apps/ping",
		"/api/static-deploys/" + uuid.NewString(),
	} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+raw)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected status 401, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}

	// A deploy ticket is a credential for its own deploy only: the account
	// routes refuse it like any unknown bearer value.
	ticket := staticsite.TicketPrefix + strings.Repeat("A", 43)
	for _, path := range []string{"/api/account/domains", "/api/account/profile", "/api/auth/me"} {
		t.Run("ticket "+path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer "+ticket)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
		})
	}
}

// An archive upload is thousands of slices, so slices must not draw on the
// per-user mutation budget an operator's clicks use. The slices go first: had
// they counted, the control would be refused at once rather than after a
// budget's worth of mutations.
func TestArchiveSlicesSkipTheMutationLimit_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	t.Cleanup(func() { require.NoError(t, redis.Close()) })

	const slices = 200
	cfg := config.Load()
	cfg.IPRateLimitPerMinute = 1000
	for _, mount := range []struct{ role, base string }{
		{"owner", "/api/admin"},
		{"reseller", "/api/reseller"},
	} {
		t.Run(mount.role, func(t *testing.T) {
			_, name := seedUser(t, db, mount.role)
			router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})
			token := loginSession(t, router, cfg, name, "testpass123").access

			slice := mount.base + "/cpanel-migrations/" + uuid.NewString() + "/archive"
			for i := range slices {
				req := httptest.NewRequest(http.MethodPost, slice, strings.NewReader("x"))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/octet-stream")
				req.Header.Set("Content-Range", "bytes 0-0/1")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equal(t, http.StatusNotFound, rec.Code, "slice %d: %s", i+1, rec.Body.String())
				require.Contains(t, rec.Body.String(), "migration_not_found", "the upload handler must be mounted")
			}

			allowed := 0
			for {
				rec := serveJSON(t, router, http.MethodPost,
					mount.base+"/cpanel-migrations/"+uuid.NewString()+"/apply", token, nil)
				if rec.Code == http.StatusTooManyRequests {
					break
				}
				require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), "migration_not_found")
				allowed++
				if allowed > slices {
					t.Fatalf("the mutation limit never applied after %d mutations", allowed)
				}
			}
			require.Equal(t, 60, allowed, "the slices must leave the full mutation budget available")
		})
	}
}

// An account write is refused while the account's node is offline, on both
// operator mounts. The gate reads {id} from the routed URL, so it has to run
// after routing: before it, chi had not resolved {id} and every account write
// went through.
func TestAccountWritesOnAnOfflineNodeAreRefused_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db, redis := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	t.Cleanup(func() { require.NoError(t, redis.Close()) })

	cfg := config.Load()
	cfg.AccountPublicURL = "https://account.example.com"
	ownerID, ownerName := seedUser(t, db, "owner")
	tenantID, _ := seedUser(t, db, "account")
	node := &models.Node{
		Name:        "gate-test-node-" + uuid.NewString()[:8],
		Hostname:    "gate-test.example.com",
		IPAddress:   "192.0.2.10",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 10,
		AgentURL:    "https://192.0.2.10:7443",
		AgentToken:  "test",
	}
	if err := repo.NewNodeRepo(db).Create(t.Context(), node); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	t.Cleanup(func() { db.Exec(`DELETE FROM nodes WHERE id = $1`, node.ID) }) //nolint:errcheck
	accountID := seedAccount(t, db, tenantID, ownerID)
	if _, err := db.Exec(`UPDATE accounts SET node_id = $2 WHERE id = $1`, accountID, node.ID); err != nil {
		t.Fatalf("place account: %v", err)
	}
	router := NewRouter(Deps{DB: db, Redis: redis, Config: cfg})
	token := loginSession(t, router, cfg, ownerName, "testpass123").access

	for _, base := range []string{"/api/admin", "/api/reseller"} {
		rec := serveJSON(t, router, http.MethodPost, base+"/accounts/"+accountID.String()+"/suspend", token, nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "target node is offline") {
			t.Fatalf("%s: suspend on an offline node: status %d: %s", base, rec.Code, rec.Body.String())
		}
	}

	// Impersonation and the panel-side app settings write no node, so an
	// operator can still use them to look into an account during the outage.
	for _, req := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/reseller/accounts/" + accountID.String() + "/impersonate", ""},
		{http.MethodPut, "/api/reseller/accounts/" + accountID.String() + "/apps/file-manager", `{"enabled":true}`},
		{http.MethodPut, "/api/reseller/accounts/" + accountID.String() + "/connections/db-manager", `{"protocol":"mysql","host":"192.0.2.10","port":3306}`},
		{http.MethodDelete, "/api/reseller/accounts/" + accountID.String() + "/connections/db-manager", ""},
	} {
		rec := serveJSON(t, router, req.method, req.path, token, strings.NewReader(req.body))
		require.Equal(t, http.StatusOK, rec.Code, "%s %s: %s", req.method, req.path, rec.Body.String())
	}

	// A heartbeat puts the node back, and the same write passes the gate.
	if err := repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{NodeID: node.ID}); err != nil {
		t.Fatalf("seed node_health: %v", err)
	}
	rec := serveJSON(t, router, http.MethodPost, "/api/admin/accounts/"+accountID.String()+"/suspend", token, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func writeTestFile(t *testing.T, dir, name, content string) {
	t.Helper()

	target := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		t.Fatalf("write failed: %v", err)
	}
}

// The panel serves no Swagger UI: its CSP blocks the UI's inline script
// and no spec was ever generated. The API reference lives in the book.
func TestRouterServesNoSwaggerUI(t *testing.T) {
	staticDir := t.TempDir()
	writeTestFile(t, staticDir, "index.html", "<html>core</html>")
	for name, router := range map[string]http.Handler{
		"api only": NewRouter(testDeps("")),
		"with spa": NewMux(testDeps(staticDir), staticDir),
	} {
		for _, target := range []string{"/swagger/index.html", "/swagger/doc.json"} {
			req := httptest.NewRequest(http.MethodGet, target, nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.NotEqual(t, http.StatusInternalServerError, rec.Code, "%s %s", name, target)
			require.NotContains(t, strings.ToLower(rec.Body.String()), "swagger", "%s %s", name, target)
		}
	}
}
