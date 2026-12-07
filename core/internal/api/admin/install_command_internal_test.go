package admin

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/ca/catest"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Keep the refusal gate covered in -short CI runs. A closed pool proves that
// the response precedes both the node lookup and any token mutation.
func TestIssueInstallCommand_RefusesBeforeDatabaseAccess(t *testing.T) {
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
			h := NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), caMgr, nil)
			r := chi.NewRouter()
			r.Post("/nodes/{id}/install-command", h.IssueInstallCommand)
			req := httptest.NewRequest(http.MethodPost, "/nodes/"+uuid.NewString()+"/install-command", nil)
			req.Host = "attacker.example"
			req.Header.Set("X-Forwarded-Host", "attacker.example")
			req.Header.Set("X-Forwarded-Proto", "https")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
			require.JSONEq(t, `{"error":"public_url_not_configured"}`, w.Body.String())
		})
	}
}
