package admin_test

import (
	"database/sql"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func seedDNSOnlyNode(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	n := &models.Node{
		Name: "ns-" + uuid.NewString()[:8], Hostname: "ns.admin.test", IPAddress: "192.0.2.53",
		Mode: models.NodeModeAllInOne, Status: models.NodeStatusActive, NodeType: models.NodeTypeDNSOnly,
	}
	require.NoError(t, repo.NewNodeRepo(db).Create(t.Context(), n))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM nodes WHERE id = $1`, n.ID) })
	return n.ID
}

// Every admin path that assigns accounts to a node, or hands a node to a
// reseller, refuses a DNS-only node with a 409 before writing.
func TestAdminRefusesDNSOnlyNodeAssignments(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)
	dnsNode := seedDNSOnlyNode(t, db)

	refused := func(t *testing.T, method, path, body string) {
		t.Helper()
		rec := nodeTypeRequest(t, router, token, method, path, body)
		require.Equalf(t, http.StatusConflict, rec.Code, "%s %s: %s", method, path, rec.Body.String())
		assert.Contains(t, nodeTypeErrorCode(t, rec), "node is DNS-only")
	}

	t.Run("create account", func(t *testing.T) {
		username := "dns-" + uuid.NewString()[:8]
		refused(t, "POST", "/accounts", `{"username":"`+username+`","email":"`+username+`@example.test",
			"password":"testpass123","node_id":"`+dnsNode.String()+`"}`)
		var users int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = $1`, username).Scan(&users))
		assert.Zero(t, users)
	})

	t.Run("rebind account", func(t *testing.T) {
		userID, accountID := uuid.New(), uuid.New()
		_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
			VALUES ($1, $2, $3, 'x', 'account', 'active')`,
			userID, "dns-user-"+uuid.NewString()[:8], "dns-user-"+uuid.NewString()[:8]+"@example.test")
		require.NoError(t, err)
		_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain)
			VALUES ($1, $2, $3, 'active', $4)`, accountID, userID, ownerID, "dns-"+uuid.NewString()[:8]+".example.com")
		require.NoError(t, err)
		t.Cleanup(func() {
			_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, accountID)
			_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, userID)
		})

		refused(t, "PUT", "/accounts/"+accountID.String(), `{"node_id":"`+dnsNode.String()+`"}`)
		var nodeID uuid.NullUUID
		require.NoError(t, db.QueryRow(`SELECT node_id FROM accounts WHERE id = $1`, accountID).Scan(&nodeID))
		assert.False(t, nodeID.Valid)
	})

	plan := &models.Plan{Name: "dns-plan-" + uuid.NewString()[:8]}
	require.NoError(t, repo.NewPlanRepo(db).Create(t.Context(), plan))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM plans WHERE id = $1`, plan.ID) })

	t.Run("create reseller", func(t *testing.T) {
		username := "dns-res-" + uuid.NewString()[:8]
		refused(t, "POST", "/resellers", `{"username":"`+username+`","email":"`+username+`@example.test",
			"password":"testpass123","plan_id":"`+plan.ID.String()+`","allowed_node_ids":["`+dnsNode.String()+`"]}`)
		var users int
		require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM users WHERE username = $1`, username).Scan(&users))
		assert.Zero(t, users)
	})

	t.Run("update reseller", func(t *testing.T) {
		resellerID := uuid.New()
		_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
			VALUES ($1, $2, $3, 'x', 'reseller', 'active')`,
			resellerID, "dns-res-"+uuid.NewString()[:8], "dns-res-"+uuid.NewString()[:8]+"@example.test")
		require.NoError(t, err)
		t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, resellerID) })

		refused(t, "PUT", "/resellers/"+resellerID.String(), `{"allowed_node_ids":["`+dnsNode.String()+`"]}`)
		var allowed pq.StringArray
		require.NoError(t, db.QueryRow(`SELECT allowed_node_ids FROM users WHERE id = $1`, resellerID).Scan(&allowed))
		assert.Empty(t, allowed)
	})
}
