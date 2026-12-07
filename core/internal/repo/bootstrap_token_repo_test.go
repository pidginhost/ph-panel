package repo_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestBootstrapTokenRepo_IssueThenConsume(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBootstrapTokenRepo(db)
	issued, err := r.Issue(t.Context(), nodeID, "plaintext-secret", 15*time.Minute)
	require.NoError(t, err)
	assert.Equal(t, nodeID, issued.NodeID)
	assert.True(t, issued.ExpiresAt.After(time.Now()))

	consumed, err := r.Consume(t.Context(), nodeID, "plaintext-secret")
	require.NoError(t, err)
	assert.Equal(t, issued.ID, consumed.ID)
	require.NotNil(t, consumed.ConsumedAt)
}

func TestBootstrapTokenRepo_Consume_WrongToken(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBootstrapTokenRepo(db)
	_, err := r.Issue(t.Context(), nodeID, "right-secret", 15*time.Minute)
	require.NoError(t, err)

	_, err = r.Consume(t.Context(), nodeID, "wrong-secret")
	require.Error(t, err)
	assert.True(t, errors.Is(err, repo.ErrBootstrapTokenNotFound))

	// The pending row must still exist — wrong guesses must not consume it.
	p, err := r.GetPending(t.Context(), nodeID)
	require.NoError(t, err)
	assert.Nil(t, p.ConsumedAt)
}

func TestBootstrapTokenRepo_Consume_Expired(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBootstrapTokenRepo(db)
	_, err := r.Issue(t.Context(), nodeID, "secret", -time.Minute) // already expired
	require.NoError(t, err)

	_, err = r.Consume(t.Context(), nodeID, "secret")
	require.Error(t, err)
	assert.True(t, errors.Is(err, repo.ErrBootstrapTokenNotFound))
}

func TestBootstrapTokenRepo_Consume_Twice(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBootstrapTokenRepo(db)
	_, err := r.Issue(t.Context(), nodeID, "secret", 15*time.Minute)
	require.NoError(t, err)

	_, err = r.Consume(t.Context(), nodeID, "secret")
	require.NoError(t, err)

	// Second consume must fail — token is no longer pending.
	_, err = r.Consume(t.Context(), nodeID, "secret")
	require.Error(t, err)
	assert.True(t, errors.Is(err, repo.ErrBootstrapTokenNotFound))
}

func TestBootstrapTokenRepo_Issue_ReplacesPrior(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBootstrapTokenRepo(db)
	_, err := r.Issue(t.Context(), nodeID, "first", 15*time.Minute)
	require.NoError(t, err)

	// Re-issue before the first is consumed.
	_, err = r.Issue(t.Context(), nodeID, "second", 15*time.Minute)
	require.NoError(t, err)

	// The first token must no longer be accepted.
	_, err = r.Consume(t.Context(), nodeID, "first")
	require.Error(t, err)
	assert.True(t, errors.Is(err, repo.ErrBootstrapTokenNotFound))

	// The second must succeed.
	_, err = r.Consume(t.Context(), nodeID, "second")
	require.NoError(t, err)
}

func TestBootstrapTokenRepo_GetPending_NoneIssued(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	nodeID, cleanup := createTestNode(t, db)
	t.Cleanup(cleanup)

	r := repo.NewBootstrapTokenRepo(db)
	_, err := r.GetPending(t.Context(), nodeID)
	require.Error(t, err)
	assert.True(t, errors.Is(err, repo.ErrBootstrapTokenNotFound))
}
