package redis_store_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTwoFactorAttemptsExpireDespiteRetries(t *testing.T) {
	store := openTestRedis(t)
	userID := uuid.New()
	count, err := store.RecordTwoFactorAttempt(t.Context(), userID, time.Second)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	count, err = store.RecordTwoFactorAttempt(t.Context(), userID, time.Second)
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
	require.Eventually(t, func() bool {
		count, err := store.RecordTwoFactorAttempt(t.Context(), userID, time.Second)
		return assert.NoError(t, err) && count == 1
	}, 3*time.Second, 20*time.Millisecond, "continued attempts must not extend the window")
}

func TestTwoFactorAttemptsAreIsolated(t *testing.T) {
	store := openTestRedis(t)
	userID, otherID := uuid.New(), uuid.New()
	count, err := store.RecordTwoFactorAttempt(t.Context(), userID, time.Minute)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
	count, err = store.RecordTwoFactorAttempt(t.Context(), otherID, time.Minute)
	require.NoError(t, err)
	require.EqualValues(t, 1, count, "another user must have an independent budget")
	count, err = store.RecordCredentialAttempt(t.Context(), userID, time.Minute)
	require.NoError(t, err)
	require.EqualValues(t, 1, count, "password checks must have an independent budget")

	require.NoError(t, store.ResetTwoFactorAttempts(t.Context(), userID))
	count, err = store.RecordTwoFactorAttempt(t.Context(), userID, time.Minute)
	require.NoError(t, err)
	require.EqualValues(t, 1, count, "a correct code must clear its user's budget")
	count, err = store.RecordTwoFactorAttempt(t.Context(), otherID, time.Minute)
	require.NoError(t, err)
	require.EqualValues(t, 2, count, "a reset must leave another user's budget intact")
	count, err = store.RecordCredentialAttempt(t.Context(), userID, time.Minute)
	require.NoError(t, err)
	require.EqualValues(t, 2, count, "a reset must leave the password budget intact")
}
