package admin_test

import (
	"bytes"
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
)

// Only a real node change is reported as one. Every other account edit
// (status, limits, runtime) must leave DNS alone.
func TestAdminUpdateAccountEmitsNodeChangeOnlyWhenNodeChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID, events := setupTestRouterWithEvents(t)
	token := ownerToken(t, ownerID)

	nodes := repo.NewNodeRepo(db)
	seedNode := func(ip string) uuid.UUID {
		n := &models.Node{
			Name:        "move-" + uuid.NewString()[:8],
			Hostname:    "node-" + uuid.NewString()[:8] + ".example.net",
			IPAddress:   ip,
			Mode:        models.NodeModeAllInOne,
			Status:      models.NodeStatusActive,
			MaxAccounts: 100,
			AgentURL:    "https://agent.example.net:9443",
			AgentToken:  "test",
		}
		require.NoError(t, nodes.Create(t.Context(), n))
		t.Cleanup(func() { _, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID) })
		return n.ID
	}
	oldNode := seedNode("203.0.113.10")
	newNode := seedNode("203.0.113.20")

	accountUserID := uuid.New()
	accountID := uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		accountUserID, "move-user-"+uuid.NewString()[:8], "move-user-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain, node_id)
		VALUES ($1, $2, $3, 'active', $4, $5)`,
		accountID, accountUserID, ownerID, "move-"+uuid.NewString()[:8]+".example.com", oldNode)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM audit_logs WHERE resource_type = 'account' AND resource_id = $1", accountID.String())
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", accountUserID)
	})

	var mu sync.Mutex
	var moves [][2]*uuid.UUID
	events.On(service.EventAccountNodeChanged, func(_ context.Context, e service.Event) {
		if e.AccountID != accountID {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		moves = append(moves, [2]*uuid.UUID{e.PreviousNodeID, e.NodeID})
	})
	put := func(body string) {
		t.Helper()
		req := httptest.NewRequest("PUT", "/accounts/"+accountID.String(), bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equalf(t, 200, rec.Code, "PUT %s: %s", body, rec.Body.String())
	}

	put(`{"display_name":"Renamed"}`)
	put(`{"node_id":"` + oldNode.String() + `"}`)
	mu.Lock()
	require.Empty(t, moves, "an update that keeps the node must not report a node change")
	mu.Unlock()

	put(`{"node_id":"` + newNode.String() + `"}`)
	mu.Lock()
	require.Len(t, moves, 1)
	require.NotNil(t, moves[0][0])
	require.NotNil(t, moves[0][1])
	require.Equal(t, oldNode, *moves[0][0])
	require.Equal(t, newNode, *moves[0][1])
	moves = nil
	mu.Unlock()

	_, err = db.Exec(`UPDATE accounts SET node_id=NULL WHERE id=$1`, accountID)
	require.NoError(t, err)
	tx, err := db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck
	var lockedID uuid.UUID
	require.NoError(t, tx.QueryRow(`SELECT id FROM accounts WHERE id=$1 FOR UPDATE`, accountID).Scan(&lockedID))
	var pid int
	require.NoError(t, tx.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, nodeID := range []uuid.UUID{oldNode, newNode} {
		go func() {
			req := httptest.NewRequest("PUT", "/accounts/"+accountID.String(), bytes.NewBufferString(`{"node_id":"`+nodeID.String()+`"}`)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			responses <- rec
		}()
	}
	require.Eventually(t, func() bool {
		var blocked int
		err := db.QueryRowContext(ctx, `WITH RECURSIVE waiters(pid) AS (
			SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
			UNION
			SELECT a.pid FROM pg_stat_activity a JOIN waiters w ON w.pid = ANY(pg_blocking_pids(a.pid))
		) SELECT count(*) FROM waiters`, pid).Scan(&blocked)
		return err == nil && blocked == 2
	}, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	for range 2 {
		rec := <-responses
		require.Equal(t, 200, rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, moves, 2)
	initialAssignments := 0
	for _, move := range moves {
		if move[0] == nil {
			initialAssignments++
		} else {
			require.NotEqual(t, *move[0], *move[1])
		}
	}
	require.Equal(t, 1, initialAssignments, "only the first concurrent update may report an unplaced predecessor")
}
