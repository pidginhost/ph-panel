package admin_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/api/admin"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// An account whose static site is live goes only to a node that serves
// static sites, by a move or by naming the node on the account.
func TestAccountWithALiveStaticSiteNeedsANodeThatServesIt(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, ownerID := setupTestRouter(t)
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	configs := repo.NewBackupConfigRepo(db, keyring)
	f := seedMigrationFixture(t, db, configs)
	release, previous := uuid.New(), "public_html/site"
	site := &models.Domain{
		AccountID: f.accountID, Name: "live-" + uuid.NewString()[:8] + ".static.test", Type: models.DomainTypeAddon,
		Status: models.DomainStatusActive,
	}
	site.DocumentRoot = models.StaticDocumentRoot(site.Name)
	require.NoError(t, repo.NewDomainRepo(db).Create(t.Context(), site))
	require.NoError(t, repo.NewStaticSiteRepo(db).Upsert(t.Context(), &models.StaticSite{
		DomainID: site.ID, SPAMode: models.StaticSPAModeAuto, PreviousDocumentRoot: &previous, ActiveRelease: &release, Confirmed: true,
	}))

	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, repo.NewUserRepo(db), nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	cfg := &config.Config{EncryptionKey: migrateTestEncryptionKey, HeartbeatStaleAfter: 30 * time.Second}
	// Jobs that shut down: an accepted move ends before it starts.
	jobs := service.NewBackgroundJobs(nil)
	require.NoError(t, jobs.Shutdown(t.Context()))
	admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil).
		WithBackups(configs, repo.NewBackupRepo(db), service.NewBackupService(db, nil, nil, configs), nil).
		WithJobs(jobs).
		Routes(r)

	send := func(t *testing.T, method, path string, body any) (int, string) {
		t.Helper()
		rec := doRequest(t, r, ownerToken(t, ownerID), method, path, body)
		var answer struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &answer), rec.Body.String())
		return rec.Code, answer.Error
	}
	move := func(t *testing.T) (int, string) {
		return send(t, http.MethodPost, "/accounts/"+f.accountID.String()+"/migrate", map[string]string{"to_node_id": f.destNodeID.String()})
	}
	name := func(t *testing.T) (int, string) {
		return send(t, http.MethodPut, "/accounts/"+f.accountID.String(), map[string]string{"node_id": f.destNodeID.String()})
	}
	node := func(t *testing.T) uuid.UUID {
		t.Helper()
		account, err := repo.NewAccountRepo(db).FindByID(t.Context(), f.accountID)
		require.NoError(t, err)
		return *account.NodeID
	}

	for what, ask := range map[string]func(*testing.T) (int, string){"move": move, "update": name} {
		t.Run(what+" refused", func(t *testing.T) {
			status, code := ask(t)
			require.Equal(t, http.StatusConflict, status)
			require.Equal(t, "node_unsupported", code)
			var rows int
			require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM account_migrations WHERE account_id=$1`, f.accountID).Scan(&rows))
			require.Zero(t, rows)
			require.Equal(t, f.sourceNodeID, node(t))
		})
	}

	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{
		NodeID: f.destNodeID, ReceivedAt: time.Now().UTC(), Capabilities: []string{models.StaticSitesCapability},
	}))
	t.Run("move accepted", func(t *testing.T) {
		status, code := move(t)
		require.Equal(t, http.StatusServiceUnavailable, status)
		require.Equal(t, "panel_shutting_down", code)
	})
	t.Run("update accepted", func(t *testing.T) {
		status, code := name(t)
		require.Equal(t, http.StatusOK, status, code)
		require.Equal(t, f.destNodeID, node(t))
	})
}
