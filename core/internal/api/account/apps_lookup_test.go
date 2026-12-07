package account

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestGetAppSessionRejectsConnectionLookupError(t *testing.T) {
	db, err := sql.Open("postgres", "")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	h := &Handler{
		config: &config.Config{
			AccountPublicURL: "https://panel.example.test",
			JWTSecret:        "test-secret",
		},
		appConns: repo.NewAppConnectionRepo(db),
		prefs:    repo.NewPreferenceRepo(db),
	}
	router := chi.NewRouter()
	router.Get("/apps/{app}/session", h.GetAppSession)
	for _, app := range []string{"file-manager", "db-manager", "webmail"} {
		t.Run(app, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/apps/"+app+"/session", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "connection_lookup_failed")
			require.NotContains(t, rec.Body.String(), `"token"`)
		})
	}
}
