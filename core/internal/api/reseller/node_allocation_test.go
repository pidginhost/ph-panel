package reseller_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedAllocNode inserts an eligible (active, fresh-heartbeat) node and returns
// its id, registering cleanup.
func seedAllocNode(t *testing.T, db *sql.DB, ip string) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name:        "alloc-node-" + uuid.New().String()[:8],
		Hostname:    "alloc-host-" + uuid.New().String()[:8],
		IPAddress:   ip,
		Mode:        models.NodeModeAllInOne,
		Status:      models.NodeStatusActive,
		MaxAccounts: 1000,
		AgentURL:    "https://127.0.0.1:0",
		AgentToken:  "test",
	}
	if err := repo.NewNodeRepo(db).Create(t.Context(), n); err != nil {
		t.Fatalf("seed node: %v", err)
	}
	if err := repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{NodeID: n.ID}); err != nil {
		t.Fatalf("seed node_health: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM node_health WHERE node_id = $1", n.ID)
		_, _ = db.Exec("DELETE FROM nodes WHERE id = $1", n.ID)
	})
	return n.ID
}

// TestResellerCreateAccountNodeAllocation verifies that a reseller's
// allowed_node_ids allocation is enforced on account creation: a pinned node
// outside the allocation is rejected, a pinned node inside it is honoured, and
// auto-placement (no node_id) stays within the allocation. Before the fix,
// req.NodeID was passed through unchecked and auto-placement ignored the
// allocation, letting a reseller place tenants on any node in the fleet.
func TestResellerCreateAccountNodeAllocation(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, _ := setupRouter(t)
	defer db.Close() //nolint:errcheck

	reseller := seedReseller(t, db)
	allowed := seedAllocNode(t, db, "10.0.0.60")
	other := seedAllocNode(t, db, "10.0.0.61")

	// Restrict the reseller to `allowed` only. allowed_node_ids is a text[]
	// column; a Postgres array literal string is the simplest way to set it.
	if _, err := db.Exec("UPDATE users SET allowed_node_ids = $1 WHERE id = $2",
		"{"+allowed.String()+"}", reseller); err != nil {
		t.Fatalf("set allocation: %v", err)
	}
	tok := makeToken(t, reseller, "reseller")
	planID := seedResellerPlan(t, db, reseller)

	mkBody := func(nodeID *uuid.UUID) []byte {
		m := map[string]interface{}{
			"username":    "acc-" + uuid.NewString()[:8],
			"email":       "acc-" + uuid.NewString()[:8] + "@test.local",
			"password":    "testpass123",
			"plan_id":     planID.String(),
			"main_domain": uuid.NewString()[:8] + ".example.com",
		}
		if nodeID != nil {
			m["node_id"] = nodeID.String()
		}
		b, _ := json.Marshal(m)
		return b
	}
	create := func(t *testing.T, nodeID *uuid.UUID) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "/accounts", bytes.NewBuffer(mkBody(nodeID)))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	// decodeAndCleanup returns the placed node id and schedules row cleanup.
	decodeAndCleanup := func(t *testing.T, rec *httptest.ResponseRecorder) string {
		t.Helper()
		var resp struct {
			Data struct {
				Account struct {
					ID     string `json:"id"`
					NodeID string `json:"node_id"`
				} `json:"account"`
				User struct {
					ID string `json:"id"`
				} `json:"user"`
			} `json:"data"`
		}
		json.NewDecoder(rec.Body).Decode(&resp) //nolint:errcheck
		t.Cleanup(func() {
			if resp.Data.Account.ID != "" {
				// The account's auto-created main domain FK-blocks the account
				// delete; remove domains first.
				_, _ = db.Exec("DELETE FROM domains WHERE account_id = $1", resp.Data.Account.ID)
				_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", resp.Data.Account.ID)
			}
			if resp.Data.User.ID != "" {
				_, _ = db.Exec("DELETE FROM users WHERE id = $1", resp.Data.User.ID)
			}
		})
		return resp.Data.Account.NodeID
	}

	t.Run("pinning a node outside the allocation is rejected", func(t *testing.T) {
		rec := create(t, &other)
		if rec.Code != 403 {
			t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(rec.Body.Bytes()); code != "node_not_allowed" {
			t.Fatalf("expected node_not_allowed, got %q", code)
		}
	})

	t.Run("pinning a node inside the allocation is honoured", func(t *testing.T) {
		rec := create(t, &allowed)
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		if got := decodeAndCleanup(t, rec); got != allowed.String() {
			t.Fatalf("account placed on %q, want allowed node %s", got, allowed)
		}
	})

	t.Run("auto-placement stays within the allocation", func(t *testing.T) {
		rec := create(t, nil)
		if rec.Code != 201 {
			t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
		}
		// Only `allowed` is in the allocation; the setup node and `other` are
		// excluded, so the picker must land on `allowed`.
		if got := decodeAndCleanup(t, rec); got != allowed.String() {
			t.Fatalf("auto-placed on %q, want allowed node %s", got, allowed)
		}
	})
}
