package account

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
)

// Rejected origins must stop before credentials are loaded or tokens minted.
// Nil repositories make any attempt to proceed a failure, even under -short.
func TestGetAppSessionRejectsInvalidAccountOrigin(t *testing.T) {
	for _, tc := range []struct {
		origin string
		code   string
	}{
		{"", "account_url_not_configured"},
		{"panel.example.test", "account_url_invalid"},
		{"https://panel.example.test/#/account", "account_url_invalid"},
		{"https://panel.example.test?from=account", "account_url_invalid"},
		{"javascript:alert(1)", "account_url_invalid"},
	} {
		for _, app := range []string{"file-manager", "db-manager", "dns-manager", "webmail"} {
			t.Run(app+"/"+tc.origin, func(t *testing.T) {
				h := &Handler{config: &config.Config{AccountPublicURL: tc.origin}}
				router := chi.NewRouter()
				router.Get("/apps/{app}/session", h.GetAppSession)
				req := httptest.NewRequest(http.MethodGet, "/apps/"+app+"/session", nil)
				req.Host = "attacker.example"
				req.Header.Set("X-Forwarded-Host", "attacker.example")
				req.Header.Set("X-Forwarded-Proto", "https")
				rec := httptest.NewRecorder()

				require.NotPanics(t, func() { router.ServeHTTP(rec, req) })
				require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
				require.Contains(t, rec.Body.String(), tc.code)
				require.NotContains(t, rec.Body.String(), `"token"`)
			})
		}
	}
}
