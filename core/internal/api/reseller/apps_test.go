package reseller_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedResellerAccount inserts a tenant account owned by a fresh reseller and
// returns the account id. Rows are removed when the test ends.
func seedResellerAccount(t *testing.T, db *sql.DB) uuid.UUID {
	t.Helper()
	resellerID, userID, accountID := uuid.New(), uuid.New(), uuid.New()
	_, err := db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'reseller', 'active')`,
		resellerID, "rc-"+uuid.NewString()[:8], "rc-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO users (id, username, email, password_hash, role, status)
		VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID, "ac-"+uuid.NewString()[:8], "ac-"+uuid.NewString()[:8]+"@example.test")
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO accounts (id, user_id, reseller_id, status, main_domain)
		VALUES ($1, $2, $3, 'active', $4)`,
		accountID, userID, resellerID, "ac-"+uuid.NewString()[:8]+".test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec("DELETE FROM app_connections WHERE account_id = $1", accountID)
		_, _ = db.Exec("DELETE FROM accounts WHERE id = $1", accountID)
		_, _ = db.Exec("DELETE FROM users WHERE id IN ($1, $2)", resellerID, userID)
	})
	return accountID
}

// A stored connection becomes the credentials of every launch token for that
// app. Protocols the app would turn into something unsafe, or that core mints
// itself, must never reach storage.
func TestSetConnectionRejectsProtocolOutsideAppAllowlist(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}

	router, db, ownerID := setupRouter(t)
	// Registered first so it runs after the fixture cleanups below.
	t.Cleanup(func() { _ = db.Close() })
	token := makeToken(t, ownerID, "owner")
	accountID := seedResellerAccount(t, db)
	conns := repo.NewAppConnectionRepo(db)

	put := func(app, protocol string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]any{
			"protocol":  protocol,
			"host":      "files.example.test",
			"port":      21,
			"username":  "tenant",
			"root_path": "/",
		})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPut, "/accounts/"+accountID.String()+"/connections/"+app, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct{ app, protocol string }{
		{"file-manager", "local"},
		{"file-manager", "agent"},
		{"file-manager", "sftp"},
		{"db-manager", "agent"},
		{"dns-manager", "powerdns"},
		{"not-an-app", "ftp"},
	} {
		t.Run(tc.app+"/"+tc.protocol, func(t *testing.T) {
			rec := put(tc.app, tc.protocol)
			assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "protocol")

			stored, err := conns.FindByAccountAndApp(t.Context(), accountID, tc.app)
			require.NoError(t, err)
			assert.Nil(t, stored, "a refused protocol must not be stored")
		})
	}

	t.Run("allowed protocol is stored", func(t *testing.T) {
		rec := put("file-manager", "ftp")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		stored, err := conns.FindByAccountAndApp(t.Context(), accountID, "file-manager")
		require.NoError(t, err)
		require.NotNil(t, stored)
		assert.Equal(t, "ftp", stored.Protocol)
	})
}
