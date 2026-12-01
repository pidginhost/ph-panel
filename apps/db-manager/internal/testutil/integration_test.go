package testutil

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type serviceResult struct {
	fatal string
	skip  string
}

func (*serviceResult) Helper() {}
func (r *serviceResult) Fatalf(format string, args ...any) {
	r.fatal = fmt.Sprintf(format, args...)
}
func (r *serviceResult) Skipf(format string, args ...any) {
	r.skip = fmt.Sprintf(format, args...)
}

func TestRequireService(t *testing.T) {
	for _, tc := range []struct {
		name     string
		required string
		err      error
		fatal    string
		skip     string
	}{
		{name: "optional available"},
		{name: "required available", required: "1"},
		{name: "optional unavailable", err: errors.New("connection lost"), skip: "mysql not available: connection lost"},
		{name: "required unavailable", required: "1", err: errors.New("connection lost"), fatal: "mysql not available: connection lost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PHPANEL_INTEGRATION", tc.required)
			var result serviceResult
			RequireService(&result, "mysql", tc.err)
			require.Equal(t, tc.fatal, result.fatal)
			require.Equal(t, tc.skip, result.skip)
		})
	}
}

func TestWaitForServiceRetriesUntilReady(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	calls := 0
	err := WaitForService(ctx, time.Millisecond, func(attempt context.Context) error {
		deadline, bounded := attempt.Deadline()
		require.True(t, bounded, "each connection attempt must have a deadline")
		require.False(t, deadline.After(time.Now().Add(5*time.Second)), "an attempt must not inherit the full startup budget")
		calls++
		if calls == 1 {
			return errors.New("starting")
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 2, calls)
}

func TestWaitForServiceCancelsBlockedConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := WaitForService(ctx, time.Hour, func(attempt context.Context) error {
		cancel()
		<-attempt.Done()
		return attempt.Err()
	})
	require.ErrorIs(t, err, context.Canceled)
}

func TestWaitForServiceDeadlineInterruptsConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err := WaitForService(ctx, time.Hour, func(attempt context.Context) error {
		<-attempt.Done()
		return attempt.Err()
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestWaitForServiceRetainsLastConnectionError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := WaitForService(ctx, time.Hour, func(context.Context) error {
		cancel()
		return errors.New("authentication failed")
	})
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, "authentication failed")
}

func TestWaitForServiceStopsBeforeRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := WaitForService(ctx, time.Hour, func(context.Context) error {
		t.Fatal("a canceled wait must not open another connection")
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
}
