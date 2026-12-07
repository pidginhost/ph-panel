package admin

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/ca/catest"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// A closed pool proves that both HTTP refusal paths precede database access
// even in -short CI runs, where the integration tests do not run.
func TestProviderProvisioning_RefusesBeforeDatabaseAccess(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://unused/unused?sslmode=disable")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	caMgr := catest.NewFleet(t).Manager
	for _, publicURL := range []string{"", "/", "///"} {
		t.Run("publicURL="+publicURL, func(t *testing.T) {
			cfg := &config.Config{
				EncryptionKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				PublicURL:     publicURL,
			}
			audit := service.NewAuditLogger(db)
			t.Cleanup(audit.Flush)
			h := NewHandler(db, cfg, audit, service.NewEventDispatcher(), caMgr, provider.NewRegistry())
			t.Cleanup(h.Shutdown)
			r := chi.NewRouter()
			r.Post("/providers/{id}/nodes", h.CreateProviderNode)
			r.Post("/nodes/{id}/provision/retry", h.RetryProvision)
			for _, tc := range []struct {
				name string
				path string
				body string
			}{
				{"create", "/providers/" + uuid.NewString() + "/nodes", `{"name":"node-1","spec":{"provider_id":"` + uuid.NewString() + `","hostname":"node-1.example.test"}}`},
				{"retry", "/nodes/" + uuid.NewString() + "/provision/retry", ""},
			} {
				t.Run(tc.name, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
					req.Host = "attacker.example"
					req.Header.Set("X-Forwarded-Host", "attacker.example")
					req.Header.Set("X-Forwarded-Proto", "https")
					w := httptest.NewRecorder()
					r.ServeHTTP(w, req)
					require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
					require.JSONEq(t, `{"error":"public_url_not_configured"}`, w.Body.String())
				})
			}
		})
	}
}
