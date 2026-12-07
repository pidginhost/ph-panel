package repo_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// seedAPITokenUser creates a minimal user row that api_tokens can
// foreign-key to. Returns the user id plus a cleanup.
func seedAPITokenUser(t *testing.T) (uuid.UUID, func()) {
	t.Helper()
	db := openTestDB(t)
	userID := uuid.New()
	_, err := db.Exec(
		`INSERT INTO users (id, username, email, password_hash, role, status)
		 VALUES ($1, $2, $3, 'x', 'account', 'active')`,
		userID,
		"apitok-"+uuid.NewString()[:8],
		"apitok-"+uuid.NewString()[:8]+"@test.local",
	)
	require.NoError(t, err, "seed user")
	return userID, func() {
		_, _ = db.Exec("DELETE FROM api_tokens WHERE user_id = $1", userID)
		_, _ = db.Exec("DELETE FROM users WHERE id = $1", userID)
	}
}

func TestAPITokenRepo_CreateRoundTripsAllFields(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	userID, cleanup := seedAPITokenUser(t)
	defer cleanup()

	r := repo.NewAPITokenRepo(db)
	exp := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	tok := &models.APIToken{
		UserID:     userID,
		Name:       "round-trip",
		TokenHash:  "hash-" + uuid.NewString(),
		Scopes:     pq.StringArray{"dns:read"},
		AllowedIPs: pq.StringArray{"10.0.0.0/8", "1.2.3.4/32"},
		ExpiresAt:  &exp,
	}
	require.NoError(t, r.Create(t.Context(), tok))
	require.NotEqual(t, uuid.Nil, tok.ID, "Create must populate id")

	got, err := r.FindByID(t.Context(), tok.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "round-trip", got.Name)
	assert.ElementsMatch(t, []string{"dns:read"}, []string(got.Scopes))
	assert.ElementsMatch(t, []string{"10.0.0.0/8", "1.2.3.4/32"}, []string(got.AllowedIPs))
	require.NotNil(t, got.ExpiresAt)
	assert.WithinDuration(t, exp, *got.ExpiresAt, time.Second)
	assert.Nil(t, got.RotatedAt, "rotated_at must start NULL on a fresh token")
}

func TestAPITokenRepo_CreateWithEmptyAllowlistPersistsAsEmptySlice(t *testing.T) {
	// Guards the backwards-compat path: tokens created without an
	// allowlist must read back as an empty slice, not NULL. The
	// middleware's "len > 0" gate assumes this shape.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	userID, cleanup := seedAPITokenUser(t)
	defer cleanup()

	r := repo.NewAPITokenRepo(db)
	tok := &models.APIToken{
		UserID:    userID,
		Name:      "no-allowlist",
		TokenHash: "hash-" + uuid.NewString(),
		Scopes:    pq.StringArray{"account:read"},
		// AllowedIPs deliberately nil.
	}
	require.NoError(t, r.Create(t.Context(), tok))

	got, err := r.FindByID(t.Context(), tok.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Empty(t, got.AllowedIPs, "nil allowlist must persist as empty, not NULL")
}

func TestAPITokenRepo_RotateSwapsHashAndStampsRotatedAt(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	userID, cleanup := seedAPITokenUser(t)
	defer cleanup()

	r := repo.NewAPITokenRepo(db)
	tok := &models.APIToken{
		UserID: userID, Name: "rotate-me",
		TokenHash: "original-hash-" + uuid.NewString(),
		Scopes:    pq.StringArray{"dns:read"},
	}
	require.NoError(t, r.Create(t.Context(), tok))

	// Simulate prior usage so we can prove Rotate clears it.
	require.NoError(t, r.UpdateLastUsed(t.Context(), tok.ID))

	newHash := "rotated-hash-" + uuid.NewString()
	require.NoError(t, r.Rotate(t.Context(), tok.ID, newHash))

	got, err := r.FindByID(t.Context(), tok.ID)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, newHash, got.TokenHash, "token_hash must be the new value")
	require.NotNil(t, got.RotatedAt, "rotated_at must be populated on rotate")
	assert.WithinDuration(t, time.Now(), *got.RotatedAt, 5*time.Second,
		"rotated_at should be close to now")
	assert.Nil(t, got.LastUsedAt,
		"last_used_at must clear on rotate so the UI shows 'never used' again")
	// Identity preserved: id, name, scopes unchanged.
	assert.Equal(t, tok.ID, got.ID)
	assert.Equal(t, "rotate-me", got.Name)
	assert.ElementsMatch(t, []string{"dns:read"}, []string(got.Scopes))
}

func TestAPITokenRepo_RotateUnknownReturnsNoRowsErr(t *testing.T) {
	// Callers rely on errors.Is(err, sql.ErrNoRows) to map "not
	// found" to 404; check the contract.
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	r := repo.NewAPITokenRepo(db)
	err := r.Rotate(t.Context(), uuid.New(), "doesnt-matter")
	require.Error(t, err)
	// sql.ErrNoRows — using errors.Is to accept any wrapping
	// indirection a future repo change might add without breaking
	// the test.
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("expected sql.ErrNoRows (possibly wrapped), got %v", err)
	}
}
