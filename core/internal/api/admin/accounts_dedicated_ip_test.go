package admin_test

import (
	"context"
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

// Moving an account to a dedicated-IP plan, or to another node while on
// one, needs a free address on its node.
func TestAccountUpdateNeedsAFreeDedicatedIP(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	_, db, ownerID := setupTestRouter(t)
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	f := seedMigrationFixture(t, db, repo.NewBackupConfigRepo(db, keyring))
	plan := &models.Plan{Name: "Dedicated " + uuid.NewString()[:8], DedicatedIP: true}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	t.Cleanup(func() {
		_, _ = db.Exec(`UPDATE accounts SET plan_id=NULL WHERE id=$1`, f.accountID)
		_, _ = db.Exec(`UPDATE users SET plan_id=NULL WHERE id=$1`, f.userID)
		_, _ = db.Exec(`DELETE FROM plans WHERE id=$1`, plan.ID)
	})

	r := chi.NewRouter()
	r.Use(mw.Authenticator([]string{"test-secret"}, repo.NewUserRepo(db), nil))
	r.Use(mw.RequireRole(models.RoleOwner))
	cfg := &config.Config{EncryptionKey: migrateTestEncryptionKey, HeartbeatStaleAfter: 30 * time.Second}
	admin.NewHandler(db, cfg, service.NewAuditLogger(db), service.NewEventDispatcher(), nil, nil).Routes(r)
	update := func(body map[string]string) (int, string) {
		t.Helper()
		rec := doRequest(t, r, ownerToken(t, ownerID), http.MethodPut, "/accounts/"+f.accountID.String(), body)
		var answer struct {
			Error string `json:"error"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &answer), rec.Body.String())
		return rec.Code, answer.Error
	}
	held := func() []string {
		list, err := repo.NewNodeIPRepo(db).ForAccount(t.Context(), f.accountID, false)
		require.NoError(t, err)
		out := []string{}
		for _, a := range list {
			out = append(out, a.Address)
		}
		return out
	}

	status, code := update(map[string]string{"plan_id": plan.ID.String()})
	require.Equal(t, http.StatusUnprocessableEntity, status)
	require.Equal(t, "no_dedicated_ip_available", code)

	ips := repo.NewNodeIPRepo(db)
	for _, n := range []struct {
		node uuid.UUID
		addr string
	}{{f.sourceNodeID, "203.0.113.161"}, {f.destNodeID, "203.0.113.162"}} {
		_, err := ips.Add(t.Context(), n.node, n.addr, "")
		require.NoError(t, err)
	}
	status, code = update(map[string]string{"plan_id": plan.ID.String()})
	require.Equal(t, http.StatusOK, status, code)
	require.Equal(t, []string{"203.0.113.161"}, held())

	status, code = update(map[string]string{"node_id": f.destNodeID.String()})
	require.Equal(t, http.StatusOK, status, code)
	require.Equal(t, []string{"203.0.113.162"}, held(), "the address follows the account to its node")

	shown := func(path string) []string {
		t.Helper()
		rec := doRequest(t, r, ownerToken(t, ownerID), http.MethodGet, path, nil)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var answer struct {
			Data json.RawMessage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &answer))
		var one struct {
			ID           uuid.UUID `json:"id"`
			DedicatedIPs []string  `json:"dedicated_ips"`
		}
		var many []struct {
			ID           uuid.UUID `json:"id"`
			DedicatedIPs []string  `json:"dedicated_ips"`
		}
		if json.Unmarshal(answer.Data, &many) == nil {
			for _, a := range many {
				if a.ID == f.accountID {
					return a.DedicatedIPs
				}
			}
			t.Fatalf("account missing from %s", path)
		}
		require.NoError(t, json.Unmarshal(answer.Data, &one))
		return one.DedicatedIPs
	}
	require.Equal(t, []string{"203.0.113.162"}, shown("/accounts/"+f.accountID.String()))
	require.Equal(t, []string{"203.0.113.162"}, shown("/accounts?per_page=100"))
}

func TestDedicatedPlanEditReconcilesAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID, events := setupTestRouterWithEvents(t)
	keyring, err := crypto.NewKeyring(migrateTestEncryptionKey, "")
	require.NoError(t, err)
	f := seedMigrationFixture(t, db, repo.NewBackupConfigRepo(db, keyring))
	plan := &models.Plan{Name: "Pool " + uuid.NewString()[:8]}
	plans := repo.NewPlanRepo(db)
	require.NoError(t, plans.Create(t.Context(), plan))
	t.Cleanup(func() {
		_, _ = db.Exec("UPDATE accounts SET plan_id=NULL WHERE id=$1", f.accountID)
		_, _ = db.Exec("DELETE FROM plans WHERE id=$1", plan.ID)
	})
	_, err = db.Exec("UPDATE accounts SET plan_id=$2 WHERE id=$1", f.accountID, plan.ID)
	require.NoError(t, err)
	var changes []service.EventType
	for _, kind := range []service.EventType{service.EventAccountUpdated, service.EventAccountAddressChanged} {
		events.On(kind, func(_ context.Context, e service.Event) {
			if e.AccountID == f.accountID {
				changes = append(changes, e.Type)
			}
		})
	}
	edit := func(enabled bool, status int) {
		t.Helper()
		rec := doRequest(t, r, ownerToken(t, ownerID), http.MethodPut, "/plans/"+plan.ID.String(), map[string]any{"name": plan.Name, "dedicated_ip": enabled})
		require.Equal(t, status, rec.Code, rec.Body.String())
	}
	edit(true, http.StatusUnprocessableEntity)
	saved, err := plans.FindByID(t.Context(), plan.ID)
	require.NoError(t, err)
	require.False(t, saved.DedicatedIP)
	require.Empty(t, changes)
	ips := repo.NewNodeIPRepo(db)
	_, err = ips.Add(t.Context(), f.sourceNodeID, "203.0.113.163", "")
	require.NoError(t, err)
	edit(true, http.StatusOK)
	held, err := ips.ForAccount(t.Context(), f.accountID, false)
	require.NoError(t, err)
	require.Len(t, held, 1)
	edit(false, http.StatusOK)
	held, err = ips.ForAccount(t.Context(), f.accountID, false)
	require.NoError(t, err)
	require.Empty(t, held)
	require.Equal(t, []service.EventType{service.EventAccountUpdated, service.EventAccountAddressChanged, service.EventAccountUpdated, service.EventAccountAddressChanged}, changes)
}
