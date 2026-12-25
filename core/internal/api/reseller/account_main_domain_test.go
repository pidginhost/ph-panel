package reseller_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Changing an account's main domain follows the name rules of creating one,
// and a name stored before those rules never blocks other edits.
func TestResellerUpdateAccountValidatesMainDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	router, db, _ := setupRouter(t)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	resellerID := seedReseller(t, db)
	accountID := seedAccount(t, db, resellerID)
	token := makeToken(t, resellerID, models.RoleReseller)
	update := func(name string) (int, string, string) {
		t.Helper()
		rec := serve(t, router, "PUT", "/accounts/"+accountID.String(), token, map[string]any{"main_domain": name})
		account, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
		require.NoError(t, err)
		return rec.Code, errorCode(rec.Body.Bytes()), account.MainDomain
	}

	before, err := repo.NewAccountRepo(db).FindByID(t.Context(), accountID)
	require.NoError(t, err)
	for name, code := range map[string]string{"not a name;": "invalid_domain_name", "localhost": "reserved_domain_name"} {
		status, got, stored := update(name)
		require.Equal(t, http.StatusUnprocessableEntity, status, name)
		require.Equal(t, code, got)
		require.Equal(t, before.MainDomain, stored)
	}

	name := uuid.NewString()[:8] + ".example.com"
	status, _, stored := update("NEW-" + name + ".")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "new-"+name, stored)

	_, err = db.Exec(`UPDATE accounts SET main_domain='legacy name' WHERE id=$1`, accountID)
	require.NoError(t, err)
	status, _, _ = update("legacy name")
	require.Equal(t, http.StatusOK, status)
}
