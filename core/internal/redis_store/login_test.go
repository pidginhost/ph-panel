package redis_store_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/redis_store"
)

func TestLoginAttemptCompletion(t *testing.T) {
	store := openTestRedis(t)
	ctx := t.Context()
	ip := uuid.NewString()
	reserve := func(window time.Duration) *redis_store.LoginAttempt {
		t.Helper()
		a, err := store.ReserveLoginAttempt(ctx, ip, "user", 5, window)
		require.NoError(t, err)
		require.NotNil(t, a)
		return a
	}
	count := func(want int64) {
		t.Helper()
		n, err := store.LoginFailures(ctx, ip)
		require.NoError(t, err)
		require.Equal(t, want, n)
	}
	expired := func() {
		t.Helper()
		require.Eventually(t, func() bool { n, err := store.LoginFailures(ctx, ip); return err == nil && n == 0 }, time.Second, time.Millisecond)
	}
	for _, success := range []bool{false, true} {
		old := reserve(10 * time.Millisecond)
		expired()
		fresh := reserve(time.Minute)
		require.NoError(t, store.ReleaseLoginAttempt(ctx, old, success))
		count(1)
		require.NoError(t, store.ReleaseLoginAttempt(ctx, fresh, false))
		count(0)
	}
	require.NoError(t, store.FailLoginAttempt(ctx, reserve(time.Minute)))
	pending := reserve(time.Minute)
	success := reserve(time.Minute)
	require.NoError(t, store.FailLoginAttempt(ctx, reserve(time.Minute)))
	require.NoError(t, store.ReleaseLoginAttempt(ctx, success, true))
	count(2)
	require.NoError(t, store.FailLoginAttempt(ctx, pending))
	require.NoError(t, store.ReleaseLoginAttempt(ctx, reserve(time.Minute), true))
	count(0)

	require.NoError(t, store.FailLoginAttempt(ctx, reserve(200*time.Millisecond)))
	require.NoError(t, store.ReleaseLoginAttempt(ctx, reserve(time.Minute), false))
	count(1)
	expired()
}
