package account_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

func seedJobGuardNode(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name: "guard-" + uuid.NewString()[:8], Hostname: "guard-host", IPAddress: "10.0.0.60",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, MaxAccounts: 1000,
		AgentURL: "https://127.0.0.1:0", AgentToken: "test",
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{NodeID: n.ID}))
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM node_health WHERE node_id = $1`, n.ID)
		_, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID)
	})
	return n.ID
}

func recordAccountEvents(events *service.EventDispatcher) func() []service.Event {
	var mu sync.Mutex
	var emitted []service.Event
	for _, kind := range []service.EventType{service.EventAccountUpdated, service.EventTenantStatusChanged} {
		events.On(kind, func(_ context.Context, e service.Event) {
			mu.Lock()
			defer mu.Unlock()
			emitted = append(emitted, e)
		})
	}
	return func() []service.Event {
		mu.Lock()
		defer mu.Unlock()
		return append([]service.Event(nil), emitted...)
	}
}

// Tenant and API token edits of the account row wait for a running restore
// or migration. Their agent update carries the account status, so an edit
// that went through could put a suspended source back online mid-job.
func TestAccountSettingsWaitForRunningJobs(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, job := range []string{"restore", "migration"} {
		t.Run(job, func(t *testing.T) {
			events := service.NewEventDispatcher()
			emitted := recordAccountEvents(events)
			router, db, userID, accountID := setupAccountRouterWithEvents(t, events)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			var err error
			if job == "restore" {
				_, err = db.Exec(`INSERT INTO backup_restores (tenant_id, snapshot_id, status, phase)
					VALUES ($1, 'snap-busy', 'running', 'restoring')`, accountID)
			} else {
				_, err = db.Exec(`INSERT INTO account_migrations (account_id, source_node_id, dest_node_id, status, phase)
					SELECT id, node_id, $2, 'running', 'backing_up' FROM accounts WHERE id = $1`,
					accountID, seedJobGuardNode(t, db))
			}
			require.NoError(t, err)
			t.Cleanup(func() {
				_, _ = db.Exec(`DELETE FROM backup_restores WHERE tenant_id = $1`, accountID)
				_, _ = db.Exec(`DELETE FROM account_migrations WHERE account_id = $1`, accountID)
			})
			before, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)

			token := accountToken(t, userID)
			for _, call := range []struct{ path, body string }{
				{"/runtime", `{"name":"php","version":"8.4"}`},
				{"/runtime/ini-overrides", `{"overrides":{"memory_limit":"256M"}}`},
				{"/mail/spam-policy", `{"spam_filter_mode":"strict"}`},
			} {
				req := httptest.NewRequest("PUT", call.path, strings.NewReader(call.body))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				require.Equalf(t, http.StatusConflict, rec.Code, "PUT %s: %s", call.path, rec.Body.String())
				require.Containsf(t, rec.Body.String(), "account_busy", "PUT %s", call.path)
			}
			after, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
			require.NoError(t, err)
			require.Equal(t, before, after, "a refused edit must not write the account")
			require.Empty(t, emitted(), "a refused edit must not reach agents or webhooks")
		})
	}
}

type hookedBody struct {
	io.Reader
	beforeRead func()
}

func (b *hookedBody) Read(p []byte) (int, error) {
	if b.beforeRead != nil {
		b.beforeRead()
		b.beforeRead = nil
	}
	return b.Reader.Read(p)
}

// A runtime change that started before a migration moved and suspended the
// account must not write the earlier node or status back.
func TestUpdateRuntimeKeepsConcurrentAccountChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	events := service.NewEventDispatcher()
	emitted := recordAccountEvents(events)
	router, db, userID, accountID := setupAccountRouterWithEvents(t, events)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	movedTo := seedJobGuardNode(t, db)

	body := &hookedBody{Reader: strings.NewReader(`{"name":"php","version":"8.4"}`), beforeRead: func() {
		_, err := db.Exec(`UPDATE accounts SET node_id = $2, status = 'suspended' WHERE id = $1`, accountID, movedTo)
		require.NoError(t, err)
	}}
	req := httptest.NewRequest("PUT", "/runtime", body)
	req.Header.Set("Authorization", "Bearer "+accountToken(t, userID))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	after, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	require.NotNil(t, after.NodeID)
	require.Equal(t, movedTo, *after.NodeID, "the runtime write must not restore the earlier node")
	require.Equal(t, models.StatusSuspended, after.Status, "the runtime write must not undo the suspension")
	require.Equal(t, "8.4", after.RuntimeVersion)
	got := emitted()
	require.Len(t, got, 1)
	require.Equal(t, service.EventAccountUpdated, got[0].Type)
	require.Equal(t, models.StatusSuspended, got[0].Account.Status, "the agent update must carry the committed status")
	require.Equal(t, &movedTo, got[0].Account.NodeID)
}
