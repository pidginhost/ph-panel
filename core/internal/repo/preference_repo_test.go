package repo_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func userWithOnePreferenceSlot(t *testing.T) (*sql.DB, uuid.UUID) {
	t.Helper()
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
	return db, u.ID
}

func TestPreferenceRepoCapsKeysPerUser(t *testing.T) {
	db, id := userWithOnePreferenceSlot(t)
	prefs := repo.NewPreferenceRepo(db)
	// The cap counts every app of the user, not one app.
	require.NoError(t, prefs.SetAll(t.Context(), id, "other", map[string]json.RawMessage{"k": json.RawMessage(`1`)}))
	err := prefs.SetAll(t.Context(), id, "third", map[string]json.RawMessage{"k": json.RawMessage(`1`)})
	require.ErrorIs(t, err, repo.ErrTooManyPreferences)
	// Overwriting a stored key adds no row, so it stays allowed at the cap.
	require.NoError(t, prefs.SetAll(t.Context(), id, "phpanel", map[string]json.RawMessage{"k0": json.RawMessage(`"w"`)}))

	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM preferences WHERE user_id = $1`, id).Scan(&n))
	require.Equal(t, repo.MaxPreferencesPerUser, n)
	saved, err := prefs.Get(t.Context(), id, "phpanel", "k0")
	require.NoError(t, err)
	require.NotNil(t, saved)
	require.JSONEq(t, `"w"`, string(saved.Value))
}

func TestPreferenceRepoLegacyUserCanEditWithoutGrowing(t *testing.T) {
	db, id := userWithOnePreferenceSlot(t)
	_, err := db.Exec(`INSERT INTO preferences (user_id, app, key, value)
		VALUES ($1,'other','a','1'), ($1,'other','b','2')`, id)
	require.NoError(t, err)
	prefs := repo.NewPreferenceRepo(db)
	edit := map[string]json.RawMessage{"a": json.RawMessage(`3`)}
	require.NoError(t, prefs.SetAll(t.Context(), id, "other", edit))
	edit["a"] = json.RawMessage(`4`)
	edit["c"] = json.RawMessage(`5`)
	require.ErrorIs(t, prefs.SetAll(t.Context(), id, "other", edit), repo.ErrTooManyPreferences)
	rows, err := prefs.ListByUserAndApp(t.Context(), id, "other")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "3", string(rows[0].Value))
}

func TestPreferenceRepoConcurrentLastSlot(t *testing.T) {
	db, id := userWithOnePreferenceSlot(t)
	ctx := t.Context()
	// Hold both writers at the row lock until their transactions have
	// started, even on a server with a repeatable-read default.
	blocker, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer blocker.Rollback() //nolint:errcheck
	_, err = blocker.ExecContext(ctx, `SELECT 1 FROM users WHERE id=$1 FOR NO KEY UPDATE`, id)
	require.NoError(t, err)
	results := make(chan error, 2)
	for _, app := range []string{"first", "second"} {
		writer := openTestDB(t)
		t.Cleanup(func() { require.NoError(t, writer.Close()) })
		writer.SetMaxOpenConns(1)
		_, err := writer.ExecContext(ctx, `SET default_transaction_isolation = 'repeatable read'`)
		require.NoError(t, err)
		var pid int
		require.NoError(t, writer.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid))
		go func() {
			results <- repo.NewPreferenceRepo(writer).SetAll(ctx, id, app, map[string]json.RawMessage{"k": json.RawMessage(`1`)})
		}()
		require.Eventually(t, func() bool {
			var waiting bool
			err := db.QueryRowContext(ctx, "SELECT cardinality(pg_blocking_pids($1)) > 0", pid).Scan(&waiting)
			return err == nil && waiting
		}, 5*time.Second, 10*time.Millisecond)
	}
	require.NoError(t, blocker.Commit())
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, second, repo.ErrTooManyPreferences)
	var n int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM preferences WHERE user_id=$1`, id).Scan(&n))
	require.Equal(t, repo.MaxPreferencesPerUser, n)
}
