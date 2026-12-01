package bootstrap

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/status"
)

// waiterAttemptTimeout bounds one handshake attempt, like the operator's
// RunBootstrap call.
const waiterAttemptTimeout = 30 * time.Second

// Waiter completes the handshake for nodes an install command was issued
// for. The agent only answers once the operator has run the command on the
// node, so the handshake is retried until it succeeds or the command's token
// expires. Tokens live in memory only: after a panel restart the operator
// runs the handshake with the token from the command.
type Waiter struct {
	bootstrap func(context.Context, uuid.UUID, string) error
	interval  time.Duration
	logger    *slog.Logger
	ctx       context.Context
	cancel    context.CancelFunc

	mu      sync.Mutex
	stopped bool
	watches map[uuid.UUID]*watch
	wg      sync.WaitGroup
}

type installCommand struct {
	token     string
	expiresAt time.Time
}

type watch struct {
	command *installCommand // guarded by Waiter.mu
	changed chan struct{}
}

// NewWaiter retries bootstrap every interval.
func NewWaiter(bootstrap func(context.Context, uuid.UUID, string) error, interval time.Duration, logger *slog.Logger) *Waiter {
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Waiter{
		bootstrap: bootstrap,
		interval:  interval,
		logger:    logger,
		ctx:       ctx,
		cancel:    cancel,
		watches:   make(map[uuid.UUID]*watch),
	}
}

// Watch retries the handshake for nodeID with token until it succeeds or
// expiresAt passes. Only the newest command is retried, but an active attempt
// must finish first: canceling after Finalize can strand the agent with a
// certificate the panel never recorded.
func (w *Waiter) Watch(nodeID uuid.UUID, token string, expiresAt time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	command := &installCommand{token: token, expiresAt: expiresAt}
	if current := w.watches[nodeID]; current != nil {
		current.command = command
		select {
		case current.changed <- struct{}{}:
		default:
		}
		return
	}
	current := &watch{command: command, changed: make(chan struct{}, 1)}
	w.watches[nodeID] = current
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		w.run(nodeID, current)
	}()
}

func (w *Waiter) run(nodeID uuid.UUID, current *watch) {
	for attempt := 1; ; attempt++ {
		w.mu.Lock()
		command := current.command
		select {
		case <-current.changed:
		default:
		}
		expired := !time.Now().Before(command.expiresAt)
		if w.stopped || expired {
			delete(w.watches, nodeID)
			stopped := w.stopped
			w.mu.Unlock()
			if expired && !stopped {
				w.logger.Warn("bootstrap: install command expired before the node answered", "node_id", nodeID)
			}
			return
		}
		w.mu.Unlock()

		deadline := time.Now().Add(waiterAttemptTimeout)
		if command.expiresAt.Before(deadline) {
			deadline = command.expiresAt
		}
		attemptCtx, cancel := context.WithDeadline(w.ctx, deadline)
		err := w.bootstrap(attemptCtx, nodeID, command.token)
		cancel()

		w.mu.Lock()
		// A successful older handshake must not drop a command issued while
		// it was running. Keep one worker per node through the handoff.
		if current.command != command && !w.stopped {
			w.mu.Unlock()
			continue
		}
		if err == nil || w.stopped {
			delete(w.watches, nodeID)
			w.mu.Unlock()
			if err == nil {
				w.logger.Info("bootstrap: install command node registered", "node_id", nodeID, "attempt", attempt)
			}
			return
		}
		w.mu.Unlock()

		// Remote error text can echo the plaintext token. Log only the gRPC
		// code; failures are expected until the operator runs the command.
		w.logger.Debug("bootstrap: install command node not ready", "node_id", nodeID, "attempt", attempt, "code", status.Code(err).String())
		timer := time.NewTimer(min(w.interval, time.Until(command.expiresAt)))
		select {
		case <-w.ctx.Done():
		case <-current.changed:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// Stop cancels every watch and waits for them to return.
func (w *Waiter) Stop() {
	w.mu.Lock()
	w.stopped = true
	w.cancel()
	w.mu.Unlock()
	w.wg.Wait()
}
