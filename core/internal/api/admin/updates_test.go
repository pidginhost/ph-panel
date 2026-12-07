package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

type updatesRoundTrip func(*http.Request) (*http.Response, error)

func (f updatesRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// updatesTestMirror serves one version per channel, named after the
// repository and the channel, and waits until both channels are cached.
func updatesTestMirror(t *testing.T, repoName string) *service.MirrorService {
	t.Helper()
	client := &http.Client{Transport: updatesRoundTrip(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusNotFound, ""
		for _, channel := range []string{"stable", "beta"} {
			if r.URL.Path == "/"+repoName+"/"+channel+"/versions.json" {
				status = http.StatusOK
				body = `{"channel":"` + channel + `","versions":[{"version":"` + repoName + `-` + channel + `"}]}`
			}
		}
		return &http.Response{
			StatusCode: status,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	})}
	mirror := service.NewMirrorService("http://mirror.test", repoName, nil).WithClient(client)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		mirror.Run(ctx, "stable", "beta")
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	require.Eventually(t, func() bool {
		_, stableErr := mirror.List("stable")
		_, betaErr := mirror.List("beta")
		return stableErr == nil && betaErr == nil
	}, 2*time.Second, 10*time.Millisecond)
	return mirror
}

func TestGetUpdatesListsTheRequestedChannel(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, _, _ := setupTestRouterWith(t, func(h *admin.Handler) {
		h.WithMirrors(updatesTestMirror(t, "apt"), updatesTestMirror(t, "rpm"))
	})
	token := ownerToken(t, ownerID)

	settings := repo.NewSystemSettingsRepo(db)
	previous, err := settings.Get(t.Context(), "agent.update.channel")
	require.NoError(t, err)
	require.NoError(t, settings.Set(t.Context(), "agent.update.channel", "stable"))
	t.Cleanup(func() {
		_ = settings.Set(context.Background(), "agent.update.channel", previous)
	})

	type updates struct {
		Channel       string `json:"channel"`
		ListedChannel string `json:"listed_channel"`
		Apt           []struct {
			Version string `json:"version"`
		} `json:"apt_available"`
		RPM []struct {
			Version string `json:"version"`
		} `json:"rpm_available"`
	}
	get := func(t *testing.T, query string) (int, updates, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/updates"+query, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		var envelope struct {
			Data  updates `json:"data"`
			Error string  `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope), rec.Body.String())
		return rec.Code, envelope.Data, envelope.Error
	}

	t.Run("no parameter lists the saved channel", func(t *testing.T) {
		code, got, _ := get(t, "")
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "stable", got.Channel)
		assert.Equal(t, "stable", got.ListedChannel)
		require.Len(t, got.Apt, 1)
		assert.Equal(t, "apt-stable", got.Apt[0].Version)
		require.Len(t, got.RPM, 1)
		assert.Equal(t, "rpm-stable", got.RPM[0].Version)
	})

	t.Run("channel parameter lists that channel and keeps the saved one", func(t *testing.T) {
		code, got, _ := get(t, "?channel=beta")
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "stable", got.Channel, "channel stays the saved setting")
		assert.Equal(t, "beta", got.ListedChannel)
		require.Len(t, got.Apt, 1)
		assert.Equal(t, "apt-beta", got.Apt[0].Version)
		require.Len(t, got.RPM, 1)
		assert.Equal(t, "rpm-beta", got.RPM[0].Version)
	})

	for _, query := range []string{"?channel=nightly", "?channel=", "?channel=Beta"} {
		t.Run("unknown channel is refused "+query, func(t *testing.T) {
			code, _, errCode := get(t, query)
			assert.Equal(t, http.StatusBadRequest, code)
			assert.Equal(t, "invalid_update_channel", errCode)
		})
	}
}
