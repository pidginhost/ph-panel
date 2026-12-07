package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
)

// The owner sets a new password for a reseller from the edit form. The
// reseller's sessions end, the old password stops working, and an edit that
// names no password leaves the login alone.
func TestOwnerSetsResellerPassword_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, sessions := skipIfNoServices(t)
	t.Cleanup(func() { require.NoError(t, sessions.Close()); require.NoError(t, db.Close()) })
	cfg := config.Load()
	router := NewRouter(Deps{DB: db, Redis: sessions, Config: cfg})

	ownerID, ownerName := seedUser(t, db, "owner")
	owner := loginSession(t, router, cfg, ownerName, "testpass123")
	resellerID, resellerName := seedUser(t, db, "reseller")
	path := "/api/admin/resellers/" + resellerID.String()

	t.Run("an edit without a password leaves the login and the sessions alone", func(t *testing.T) {
		session := loginSession(t, router, cfg, resellerName, "testpass123")
		before := loadStoredProfile(t, db, resellerID)

		status, code := putProfile(t, router, path, owner.access, map[string]string{"display_name": "Renamed"})
		require.Equal(t, http.StatusOK, status, code)

		after := loadStoredProfile(t, db, resellerID)
		require.Equal(t, before.passwordHash, after.passwordHash)
		require.Equal(t, "Renamed", after.displayName)
		require.Equal(t, http.StatusOK, serveJSON(t, router, http.MethodGet, "/api/auth/me", session.access, nil).Code)
	})

	for _, password := range []string{"short", strings.Repeat("\U0001d400", 3)} {
		t.Run("a short password is refused and changes nothing", func(t *testing.T) {
			before := loadStoredProfile(t, db, resellerID)
			status, _ := putProfile(t, router, path, owner.access,
				map[string]string{"password": password, "display_name": "Not Saved"})
			require.Equal(t, http.StatusUnprocessableEntity, status)
			require.Equal(t, before, loadStoredProfile(t, db, resellerID))
		})
	}

	// bcrypt hashes at most 72 bytes. A longer password is the caller's to
	// fix, so it is refused as input instead of failing in the hasher.
	t.Run("a password too long to hash is refused and changes nothing", func(t *testing.T) {
		tooLong := strings.Repeat("p", 73)
		before := loadStoredProfile(t, db, resellerID)
		status, _ := putProfile(t, router, path, owner.access,
			map[string]string{"password": tooLong, "display_name": "Not Saved"})
		require.Equal(t, http.StatusUnprocessableEntity, status)
		require.Equal(t, before, loadStoredProfile(t, db, resellerID))

		name := "reseller-" + uuid.NewString()[:8]
		rec := doJSON(t, router, http.MethodPost, "/api/admin/resellers", owner.access, map[string]string{
			"username": name, "email": name + "@phpanel.local", "password": tooLong, "plan_id": uuid.NewString(),
		})
		require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	})

	t.Run("a failed session invalidation rolls back the profile edit", func(t *testing.T) {
		id, _ := seedUser(t, db, "reseller")
		// Force the version increment to fail inside the database write.
		_, err := db.Exec(`UPDATE users SET session_version = 9223372036854775807 WHERE id = $1`, id)
		require.NoError(t, err)
		before := loadStoredProfile(t, db, id)
		status, code := putProfile(t, router, "/api/admin/resellers/"+id.String(), owner.access,
			map[string]string{"display_name": "Unexpected change", "password": "another-password"})
		require.Equal(t, http.StatusInternalServerError, status, code)
		after := loadStoredProfile(t, db, id)
		require.Equal(t, before.displayName, after.displayName)
		require.True(t, before.passwordHash == after.passwordHash)
	})

	t.Run("a new password replaces the old one and ends the reseller's sessions", func(t *testing.T) {
		session := loginSession(t, router, cfg, resellerName, "testpass123")
		before := loadStoredProfile(t, db, resellerID)

		status, code := putProfile(t, router, path, owner.access, map[string]string{"password": "next-password"})
		require.Equal(t, http.StatusOK, status, code)

		after := loadStoredProfile(t, db, resellerID)
		require.True(t, auth.CheckPassword(after.passwordHash, "next-password"), "the stored hash must verify the new password")
		require.NotContains(t, after.passwordHash, "next-password")
		require.Equal(t, before.email, after.email)
		require.Equal(t, before.displayName, after.displayName)

		require.Equal(t, http.StatusUnauthorized, serveJSON(t, router, http.MethodGet, "/api/auth/me", session.access, nil).Code,
			"the reseller's access token must stop working")
		require.Equal(t, http.StatusUnauthorized, refreshSession(t, router, session.refresh).Code,
			"the reseller's refresh token must stop working")
		require.Equal(t, http.StatusOK, serveJSON(t, router, http.MethodGet, "/api/auth/me", owner.access, nil).Code,
			"the owner's own session is not touched")

		oldLogin := doJSON(t, router, http.MethodPost, "/api/auth/login", "",
			map[string]string{"username": resellerName, "password": "testpass123"})
		require.Equal(t, http.StatusUnauthorized, oldLogin.Code, "the old password must be refused")
		loginSession(t, router, cfg, resellerName, "next-password")

		// The audit row is written after the response.
		require.Eventually(t, func() bool {
			var rows int
			err := db.QueryRow(`SELECT count(*) FROM audit_logs
				WHERE resource_type = 'reseller' AND resource_id = $1 AND action = 'update'
				  AND user_id = $2 AND details->>'password_changed' = 'true'`,
				resellerID.String(), ownerID).Scan(&rows)
			return err == nil && rows == 1
		}, 5*time.Second, 20*time.Millisecond, "the change must be in the audit log under the owner")
		var leaked int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM audit_logs
			WHERE resource_id = $1 AND details::text LIKE '%next-password%'`, resellerID.String()).Scan(&leaked))
		require.Zero(t, leaked, "the audit log must not carry the password")
	})

	t.Run("only an owner may set it", func(t *testing.T) {
		otherID, otherName := seedUser(t, db, "reseller")
		other := loginSession(t, router, cfg, otherName, "testpass123")
		_, accountName := seedUser(t, db, "account")
		account := loginSession(t, router, cfg, accountName, "testpass123")
		before := loadStoredProfile(t, db, resellerID)

		for name, token := range map[string]string{"another reseller": other.access, "an account": account.access, "nobody": ""} {
			rec := doJSON(t, router, http.MethodPut, path, token, map[string]string{"password": "hijacked-password"})
			require.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, rec.Code, name)
		}
		// A reseller cannot reach the route for their own row either.
		rec := doJSON(t, router, http.MethodPut, "/api/admin/resellers/"+otherID.String(), other.access,
			map[string]string{"password": "hijacked-password"})
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Equal(t, before, loadStoredProfile(t, db, resellerID))
	})

	t.Run("the route does not set a password on a user who is not a reseller", func(t *testing.T) {
		accountID, _ := seedUser(t, db, "account")
		before := loadStoredProfile(t, db, accountID)
		status, code := putProfile(t, router, "/api/admin/resellers/"+accountID.String(), owner.access,
			map[string]string{"password": "next-password"})
		require.Equal(t, http.StatusNotFound, status)
		require.Equal(t, "reseller_not_found", code)
		require.Equal(t, before, loadStoredProfile(t, db, accountID))
	})
}
