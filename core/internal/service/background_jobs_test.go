package service_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/core/internal/service"
)

type jobsTestKey struct{}

func TestBackgroundJobs_JobOutlivesTheRequestThatStartedIt(t *testing.T) {
	jobs := service.NewBackgroundJobs(nil)
	request, cancelRequest := context.WithCancel(context.WithValue(t.Context(), jobsTestKey{}, "request-value"))

	started := make(chan struct{})
	finished := make(chan error, 1)
	require.NoError(t, jobs.Go(request, "test", time.Minute, func(ctx context.Context) {
		close(started)
		select {
		case <-ctx.Done():
			finished <- ctx.Err()
		case <-time.After(100 * time.Millisecond):
			assert.Equal(t, "request-value", ctx.Value(jobsTestKey{}), "the job keeps request values for logs and traces")
			finished <- nil
		}
	}))
	<-started
	cancelRequest()

	require.NoError(t, <-finished, "closing the browser tab or a proxy timeout must not cancel the job")
}

func TestBackgroundJobs_JobHasItsOwnDeadline(t *testing.T) {
	jobs := service.NewBackgroundJobs(nil)
	type observed struct {
		deadline time.Time
		ok       bool
	}
	got := make(chan observed, 1)
	require.NoError(t, jobs.Go(context.Background(), "test", 90*time.Minute, func(ctx context.Context) {
		d, ok := ctx.Deadline()
		got <- observed{deadline: d, ok: ok}
	}))
	o := <-got
	require.True(t, o.ok, "a job must be bounded")
	assert.WithinDuration(t, time.Now().Add(90*time.Minute), o.deadline, 5*time.Second)
}

func TestBackgroundJobs_ShutdownCancelsAndWaitsForFinalisation(t *testing.T) {
	jobs := service.NewBackgroundJobs(nil)
	var finalised atomic.Bool
	started := make(chan struct{})
	require.NoError(t, jobs.Go(context.Background(), "test", time.Hour, func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		time.Sleep(20 * time.Millisecond) // compensation writes
		finalised.Store(true)
	}))
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, jobs.Shutdown(ctx))
	assert.True(t, finalised.Load(), "shutdown must wait for a cancelled job to record its outcome")

	err := jobs.Go(context.Background(), "late", time.Hour, func(context.Context) {
		t.Error("no job may start once shutdown has begun")
	})
	require.ErrorIs(t, err, service.ErrJobsShuttingDown)
}

func TestBackgroundJobs_ShutdownGivesUpAtItsDeadline(t *testing.T) {
	jobs := service.NewBackgroundJobs(nil)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	started := make(chan struct{})
	require.NoError(t, jobs.Go(context.Background(), "stuck", time.Hour, func(context.Context) {
		close(started)
		<-release
	}))
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, jobs.Shutdown(ctx), context.DeadlineExceeded)
}

func TestBackgroundJobs_PanickingJobDoesNotTakeThePanelDown(t *testing.T) {
	jobs := service.NewBackgroundJobs(nil)
	require.NoError(t, jobs.Go(context.Background(), "boom", time.Minute, func(context.Context) {
		panic("job bug")
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, jobs.Shutdown(ctx), "a panicked job must still be accounted as finished")
}
