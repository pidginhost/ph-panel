package reseller_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type auditActor struct {
	id       uuid.UUID
	username string
	email    string
}

// seedAuditActor inserts a user under parentID (nil for none) and one audit
// row that user wrote.
func seedAuditActor(t *testing.T, db *sql.DB, role string, parentID *uuid.UUID) auditActor {
	t.Helper()
	actor := auditActor{id: uuid.New(), username: "au-" + uuid.NewString()[:8]}
	actor.email = actor.username + "@example.test"
	_, err := db.ExecContext(t.Context(),
		`INSERT INTO users (id, username, email, password_hash, role, status, parent_id)
		 VALUES ($1, $2, $3, 'x', $4, 'active', $5)`,
		actor.id, actor.username, actor.email, role, parentID)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(),
		`INSERT INTO audit_logs (user_id, role, action, resource_type, resource_id, ip_address)
		 VALUES ($1, $2, 'update', 'audit_actor_test', $3, '192.0.2.1')`,
		actor.id, role, actor.username)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(`DELETE FROM audit_logs WHERE user_id = $1`, actor.id)
		_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, actor.id)
	})
	return actor
}

// The reseller audit log says who acted on each row. It lists the reseller
// and the reseller's own customers only, so it names nobody else.
func TestResellerAuditLogNamesTheActor(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	// Registered first so it runs last, after the seed cleanups.
	t.Cleanup(func() { _ = db.Close() })

	reseller := seedAuditActor(t, db, "reseller", nil)
	customer := seedAuditActor(t, db, "account", &reseller.id)
	otherReseller := seedAuditActor(t, db, "reseller", nil)
	otherCustomer := seedAuditActor(t, db, "account", &otherReseller.id)

	list := func(query string) (map[string][2]string, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/audit-logs?resource_type=audit_actor_test"+query, nil)
		req.Header.Set("Authorization", "Bearer "+makeToken(t, reseller.id, "reseller"))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp struct {
			Data []struct {
				UserID    string `json:"user_id"`
				Username  string `json:"username"`
				UserEmail string `json:"user_email"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		actors := make(map[string][2]string, len(resp.Data))
		for _, row := range resp.Data {
			actors[row.UserID] = [2]string{row.Username, row.UserEmail}
		}
		return actors, rec.Body.String()
	}

	actors, body := list("")
	assert.Equal(t, map[string][2]string{
		reseller.id.String(): {reseller.username, reseller.email},
		customer.id.String(): {customer.username, customer.email},
	}, actors)
	for _, hidden := range []auditActor{otherReseller, otherCustomer} {
		assert.NotContains(t, body, hidden.username)
		assert.NotContains(t, body, hidden.email)
	}

	// Asking for another reseller's user by id must not widen the scope.
	actors, body = list("&user_id=" + otherCustomer.id.String())
	assert.Empty(t, actors)
	assert.NotContains(t, body, otherCustomer.username)
}
