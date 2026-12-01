package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackupSchedulerShutdownWaitsForFinalisation(t *testing.T) {
	sched := NewBackupScheduler(nil, nil, nil, nil)
	cancelled := make(chan struct{})
	finished := make(chan struct{})
	var finish sync.Once
	defer finish.Do(func() { close(finished) })
	type contextKey struct{}
	parent := context.WithValue(t.Context(), contextKey{}, "request")
	value := make(chan any, 1)
	require.True(t, sched.start(parent, func(ctx context.Context) {
		value <- ctx.Value(contextKey{})
		<-ctx.Done()
		close(cancelled)
		<-finished
	}))
	assert.Equal(t, "request", <-value)

	deadline, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, sched.Shutdown(deadline), context.DeadlineExceeded,
		"cancellation must not report drained while finalisation still runs")
	select {
	case <-cancelled:
	default:
		t.Fatal("shutdown did not cancel the pass")
	}
	assert.False(t, sched.BackupNowAsync(t.Context()), "shutdown must close admission")
	finish.Do(func() { close(finished) })
	waitCtx, stopWait := context.WithTimeout(t.Context(), time.Second)
	defer stopWait()
	require.NoError(t, sched.Shutdown(waitCtx), "shutdown must be safe to repeat")
}

func TestBackupSchedulerConcurrentShutdownClosesAdmission(t *testing.T) {
	sched := NewBackupScheduler(nil, nil, nil, nil)
	var callers sync.WaitGroup
	for range 50 {
		callers.Go(func() {
			sched.start(t.Context(), func(ctx context.Context) { <-ctx.Done() })
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	require.NoError(t, sched.Shutdown(ctx))
	callers.Wait()
	assert.False(t, sched.start(t.Context(), func(context.Context) {
		t.Error("work was admitted after shutdown")
	}))
}
