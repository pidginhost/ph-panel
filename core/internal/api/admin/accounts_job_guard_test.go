package admin_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// A running restore or migration owns the account. Owner edits must wait for
// it: an activation lets the source take writes the job then loses, and a
// terminate after the pointer moved deletes only one copy.
func TestAdminAccountChangesWaitForRunningJobs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, events := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)
	nodes := repo.NewNodeRepo(db)
	seedNode := func() uuid.UUID {
		n := &models.Node{
			Name: "guard-" + uuid.NewString()[:8], Hostname: "guard-" + uuid.NewString()[:8] + ".example.net",
			IPAddress: "203.0.113.30", Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive,
			MaxAccounts: 100, AgentURL: "https://agent.example.net:9443", AgentToken: "test",
		}
		require.NoError(t, nodes.Create(t.Context(), n))
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID) })
		return n.ID
	}
	sourceNode, destNode := seedNode(), seedNode()
	plan := &models.Plan{Name: "guard-" + uuid.NewString()[:8], MaxDomains: 3}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	t.Cleanup(func() { _, _ = db.Exec("DELETE FROM plans WHERE id = $1", plan.ID) })

	var mu sync.Mutex
	var emitted []service.EventType
	for _, kind := range []service.EventType{service.EventAccountUpdated, service.EventTenantStatusChanged,
		service.EventTenantDeleted, service.EventAccountNodeChanged} {
		events.On(kind, func(_ context.Context, e service.Event) {
			mu.Lock()
			defer mu.Unlock()
			emitted = append(emitted, e.Type)
		})
	}

	for _, job := range []string{"restore", "migration"} {
		t.Run(job, func(t *testing.T) {
			userID, accountID := uuid.New(), uuid.New()
			_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
				VALUES ($1, $2, $3, 'x', 'account', 'active')`,
				userID, "guard-"+uuid.NewString()[:8], "guard-"+uuid.NewString()[:8]+"@example.test")
			require.NoError(t, err)
			_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain, node_id)
				VALUES ($1, $2, $3, 'active', $4, $5)`,
				accountID, userID, ownerID, "guard-"+uuid.NewString()[:8]+".example.com", sourceNode)
			require.NoError(t, err)
			t.Cleanup(func() {
				_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
				_, _ = db.Exec("DELETE FROM users WHERE id = $1", userID)
			})
			if job == "restore" {
				_, err = db.Exec(`INSERT INTO backup_restores (tenant_id, snapshot_id, status, phase)
					VALUES ($1, 'snap-busy', 'running', 'restoring')`, accountID)
			} else {
				_, err = db.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id, status, phase)
					VALUES ($1, $2, $3, 'running', 'backing_up')`, accountID, sourceNode, destNode)
			}
			require.NoError(t, err)
			accounts, users := repo.NewAccountRepo(db), repo.NewUserRepo(db)
			beforeAccount, err := accounts.FindByID(t.Context(), accountID)
			require.NoError(t, err)
			beforeUser, err := users.FindByID(t.Context(), userID)
			require.NoError(t, err)

			path := "/accounts/" + accountID.String()
			for _, call := range []struct{ method, path, body string }{
				{"PUT", path, `{"display_name":"Renamed","status":"suspended","node_id":"` + destNode.String() + `","override_max_domains":5}`},
				{"PUT", path + "/plan", `{"plan_id":"` + plan.ID.String() + `"}`},
				{"POST", path + "/suspend", `{}`},
				{"POST", path + "/activate", `{}`},
				{"DELETE", path, ``},
			} {
				req := httptest.NewRequest(call.method, call.path, bytes.NewBufferString(call.body))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equalf(t, http.StatusConflict, rec.Code, "%s %s: %s", call.method, call.path, rec.Body.String())
				require.Containsf(t, rec.Body.String(), "account_busy", "%s %s", call.method, call.path)
			}

			afterAccount, err := accounts.FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.Equal(t, beforeAccount, afterAccount, "a refused change must not write the account")
			afterUser, err := users.FindByID(t.Context(), userID)
			require.NoError(t, err)
			require.Equal(t, beforeUser, afterUser, "a refused change must not write the login")
			mu.Lock()
			defer mu.Unlock()
			require.Empty(t, emitted, "a refused change must not reach agents or webhooks")
		})
	}
}
