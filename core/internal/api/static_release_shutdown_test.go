package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// The panel's shutdown reaches the work on static sites that outlives its
// requests.
func TestRouterStopsStaticSiteWorkAtShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, sessions := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, sessions.Close()); require.NoError(t, db.Close()) })
	cfg, hooks := config.Load(), NewShutdownHooks()
	router := NewRouter(Deps{DB: db, Redis: sessions, Config: cfg, OnShutdown: hooks})
	reseller, _ := seedUser(t, db, "reseller")
	userID, username := seedUser(t, db, "account")
	site := &models.Domain{
		AccountID: seedAccount(t, db, userID, reseller), Name: "stop-" + uuid.NewString()[:8] + ".test",
		Type: models.DomainTypeAddon, DocumentRoot: "site", Status: models.DomainStatusActive,
	}
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), site))
	token := loginSession(t, router, cfg, username, "testpass123").access
	path := "/api/account/domains/" + site.ID.String() + "/static-site/releases/" + uuid.NewString() + "/activate"
	rec := serveJSON(t, router, http.MethodPost, path, token, nil)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	hooks.Run()
	rec = serveJSON(t, router, http.MethodPost, path, token, nil)
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}
