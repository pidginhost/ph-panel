package account

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// Commit a competing email edit after the handler takes its snapshot.
type concurrentProfileStore struct {
	*repo.UserRepo
	db *sql.DB
}

func TestOwnProfileInvalidationIsAtomic_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	if err := db.Ping(); err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	users := repo.NewUserRepo(db)
	user := profileTestUser(t)
	user.Username = uuid.NewString()
	require.NoError(t, users.Create(t.Context(), user))
	t.Cleanup(func() { require.NoError(t, users.HardDelete(context.Background(), user.ID)) })
	token, err := auth.GenerateAccessToken("test-secret", time.Minute, user.ID, user.Email, user.Username, user.Role, 0)
	require.NoError(t, err)
	updater := &OwnProfileUpdater{users: users, sessions: &fakeRevoker{err: errors.New("cleanup unavailable")}, audit: &fakeAudit{}}
	status, code := serveOwnProfile(t, updater, user.ID, map[string]string{"password": "next-password", "current_password": profileTestPassword})
	require.Equal(t, http.StatusOK, status, code)
	stored, err := users.FindByID(t.Context(), user.ID)
	require.NoError(t, err)
	require.True(t, auth.CheckPassword(stored.PasswordHash, "next-password"))
	require.EqualValues(t, 1, stored.SessionVersion)

	// No blocklist entry was written. The persisted version alone must
	// invalidate this session after a failed cleanup or a process crash.
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	mw.Authenticator([]string{"test-secret"}, users, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("old session reached the handler")
	})).ServeHTTP(rec, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	updated, err := users.UpdateOwnProfile(t.Context(), user.ID, repo.OwnProfileChange{
		Email: "stale@example.test", PasswordHash: user.PasswordHash, ExpectPasswordHash: user.PasswordHash,
	})
	require.NoError(t, err)
	require.False(t, updated, "a competing password change must lose the compare-and-swap")
	after, err := users.FindByID(t.Context(), user.ID)
	require.NoError(t, err)
	require.Equal(t, stored, after, "the failed compare-and-swap must change no columns")

	require.NoError(t, users.UpdatePassword(t.Context(), user.ID, user.PasswordHash))
	after, err = users.FindByID(t.Context(), user.ID)
	require.NoError(t, err)
	require.EqualValues(t, 2, after.SessionVersion, "operator password resets must invalidate sessions too")
}

func (s concurrentProfileStore) FindByID(ctx context.Context, id uuid.UUID) (*models.User, error) {
	u, err := s.UserRepo.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE users SET email='winner@example.test' WHERE id=$1`, id)
	return u, err
}

func TestOwnProfilePreservesConcurrentEmail_Integration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	if err := db.Ping(); err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	for _, includeEmail := range []bool{false, true} {
		t.Run(map[bool]string{false: "omitted email", true: "unchanged email"}[includeEmail], func(t *testing.T) {
			user := profileTestUser(t)
			user.Username = uuid.NewString()
			users := repo.NewUserRepo(db)
			require.NoError(t, users.Create(t.Context(), user))
			t.Cleanup(func() { require.NoError(t, users.HardDelete(context.Background(), user.ID)) })
			updater := &OwnProfileUpdater{users: concurrentProfileStore{users, db}, audit: &fakeAudit{}}
			body := map[string]string{"display_name": "Renamed"}
			if includeEmail {
				body["email"] = user.Email
			}
			status, code := serveOwnProfile(t, updater, user.ID, body)
			require.Equal(t, http.StatusOK, status, code)
			stored, err := users.FindByID(t.Context(), user.ID)
			require.NoError(t, err)
			require.Equal(t, "Renamed", stored.DisplayName)
			require.Equal(t, "winner@example.test", stored.Email, "a save without password verification must not change the email")
		})
	}
}
