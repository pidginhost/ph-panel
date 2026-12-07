package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func mustTestKeyring(t *testing.T, hexKey string) *crypto.Keyring {
	t.Helper()
	kr, err := crypto.NewKeyring(hexKey, "")
	require.NoError(t, err)
	return kr
}

func TestAlerts_ListAndSilence(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, cleanup := seedFleetNode(t, db, nil)
	defer cleanup()

	// Seed two alerts: one firing warn, one firing error.
	alertRepo := repo.NewAlertRepo(db)
	now := time.Now().UTC().Truncate(time.Microsecond)
	idA, _, err := alertRepo.UpsertFiring(t.Context(), &models.Alert{
		Rule: "demo_rule", ScopeKey: "scope-a",
		NodeID: &nodeID, Severity: models.AlertSeverityWarn, Message: "warn fire",
	}, now)
	require.NoError(t, err)
	defer func() { _, _ = db.Exec("DELETE FROM alerts WHERE id = $1", idA) }()

	idB, _, err := alertRepo.UpsertFiring(t.Context(), &models.Alert{
		Rule: "demo_rule", ScopeKey: "scope-b",
		NodeID: &nodeID, Severity: models.AlertSeverityError, Message: "error fire",
	}, now)
	require.NoError(t, err)
	defer func() { _, _ = db.Exec("DELETE FROM alerts WHERE id = $1", idB) }()

	t.Run("list returns both", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/fleet/alerts?rule=demo_rule&state=firing", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 200, rec.Code, "body: %s", rec.Body.String())

		var resp struct {
			Data struct {
				Alerts []map[string]any `json:"alerts"`
				Total  int              `json:"total"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
		assert.Equal(t, 2, resp.Data.Total)
		assert.Len(t, resp.Data.Alerts, 2)
	})

	t.Run("severity filter narrows", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/fleet/alerts?rule=demo_rule&severity=error", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 200, rec.Code)

		var resp struct {
			Data struct {
				Total int `json:"total"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
		assert.Equal(t, 1, resp.Data.Total)
	})

	t.Run("silence requires reason", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/fleet/alerts/"+idA.String()+"/silence", bytes.NewBufferString(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, 400, rec.Code)
	})

	t.Run("silence resolves the row", func(t *testing.T) {
		body := `{"reason":"too noisy in dev"}`
		req := httptest.NewRequest("POST", "/fleet/alerts/"+idA.String()+"/silence", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 204, rec.Code, "body: %s", rec.Body.String())

		got, err := alertRepo.FindByID(t.Context(), idA)
		require.NoError(t, err)
		require.NotNil(t, got.ResolvedAt)
		require.NotNil(t, got.SilencedReason)
		assert.Equal(t, "too noisy in dev", *got.SilencedReason)
	})

	t.Run("silence already-silenced row returns 404", func(t *testing.T) {
		body := `{"reason":"again"}`
		req := httptest.NewRequest("POST", "/fleet/alerts/"+idA.String()+"/silence", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		assert.Equal(t, 404, rec.Code)
	})
}

func TestAlertChannels_CRUD(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	var channelID string

	t.Run("create webhook channel", func(t *testing.T) {
		body := `{"name":"slack-ops","kind":"webhook","enabled":true,"min_severity":"warn",
		         "config":{"url":"https://hooks.example.com/T/B/X","secret":"s3cret"}}`
		req := httptest.NewRequest("POST", "/fleet/alert-channels", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 201, rec.Code, "body: %s", rec.Body.String())

		var resp struct {
			Data struct {
				ID        string `json:"id"`
				Name      string `json:"name"`
				URL       string `json:"url"`
				SecretSet bool   `json:"secret_set"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
		assert.Equal(t, "slack-ops", resp.Data.Name)
		assert.Equal(t, "https://hooks.example.com/T/B/X", resp.Data.URL)
		assert.True(t, resp.Data.SecretSet, "secret_set must be true when secret was supplied")
		channelID = resp.Data.ID
	})

	defer func() {
		if channelID != "" {
			id, _ := uuid.Parse(channelID)
			_, _ = db.Exec("DELETE FROM alert_channels WHERE id = $1", id)
		}
	}()

	t.Run("list redacts secret", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/fleet/alert-channels", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 200, rec.Code)
		body := rec.Body.String()
		assert.NotContains(t, body, "s3cret", "list must NOT echo the secret value")
	})

	t.Run("update without secret keeps it", func(t *testing.T) {
		body := `{"name":"slack-ops-renamed","enabled":false,"min_severity":"error",
		         "config":{"url":"https://hooks.example.com/T/B/X"}}`
		req := httptest.NewRequest("PATCH", "/fleet/alert-channels/"+channelID, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 204, rec.Code, "body: %s", rec.Body.String())

		// Re-fetch and confirm secret survived.
		id, _ := uuid.Parse(channelID)
		channelRepo := repo.NewAlertChannelRepo(db,
			mustTestKeyring(t, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"))
		got, err := channelRepo.FindByID(t.Context(), id)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "slack-ops-renamed", got.Name)
		assert.False(t, got.Enabled)

		// Secret must still be there — confirm via raw config JSON.
		var cfg struct {
			Secret string `json:"secret"`
		}
		require.NoError(t, json.Unmarshal(got.Config, &cfg))
		assert.Equal(t, "s3cret", cfg.Secret, "PATCH without secret must preserve it")
	})

	t.Run("slack format is stored and returned", func(t *testing.T) {
		body := `{"name":"slack-ops","enabled":true,"min_severity":"warn",
		         "config":{"url":"https://hooks.example.com/T/B/X","format":"slack"}}`
		req := httptest.NewRequest("PATCH", "/fleet/alert-channels/"+channelID, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 204, rec.Code, "body: %s", rec.Body.String())

		req = httptest.NewRequest("GET", "/fleet/alert-channels", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec = httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 200, rec.Code)
		var resp struct {
			Data []struct {
				ID        string `json:"id"`
				Format    string `json:"format"`
				SecretSet bool   `json:"secret_set"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
		var found bool
		for _, c := range resp.Data {
			if c.ID == channelID {
				found = true
				assert.Equal(t, "slack", c.Format)
				assert.True(t, c.SecretSet, "a format change without a secret keeps the secret")
			}
		}
		assert.True(t, found)
	})

	for _, tt := range []struct {
		name   string
		config string
		format string
	}{
		{"omitted format preserves Slack", `{"url":"https://hooks.example.com/new"}`, "slack"},
		{"secret rotation preserves Slack", `{"url":"https://hooks.example.com/new","secret":"rotated"}`, "slack"},
		{"explicit empty format selects JSON", `{"url":"https://hooks.example.com/new","format":""}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"name":"slack-ops","enabled":true,"min_severity":"warn","config":` + tt.config + `}`
			req := httptest.NewRequest("PATCH", "/fleet/alert-channels/"+channelID, bytes.NewBufferString(body))
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())

			channelRepo := repo.NewAlertChannelRepo(db,
				mustTestKeyring(t, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"))
			got, err := channelRepo.FindByID(t.Context(), uuid.MustParse(channelID))
			require.NoError(t, err)
			require.NotNil(t, got)
			var cfg struct {
				URL    string `json:"url"`
				Format string `json:"format"`
			}
			require.NoError(t, json.Unmarshal(got.Config, &cfg))
			assert.Equal(t, "https://hooks.example.com/new", cfg.URL)
			assert.Equal(t, tt.format, cfg.Format)
		})
	}

	t.Run("delete removes the row", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/fleet/alert-channels/"+channelID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, 204, rec.Code)
		channelID = ""
	})
}

func TestAlertChannelUpdateRejectsUnreadableStoredConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	channels := repo.NewAlertChannelRepo(db,
		mustTestKeyring(t, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"))
	channel := &models.AlertChannel{
		Name: "unreadable-" + uuid.NewString(), Kind: models.AlertChannelKindWebhook,
		Config: json.RawMessage(`{"url":"https://hooks.example.com/old","secret":123,"format":"slack"}`),
	}
	require.NoError(t, channels.Create(t.Context(), channel))
	defer channels.Delete(t.Context(), channel.ID) //nolint:errcheck

	body := `{"name":"changed","enabled":true,"config":{"url":"https://hooks.example.com/new"}}`
	req := httptest.NewRequest(http.MethodPatch, "/fleet/alert-channels/"+channel.ID.String(), bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer "+ownerToken(t, ownerID))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	assert.Equal(t, "channel_config_invalid", responseError(t, rec))
	stored, err := channels.FindByID(t.Context(), channel.ID)
	require.NoError(t, err)
	require.NotNil(t, stored)
	assert.Equal(t, channel.Name, stored.Name)
	assert.JSONEq(t, string(channel.Config), string(stored.Config))
}

// Operators point alert channels at receivers on their own network: an
// internal Alertmanager, ntfy, or chat server, sometimes on the panel host
// itself. Saving such a URL works, and "Send test alert" reaches it.
func TestAlertChannels_PrivateReceivers(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	var hits atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(receiver.Close)

	var created []uuid.UUID
	t.Cleanup(func() {
		for _, id := range created {
			db.Exec("DELETE FROM alert_channels WHERE id = $1", id) //nolint:errcheck
		}
	})
	createChannel := func(t *testing.T, target string) uuid.UUID {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"name": "ops-" + uuid.NewString()[:8], "kind": "webhook", "enabled": false, "min_severity": "warn",
			"config": map[string]string{"url": target},
		})
		require.NoError(t, err)
		req := httptest.NewRequest("POST", "/fleet/alert-channels", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusCreated, rec.Code, "body: %s", rec.Body.String())
		var resp struct {
			Data struct {
				ID  string `json:"id"`
				URL string `json:"url"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
		assert.Equal(t, target, resp.Data.URL)
		id, err := uuid.Parse(resp.Data.ID)
		require.NoError(t, err)
		created = append(created, id)
		return id
	}

	for _, target := range []string{
		"http://10.0.0.5:9093/api/v2/alerts",
		"http://alertmanager:9093/api/v2/alerts",
		"http://alert_manager:9093/api/v2/alerts",
		"http://ops.internal/hooks/alerts",
		"http://b\u00fccher.internal/hooks/alerts",
		"http://[fd00::5]:8080/ntfy",
		"http://alertmanager:1/hook",
		"http://[fd00::5]:65535/ntfy",
		"http://ops.internal:/hook",
	} {
		t.Run("create "+target, func(t *testing.T) { createChannel(t, target) })
	}

	var onHost uuid.UUID
	t.Run("create a receiver on the panel host", func(t *testing.T) {
		onHost = createChannel(t, receiver.URL+"/ntfy")
	})

	t.Run("update to a private receiver", func(t *testing.T) {
		require.NotEqual(t, uuid.Nil, onHost)
		body := `{"name":"ops-lan","enabled":false,"min_severity":"warn","config":{"url":"http://192.168.1.20:8065/hooks/x"}}`
		req := httptest.NewRequest("PATCH", "/fleet/alert-channels/"+created[0].String(), bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusNoContent, rec.Code, "body: %s", rec.Body.String())
	})

	t.Run("send test alert reaches the receiver", func(t *testing.T) {
		require.NotEqual(t, uuid.Nil, onHost)
		req := httptest.NewRequest("POST", "/fleet/alert-channels/"+onHost.String()+"/test", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		var resp struct {
			Data struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			} `json:"data"`
		}
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
		assert.Equal(t, "sent", resp.Data.Status, resp.Data.Error)
		assert.EqualValues(t, 1, hits.Load())
	})
}
