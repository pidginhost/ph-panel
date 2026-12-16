package repo_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestPreferenceRepoCapsKeysPerUser(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	suffix := uuid.NewString()[:8]
	u := &models.User{
		Email: "prefs-" + suffix + "@test.local", Username: "prefs-" + suffix, PasswordHash: "x",
		Role: models.RoleAccount, DisplayName: "Prefs", Status: models.StatusActive,
	}
	require.NoError(t, repo.NewUserRepo(db).Create(t.Context(), u))
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM users WHERE id = $1`, u.ID) })
	prefs := repo.NewPreferenceRepo(db)

	values := map[string]json.RawMessage{}
	for i := range repo.MaxPreferencesPerUser - 1 {
		values[fmt.Sprintf("k%d", i)] = json.RawMessage(`"v"`)
	}
	require.NoError(t, prefs.SetAll(t.Context(), u.ID, "phpanel", values))
	// The cap counts every app of the user, not one app.
	require.NoError(t, prefs.SetAll(t.Context(), u.ID, "other", map[string]json.RawMessage{"k": json.RawMessage(`1`)}))
	err := prefs.SetAll(t.Context(), u.ID, "third", map[string]json.RawMessage{"k": json.RawMessage(`1`)})
	require.ErrorIs(t, err, repo.ErrTooManyPreferences)
	// Overwriting a stored key adds no row, so it stays allowed at the cap.
	require.NoError(t, prefs.SetAll(t.Context(), u.ID, "phpanel", map[string]json.RawMessage{"k0": json.RawMessage(`"w"`)}))

	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM preferences WHERE user_id = $1`, u.ID).Scan(&n))
	require.Equal(t, repo.MaxPreferencesPerUser, n)
}
