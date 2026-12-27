package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// The gate that refuses changes while the node is offline lets the choice of
// earlier versions through: it is stored and waits for the node.
func TestStaticRevisionsWhileTheNodeIsOffline(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, sessions := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, sessions.Close()); require.NoError(t, db.Close()) })
	cfg := config.Load()
	router := NewRouter(Deps{DB: db, Redis: sessions, Config: cfg})
	reseller, _ := seedUser(t, db, "reseller")
	userID, username := seedUser(t, db, "account")
	account := seedAccount(t, db, userID, reseller)
	name := "rev-" + uuid.NewString()[:8]
	node := &models.Node{
		Name: name, Hostname: name + ".test", IPAddress: "192.0.2.10", Mode: models.NodeModeAllInOne,
		Status: models.NodeStatusActive, AgentURL: "https://127.0.0.1:0",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), node))
	t.Cleanup(func() {
		for _, query := range []string{"UPDATE accounts SET node_id=NULL WHERE node_id=$1", "DELETE FROM nodes WHERE id=$1"} {
			_, err := db.Exec(query, node.ID)
			require.NoError(t, err)
		}
	})
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: node.ID, ReceivedAt: time.Now().Add(-time.Hour), Capabilities: []string{models.StaticRevisionsCapability},
	}))
	_, err := db.ExecContext(t.Context(), "UPDATE accounts SET node_id=$2 WHERE id=$1", account, node.ID)
	require.NoError(t, err)
	token := loginSession(t, router, cfg, username, "testpass123").access

	rec := serveJSON(t, router, http.MethodPut, "/api/account/static-revisions", token, strings.NewReader(`{"enabled":true}`))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"data":{"available":true,"enabled":true,"keep":5,"pending":true,"versions":null,"bytes":null}}`, rec.Body.String())
	rec = serveJSON(t, router, http.MethodPost, "/api/account/onboarding/skip", token, nil)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, "other changes wait for the node")
}
