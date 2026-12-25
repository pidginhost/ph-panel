package account_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/appsdk"
)

const testAccountPublicURL = "https://panel.example.test"

// logBuffer is a bytes.Buffer safe to hand to a logger while other goroutines
// may still write to it.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Accounts provisioned before the protocol allowlist can still hold a stored
// row with a refused protocol, such as the old "sftp" file manager default or
// "local". The launch must ignore that row, log it, and hand out the same
// core-built agent session an account without a stored connection gets. No
// field of the refused row may reach the token.
func TestGetAppSessionFallsBackToAgentForRefusedStoredRow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", testAccountPublicURL)
	t.Setenv("ENCRYPTION_KEY", strings.Repeat("ab", 32))
	t.Setenv("ENCRYPTION_KEY_PREVIOUS", "")

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	secret := config.Load().JWTSecret
	conns := repo.NewAppConnectionRepo(db)
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM app_connections WHERE account_id = $1", accountID) })

	var logs logBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	for _, tc := range []struct{ app, protocol string }{
		{"file-manager", "sftp"},
		{"file-manager", "local"},
		{"db-manager", "agent"},
		{"webmail", "smtp"},
	} {
		t.Run(tc.app+"/"+tc.protocol, func(t *testing.T) {
			logStart := len(logs.String())
			require.NoError(t, conns.Upsert(t.Context(), &models.AppConnection{
				AccountID:      accountID,
				App:            tc.app,
				Protocol:       tc.protocol,
				Host:           "stored.example.test",
				Port:           22,
				Username:       "stored-user",
				RootPath:       "/",
				CredentialsEnc: []byte("invalid-ciphertext"),
				ExtraConfig:    json.RawMessage(`{"tls":"invalid","panel_url":"https://stored.example.test","api_token":"stored-token"}`),
			}))

			req := httptest.NewRequest(http.MethodGet, "/apps/"+tc.app+"/session", nil)
			req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			var resp struct {
				Token string `json:"token"`
			}
			decodeData(t, rec.Body.Bytes(), &resp)
			claims, err := appsdk.ValidateBootstrapToken(secret, resp.Token)
			require.NoError(t, err)
			creds := claims.Credentials
			assert.Equal(t, "agent", creds["protocol"])
			assert.Equal(t, testAccountPublicURL, creds["panel_url"])
			assert.NotEmpty(t, creds["api_token"])
			assert.Equal(t, map[string]any{
				"protocol":         "agent",
				"panel_url":        testAccountPublicURL,
				"origin_panel_url": testAccountPublicURL,
				"api_token":        creds["api_token"],
			}, creds, "the refused row must not reach the token")
			assert.NotEqual(t, "stored-token", creds["api_token"])

			logged := logs.String()[logStart:]
			assert.Contains(t, logged, "level=WARN")
			assert.Contains(t, logged, "app="+tc.app)
			assert.Contains(t, logged, "protocol="+tc.protocol)
			assert.Contains(t, logged, accountID.String())
		})
	}
}

// The app servers send a freshly minted panel bearer token to panel_url, and
// origin_panel_url becomes the app's "Back to Panel" link. Both must come
// from configuration: a request that reaches the panel under a foreign Host
// must not steer either one.
func TestGetAppSessionPanelURLsIgnoreRequestHost(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	// The trailing slash proves the configured origin is normalised.
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", testAccountPublicURL+"/")

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	secret := config.Load().JWTSecret
	token := accountToken(t, userID)

	launch := func(t *testing.T, app string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/apps/"+app+"/session", nil)
		req.Host = "attacker.example:8443"
		req.Header.Set("X-Forwarded-Host", "attacker.example")
		req.Header.Set("X-Forwarded-Proto", "http")
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		var resp struct {
			Token string `json:"token"`
		}
		decodeData(t, rec.Body.Bytes(), &resp)
		claims, err := appsdk.ValidateBootstrapToken(secret, resp.Token)
		require.NoError(t, err)
		for key, value := range claims.Credentials {
			if s, ok := value.(string); ok {
				assert.NotContains(t, s, "attacker.example", "credential %q", key)
			}
		}
		return claims.Credentials
	}

	t.Run("dns-manager panel provider", func(t *testing.T) {
		creds := launch(t, "dns-manager")
		assert.Equal(t, testAccountPublicURL, creds["panel_url"])
		assert.Equal(t, testAccountPublicURL, creds["origin_panel_url"])
	})

	for _, app := range []string{"file-manager", "db-manager", "webmail"} {
		t.Run(app+" agent fallback", func(t *testing.T) {
			creds := launch(t, app)
			assert.Equal(t, "agent", creds["protocol"])
			assert.Equal(t, testAccountPublicURL, creds["panel_url"])
			assert.Equal(t, testAccountPublicURL, creds["origin_panel_url"])
		})
	}

	t.Run("file-manager stored connection", func(t *testing.T) {
		require.NoError(t, repo.NewAppConnectionRepo(db).Upsert(t.Context(), &models.AppConnection{
			AccountID:   accountID,
			App:         "file-manager",
			Protocol:    "ftp",
			Host:        "ftp.example.test",
			Port:        21,
			RootPath:    "/home/tenant",
			ExtraConfig: json.RawMessage(`{}`),
		}))
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM app_connections WHERE account_id = $1", accountID) })

		creds := launch(t, "file-manager")
		assert.Equal(t, "ftp", creds["protocol"])
		assert.NotContains(t, creds, "panel_url")
		assert.Equal(t, testAccountPublicURL, creds["origin_panel_url"])
	})
}

// Without a configured account origin there is no trustworthy panel URL to
// put in a launch token, so no token is minted.
func TestGetAppSessionRequiresAccountPublicURL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", "")

	router, db, userID, _ := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })

	for _, app := range []string{"dns-manager", "file-manager", "db-manager"} {
		t.Run(app, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/apps/"+app+"/session", nil)
			req.Host = "attacker.example"
			req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			assert.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "account_url_not_configured")
			assert.False(t, strings.Contains(rec.Body.String(), `"token"`), "no launch token may be minted")
		})
	}
}

// Existing nodes can carry node service templates from before the protocol
// allowlist, such as the old admin default "sftp" for the file manager.
// Creating an account on such a node must still succeed, provision the valid
// templates, skip the refused one, and launch the file manager with core's
// agent session.
func TestAccountOnNodeWithRefusedTemplateLaunchesAgentFileManager(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", testAccountPublicURL)

	router, db, _, _ := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })

	node := &models.Node{
		Name:        "refused-template-" + uuid.NewString()[:8],
		Hostname:    "refused-template-host",
		IPAddress:   "192.0.2.42",
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 1000,
		AgentURL:    "https://192.0.2.42:9090",
		AgentToken:  "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{NodeID: node.ID}))
	services := repo.NewNodeServiceRepo(db)
	mariadb := "mariadb"
	for _, svc := range []*models.NodeService{
		{NodeID: node.ID, ServiceType: models.ServiceTypeDatabase, Engine: &mariadb, Protocol: "mysql", Host: "db.example.test", Port: 3306, IsDefault: true, ExtraConfig: json.RawMessage(`{}`)},
		{NodeID: node.ID, ServiceType: models.ServiceTypeFileManager, Protocol: "sftp", Host: "files.example.test", Port: 22, IsDefault: true, ExtraConfig: json.RawMessage(`{}`)},
	} {
		require.NoError(t, services.Create(t.Context(), svc))
	}

	owner, err := repo.NewUserRepo(db).FindByUsername(t.Context(), "test-acc-owner")
	require.NoError(t, err)
	require.NotNil(t, owner)
	suffix := uuid.NewString()[:8]
	accounts := service.NewAccountService(db, service.NewNodeProvisionService(db), nil)
	acct, user, err := accounts.CreateAccount(t.Context(), service.CreateAccountInput{
		Username:   "rt-" + suffix,
		Email:      "rt-" + suffix + "@test.local",
		Password:   "testpass",
		ResellerID: owner.ID,
		NodeID:     &node.ID,
		MainDomain: suffix + ".test.local",
	})
	require.NoError(t, err, "a refused template must not fail account creation")
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", acct.ID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", user.ID)
		_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", node.ID)
	})

	conns := repo.NewAppConnectionRepo(db)
	dbConn, err := conns.FindByAccountAndApp(t.Context(), acct.ID, "db-manager")
	require.NoError(t, err)
	require.NotNil(t, dbConn)
	fmConn, err := conns.FindByAccountAndApp(t.Context(), acct.ID, "file-manager")
	require.NoError(t, err)
	assert.Nil(t, fmConn)

	req := httptest.NewRequest(http.MethodGet, "/apps/file-manager/session", nil)
	req.Header.Set("Authorization", "Bearer "+accountToken(t, user.ID))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var resp struct {
		Token string `json:"token"`
	}
	decodeData(t, rec.Body.Bytes(), &resp)
	claims, err := appsdk.ValidateBootstrapToken(config.Load().JWTSecret, resp.Token)
	require.NoError(t, err)
	assert.Equal(t, "agent", claims.Credentials["protocol"])
	assert.Equal(t, testAccountPublicURL, claims.Credentials["panel_url"])
	assert.NotEmpty(t, claims.Credentials["api_token"])
}

// docs/app-contracts.md defines db-manager credentials with a "driver" field,
// and the db-manager web server builds its direct adapter from it. Stored
// db-manager connections keep the driver name in the protocol column, so the
// launch must hand it over as "driver".
func TestGetAppSessionSendsStoredDBConnectionAsDriver(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", testAccountPublicURL)

	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	secret := config.Load().JWTSecret
	conns := repo.NewAppConnectionRepo(db)
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM app_connections WHERE account_id = $1", accountID) })

	for _, driver := range []string{"mysql", "postgresql"} {
		t.Run(driver, func(t *testing.T) {
			require.NoError(t, conns.Upsert(t.Context(), &models.AppConnection{
				AccountID:   accountID,
				App:         "db-manager",
				Protocol:    driver,
				Host:        "db.example.test",
				Port:        5432,
				Username:    "tenant",
				ExtraConfig: json.RawMessage(`{}`),
			}))

			req := httptest.NewRequest(http.MethodGet, "/apps/db-manager/session", nil)
			req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			var resp struct {
				Token string `json:"token"`
			}
			decodeData(t, rec.Body.Bytes(), &resp)
			claims, err := appsdk.ValidateBootstrapToken(secret, resp.Token)
			require.NoError(t, err)
			creds := claims.Credentials
			assert.Equal(t, driver, creds["driver"])
			assert.Equal(t, "db.example.test", creds["host"])
			assert.InDelta(t, 5432, creds["port"], 0)
			assert.Equal(t, "tenant", creds["username"])
			assert.NotContains(t, creds, "protocol", "db-manager reads driver; protocol is reserved for the agent session")
		})
	}
}

// An app its reseller or owner switched off cannot be launched, and an app
// that was never switched still can.
func TestGetAppSessionRefusesDisabledApp(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	t.Setenv("PHPANEL_ACCOUNT_PUBLIC_URL", testAccountPublicURL)
	router, db, userID, accountID := setupAccountRouter(t)
	t.Cleanup(func() { _ = db.Close() })
	registry := repo.NewAppRegistryRepo(db)
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM app_registry WHERE account_id = $1", accountID) })

	for _, app := range []string{"file-manager", "dns-manager"} {
		launch := func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/apps/"+app+"/session", nil)
			req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			return rec
		}
		require.NoError(t, registry.SetEnabled(t.Context(), accountID, app, false))
		rec := launch()
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "app_disabled")
		require.NotContains(t, rec.Body.String(), `"token"`)

		require.NoError(t, registry.SetEnabled(t.Context(), accountID, app, true))
		require.Equal(t, http.StatusOK, launch().Code)
	}
}
