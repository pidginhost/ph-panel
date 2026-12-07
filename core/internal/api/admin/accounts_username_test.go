package admin_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// TestCreateAccount_ReservedUsername_Integration drives the admin create
// route end to end against a node that accepts placements: a valid name is
// created, and a name the agent would refuse is a 422 that leaves no login
// behind.
func TestCreateAccount_ReservedUsername_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	r, db, ownerID := setupTestRouter(t)
	token := ownerToken(t, ownerID)

	nodeID, nodeCleanup := seedFleetNode(t, db, nil)
	t.Cleanup(nodeCleanup)
	require.NoError(t, repo.NewNodeHealthRepo(db).Upsert(t.Context(), &models.NodeHealth{NodeID: nodeID}))

	valid := "acct-" + uuid.NewString()[:8]
	rejected := []string{"root", "www-data", "postgres", "systemd-network", "Bad Name"}
	// Panel-only operators may use reserved tenant names. Existing rows must
	// survive both the rejected request and this test's fixture cleanup.
	existing := &models.User{
		Username: "systemd-" + uuid.NewString()[:8], Email: uuid.NewString() + "@example.test",
		PasswordHash: "unused", Role: models.RoleOwner, Status: models.StatusActive,
	}
	require.NoError(t, repo.NewUserRepo(db).Create(t.Context(), existing))
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM users WHERE id = $1`, existing.ID)
		assert.NoError(t, err)
	})
	rejected = append(rejected, existing.Username)
	before := make(map[string]int)
	for _, name := range rejected {
		var n int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM users WHERE username = $1`, name).Scan(&n))
		before[name] = n
	}
	t.Cleanup(func() {
		var id uuid.UUID
		err := db.QueryRow(`SELECT id FROM users WHERE username = $1`, existing.Username).Scan(&id)
		assert.NoError(t, err)
		assert.Equal(t, existing.ID, id, "existing operator must survive account fixture cleanup")
	})

	create := func(name string) (int, string) {
		w := doRequest(t, r, token, "POST", "/accounts", map[string]string{
			"username": name, "email": "reserved@example.test", "password": "testpass123",
			"node_id": nodeID.String(),
		})
		return w.Code, w.Body.String()
	}

	code, body := create(valid)
	require.Equal(t, http.StatusCreated, code, "control username %q: %s", valid, body)
	var created struct {
		Data struct {
			Account models.Account `json:"account"`
			User    models.User    `json:"user"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &created))
	require.NotEqual(t, uuid.Nil, created.Data.Account.ID)
	require.NotEqual(t, uuid.Nil, created.Data.User.ID)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM accounts WHERE id = $1 AND user_id = $2`, created.Data.Account.ID, created.Data.User.ID)
		assert.NoError(t, err)
		_, err = db.Exec(`DELETE FROM users WHERE id = $1`, created.Data.User.ID)
		assert.NoError(t, err)
	})

	for _, name := range rejected {
		code, body := create(name)
		require.Equal(t, http.StatusUnprocessableEntity, code, "username %q: %s", name, body)
		require.Contains(t, body, "username", "username %q", name)

		var n int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM users WHERE username = $1`, name).Scan(&n))
		require.Equal(t, before[name], n, "username %q: existing users must be preserved", name)
	}
}
