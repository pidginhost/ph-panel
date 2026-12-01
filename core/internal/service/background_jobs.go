package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// AccountMigrationJobTimeout bounds one account migration: a node move (a
// source snapshot plus a full restore on the destination) or a move of the
// account's databases onto a database cluster.
const AccountMigrationJobTimeout = 12 * time.Hour

// ErrJobsShuttingDown is returned by Go once Shutdown has begun.
var ErrJobsShuttingDown = errors.New("background jobs: panel is shutting down")

// BackgroundJobs runs work that must outlive the HTTP request that asked for
// it. A restore or migration takes far longer than a reverse proxy keeps a
// request open, and a closed tab or proxy timeout cancels the request
// context; tying the work to it would stop the job halfway and leave the
// tenant suspended.
type BackgroundJobs struct {
	root   context.Context
	cancel context.CancelFunc
	logger *slog.Logger

	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
}

func NewBackgroundJobs(logger *slog.Logger) *BackgroundJobs {
	if logger == nil {
		logger = slog.Default()
	}
	root, cancel := context.WithCancel(context.Background())
	return &BackgroundJobs{root: root, cancel: cancel, logger: logger}
}

// Go runs fn in its own goroutine. The job context keeps parent's values,
// so logs and traces still carry the request, but not its cancellation. It
// ends after timeout or when Shutdown begins. fn owns recording its outcome;
// a panic is logged and does not take the process down.
func (j *BackgroundJobs) Go(parent context.Context, name string, timeout time.Duration, fn func(ctx context.Context)) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return ErrJobsShuttingDown
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
	stop := context.AfterFunc(j.root, cancel)
	j.running.Go(func() {
		defer cancel()
		defer stop()
		defer func() {
			if r := recover(); r != nil {
				j.logger.ErrorContext(ctx, "background job panicked", "job", name, "panic", r)
			}
		}()
		fn(ctx)
	})
	return nil
}

// Shutdown refuses new jobs, cancels the running ones, and waits for them to
// record their outcome, or for ctx to end.
func (j *BackgroundJobs) Shutdown(ctx context.Context) error {
	j.mu.Lock()
	j.closed = true
	j.mu.Unlock()
	j.cancel()

	done := make(chan struct{})
	go func() {
		j.running.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("background jobs: wait for running jobs: %w", ctx.Err())
	}
}
