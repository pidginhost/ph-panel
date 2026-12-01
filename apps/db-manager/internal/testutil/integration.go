package testutil

import (
	"context"
	"fmt"
	"os"
	"time"
)

type serviceTest interface {
	Helper()
	Fatalf(string, ...any)
	Skipf(string, ...any)
}

// RequireService keeps an outage after the readiness check from silently
// removing integration coverage. Services remain optional for local runs.
func RequireService(t serviceTest, name string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if os.Getenv("PHPANEL_INTEGRATION") != "" {
		t.Fatalf("%s not available: %v", name, err)
		return
	}
	t.Skipf("%s not available: %v", name, err)
}

// WaitForService bounds both each connection attempt and the entire wait.
// Checking a deadline only between blocking dials does not bound startup.
func WaitForService(ctx context.Context, interval time.Duration, ping func(context.Context) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := ping(attempt)
		cancel()
		if err == nil {
			return ctx.Err()
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("waiting for service: %w (last connection error: %v)", ctx.Err(), err)
		case <-timer.C:
		}
	}
}
