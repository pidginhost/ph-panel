package reseller_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// TestResellerCreateAccount_ReservedUsername_Integration drives the reseller
// create route end to end: a valid name is created, and a name the agent
// would refuse is a 422 that leaves no login behind.
func TestResellerCreateAccount_ReservedUsername_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, ownerID := setupRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	token := makeToken(t, ownerID, "owner")

	valid := "acct-" + uuid.NewString()[:8]
	rejected := []string{"root", "nginx", "dovecot", "_chrony", "Bad Name"}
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

	create := func(name string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]string{
			"username": name, "email": "reserved@example.test", "password": "testpass123",
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/accounts", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	control := create(valid)
	require.Equal(t, http.StatusCreated, control.Code, "control username %q: %s", valid, control.Body.String())
	var created struct {
		Data struct {
			Account models.Account `json:"account"`
			User    models.User    `json:"user"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(control.Body.Bytes(), &created))
	require.NotEqual(t, uuid.Nil, created.Data.Account.ID)
	require.NotEqual(t, uuid.Nil, created.Data.User.ID)
	t.Cleanup(func() {
		_, err := db.Exec(`DELETE FROM accounts WHERE id = $1 AND user_id = $2`, created.Data.Account.ID, created.Data.User.ID)
		assert.NoError(t, err)
		_, err = db.Exec(`DELETE FROM users WHERE id = $1`, created.Data.User.ID)
		assert.NoError(t, err)
	})

	for _, name := range rejected {
		rec := create(name)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "username") {
			t.Errorf("username %q: got %d %s, want a 422 naming the username", name, rec.Code, rec.Body.String())
		}

		var n int
		if err := db.QueryRow(`SELECT count(*) FROM users WHERE username = $1`, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		require.Equal(t, before[name], n, "username %q: existing users must be preserved", name)
	}
}
