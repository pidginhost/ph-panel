package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

func TestKeepAliveBeatsUntilStopped(t *testing.T) {
	var beats atomic.Int64
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop := keepAlive(ctx, 5*time.Millisecond, func(context.Context) error {
		beats.Add(1)
		return nil
	}, cancel, nil)

	require.Eventually(t, func() bool { return beats.Load() >= 3 }, time.Second, time.Millisecond)
	stop()
	after := beats.Load()
	time.Sleep(30 * time.Millisecond)
	assert.Equal(t, after, beats.Load(), "no beat may run after stop returns")
	assert.NoError(t, ctx.Err(), "healthy beats must not cancel the job")
}

func TestKeepAliveCancelsJobWhenRowIsNoLongerRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop := keepAlive(ctx, 5*time.Millisecond, func(context.Context) error {
		return repo.ErrJobNotRunning
	}, cancel, nil)
	defer stop()

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("a job whose row was failed by a sweep must stop working")
	}
}

func TestKeepAliveStopCancelsInFlightHeartbeat(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered := make(chan struct{})
	var once sync.Once
	stop := keepAlive(ctx, time.Second, func(beatCtx context.Context) error {
		once.Do(func() { close(entered) })
		<-beatCtx.Done()
		return beatCtx.Err()
	}, cancel, nil)
	defer stop()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("heartbeat never started")
	}
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
		t.Error("stopping must cancel an in-flight database write before its timeout")
	}
	assert.NoError(t, ctx.Err(), "stopping the heartbeat must not cancel the work context")
}

func TestKeepAliveToleratesTransientBeatErrors(t *testing.T) {
	var beats atomic.Int64
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop := keepAlive(ctx, 5*time.Millisecond, func(context.Context) error {
		beats.Add(1)
		return errors.New("database blip")
	}, cancel, nil)

	require.Eventually(t, func() bool { return beats.Load() >= 3 }, time.Second, time.Millisecond)
	stop()
	assert.NoError(t, ctx.Err(), "a failed write is not proof the row was taken away")
}

func TestFinalizeContextOutlivesCancelledParent(t *testing.T) {
	parent, cancel := context.WithCancel(context.WithValue(t.Context(), finalizeTestKey{}, "kept"))
	cancel()

	ctx, done := finalizeContext(parent)
	defer done()
	require.NoError(t, ctx.Err(), "compensation must run after the caller went away")
	deadline, ok := ctx.Deadline()
	require.True(t, ok, "compensation must still be bounded")
	assert.WithinDuration(t, time.Now().Add(finalizeTimeout), deadline, 5*time.Second)
	assert.Equal(t, "kept", ctx.Value(finalizeTestKey{}))
}

type finalizeTestKey struct{}
