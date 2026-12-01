package redis_store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type failScanHook struct{}

func (failScanHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "scan" {
			return errors.New("injected scan failure")
		}
		return next(ctx, cmd)
	}
}

func (failScanHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (failScanHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func TestRevocationSurvivesAccessCleanupFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	for _, reuse := range []bool{false, true} {
		name := "end session"
		if reuse {
			name = "refresh reuse"
		}
		t.Run(name, func(t *testing.T) {
			url := os.Getenv("REDIS_URL")
			if url == "" {
				url = "redis://localhost:6379/0"
			}
			store, err := Connect(url)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			ctx := t.Context()
			userID := uuid.New()
			sess := Session{ID: uuid.NewString(), ExpiresAt: time.Now().Add(time.Hour)}
			access := AccessToken{JTI: uuid.NewString(), ExpiresAt: time.Now().Add(time.Minute)}
			require.NoError(t, store.StartSession(ctx, userID, sess, access, "current"))
			blocked, err := store.IsAccessTokenBlocked(ctx, userID, access.JTI)
			require.NoError(t, err)
			require.False(t, blocked)

			store.client.AddHook(failScanHook{})
			if reuse {
				rotation, err := store.RotateSession(ctx, userID, sess,
					AccessToken{JTI: uuid.NewString(), ExpiresAt: access.ExpiresAt}, "old", "next")
				require.ErrorContains(t, err, "injected scan failure")
				require.Equal(t, RotationReused, rotation)
			} else {
				require.ErrorContains(t, store.EndSession(ctx, userID, sess.ID), "injected scan failure")
			}
			// No per-token blocklist write succeeded, but the session ended.
			entries, err := store.client.Exists(ctx, "jwt_block:"+access.JTI).Result()
			require.NoError(t, err)
			require.Zero(t, entries)
			blocked, err = store.IsAccessTokenBlocked(ctx, userID, access.JTI)
			require.NoError(t, err)
			require.True(t, blocked, "cleanup failure must not leave issued tokens usable")
			require.ErrorContains(t, store.RevokeOtherSessions(ctx, userID, access.JTI), "current session has ended")
		})
	}
}
