package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Alert channel URLs may point at the operator's private network, but a URL
// that is not a usable http(s) target is still refused when it is saved. The
// check runs before any storage call, which is why this handler needs no
// database.
func TestAlertChannelRejectsAMalformedURL(t *testing.T) {
	h := admin.NewHandler(nil, &config.Config{}, nil, service.NewEventDispatcher(), nil, nil)
	r := chi.NewRouter()
	r.Post("/fleet/alert-channels", h.CreateAlertChannel)
	r.Patch("/fleet/alert-channels/{id}", h.UpdateAlertChannel)

	for _, tc := range []struct {
		url  string
		code string
	}{
		{"http://127.1/hook", "invalid_url"},
		{"http://10.1/hook", "invalid_url"},
		{"http://ops..internal/hook", "invalid_url"},
		{"http://[::gg]/hook", "invalid_url"},
		{"http://ops:receiver:9093/hook", "invalid_url"},
		{"http://bad!name/hook", "invalid_url"},
		{"http://-alertmanager/hook", "invalid_url"},
		{"http://alertmanager-/hook", "invalid_url"},
		{"http://" + strings.Repeat("a", 64) + "/hook", "invalid_url"},
		{"http://:9093/hook", "invalid_url"},
		{"http://hooks.example.com:65536/hook", "invalid_url"},
		{"http://hooks.example.com:999999999999999999999/hook", "invalid_url"},
		{"http://hooks.example.com:0/hook", "invalid_url"},
		{"http://[::1]:65536/hook", "invalid_url"},
		{"http://alertmanager:65536/hook", "invalid_url"},
		{"ftp://hooks.example.com/hook", "invalid_url"},
		{"hooks.example.com/hook", "invalid_url"},
	} {
		t.Run("create "+tc.url, func(t *testing.T) {
			body := map[string]any{
				"name": "ops", "kind": "webhook", "enabled": true, "min_severity": "warn",
				"config": map[string]string{"url": tc.url},
			}
			rec := send(t, r, http.MethodPost, "/fleet/alert-channels", body)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Equal(t, tc.code, responseError(t, rec))
		})
		t.Run("update "+tc.url, func(t *testing.T) {
			body := map[string]any{
				"name": "ops", "enabled": true, "min_severity": "warn",
				"config": map[string]string{"url": tc.url},
			}
			rec := send(t, r, http.MethodPatch, "/fleet/alert-channels/"+uuid.NewString(), body)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Equal(t, tc.code, responseError(t, rec))
		})
	}
}

// A channel posts either the generic JSON payload or a Slack message; any
// other format is refused when saved, before any storage call.
func TestAlertChannelRejectsAnUnknownFormat(t *testing.T) {
	h := admin.NewHandler(nil, &config.Config{}, nil, service.NewEventDispatcher(), nil, nil)
	r := chi.NewRouter()
	r.Post("/fleet/alert-channels", h.CreateAlertChannel)
	r.Patch("/fleet/alert-channels/{id}", h.UpdateAlertChannel)

	cfg := map[string]string{"url": "https://hooks.example.com/hook", "format": "teams"}
	rec := send(t, r, http.MethodPost, "/fleet/alert-channels", map[string]any{
		"name": "ops", "kind": "webhook", "enabled": true, "min_severity": "warn", "config": cfg,
	})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Equal(t, "invalid_format", responseError(t, rec))

	rec = send(t, r, http.MethodPatch, "/fleet/alert-channels/"+uuid.NewString(), map[string]any{
		"name": "ops", "enabled": true, "min_severity": "warn", "config": cfg,
	})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Equal(t, "invalid_format", responseError(t, rec))
}

func send(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(method, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func responseError(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp struct {
		Error string `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	return resp.Error
}
