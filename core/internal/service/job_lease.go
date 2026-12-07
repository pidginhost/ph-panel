package service

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/pidginhost/ph-panel/core/internal/repo"
)

const (
	// JobHeartbeatInterval is how often a running backup, restore, or
	// account migration refreshes the heartbeat on its row.
	JobHeartbeatInterval = time.Minute
	// JobStaleAfter is how long a running row may go without a heartbeat
	// before it is treated as left behind by a panel process that died.
	JobStaleAfter = 5 * time.Minute
	// finalizeTimeout bounds the bookkeeping and compensation writes that
	// run after the work itself was cancelled or failed.
	finalizeTimeout = 2 * time.Minute
)

// finalizeContext returns a context for writes that must land even when the
// caller has gone away: recording a failure, rolling back, or returning a
// tenant to service. It keeps ctx's values but not its cancellation, and is
// bounded so a dead database cannot pin the caller forever.
func finalizeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
}

// keepAlive calls beat every interval until the returned stop function is
// called or ctx ends. A beat that reports repo.ErrJobNotRunning means a sweep
// has failed the row, so the job no longer owns it: cancel is called so the
// job stops mutating state on the tenant's behalf. Any other beat error is
// logged and the next beat tries again. stop waits for the beating goroutine
// to exit, cancels any in-flight beat, and is safe to call more than once.
func keepAlive(ctx context.Context, interval time.Duration, beat func(context.Context) error, cancel context.CancelFunc, logger *slog.Logger) func() {
	if logger == nil {
		logger = slog.Default()
	}
	beatRoot, stopBeating := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-beatRoot.Done():
				return
			case <-ticker.C:
				beatCtx, beatCancel := context.WithTimeout(beatRoot, interval)
				err := beat(beatCtx)
				beatCancel()
				if beatRoot.Err() != nil {
					return
				}
				if err == nil {
					continue
				}
				if errors.Is(err, repo.ErrJobNotRunning) {
					logger.WarnContext(ctx, "job row is no longer running; stopping the job", "error", err)
					cancel()
					return
				}
				logger.WarnContext(ctx, "job heartbeat failed", "error", err)
			}
		}
	}()
	return func() {
		stopBeating()
		<-stopped
	}
}
