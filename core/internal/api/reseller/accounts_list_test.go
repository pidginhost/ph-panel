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

type listedAccountDTO struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Email    string `json:"email"`
}

func accountLogin(t *testing.T, db *sql.DB, accountID uuid.UUID) listedAccountDTO {
	t.Helper()
	out := listedAccountDTO{ID: accountID.String()}
	require.NoError(t, db.QueryRowContext(t.Context(),
		`SELECT u.username, u.email FROM accounts a JOIN users u ON u.id = a.user_id WHERE a.id = $1`,
		accountID).Scan(&out.Username, &out.Email))
	return out
}

// The reseller's account list names each account's login, so the page can
// show and search by username. It lists the caller's accounts only.
func TestResellerAccountListCarriesTheLogin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	// Registered first so it runs last, after the seed cleanups.
	t.Cleanup(func() { _ = db.Close() })

	mine := seedReseller(t, db)
	first := accountLogin(t, db, seedAccount(t, db, mine))
	second := accountLogin(t, db, seedAccount(t, db, mine))
	foreign := accountLogin(t, db, seedAccount(t, db, seedReseller(t, db)))

	_, err := db.ExecContext(t.Context(), `UPDATE accounts SET contact_first_name='Ana', contact_email=CASE WHEN id=$1 THEN 'visible@example.test' ELSE 'foreign@example.test' END WHERE id IN ($1,$2)`, first.ID, foreign.ID)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/accounts", nil)
	req.Header.Set("Authorization", "Bearer "+makeToken(t, mine, "reseller"))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	assert.Contains(t, rec.Body.String(), "visible@example.test")
	assert.NotContains(t, rec.Body.String(), "foreign@example.test")
	var resp struct {
		Data []listedAccountDTO `json:"data"`
	}
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&resp))
	assert.ElementsMatch(t, []listedAccountDTO{first, second}, resp.Data)
	assert.NotContains(t, rec.Body.String(), foreign.Username, "another reseller's customer must not be listed")
	assert.NotContains(t, rec.Body.String(), foreign.Email)
	assert.NotContains(t, rec.Body.String(), "password", "the list must not carry the user record")
}
