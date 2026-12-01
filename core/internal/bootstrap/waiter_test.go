package bootstrap

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type recordingHandshake struct {
	mu       sync.Mutex
	attempts map[uuid.UUID][]string
	failures int
	done     chan uuid.UUID
}

// bootstrap records an attempt the way the real dialer makes one: never on
// a canceled context.
func (r *recordingHandshake) bootstrap(ctx context.Context, nodeID uuid.UUID, token string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	r.attempts[nodeID] = append(r.attempts[nodeID], token)
	if len(r.attempts[nodeID]) <= r.failures {
		return errors.New("agent not reachable")
	}
	r.done <- nodeID
	return nil
}

func (r *recordingHandshake) tokens(nodeID uuid.UUID) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.attempts[nodeID]...)
}

func newRecordingHandshake(failures int) *recordingHandshake {
	return &recordingHandshake{attempts: make(map[uuid.UUID][]string), failures: failures, done: make(chan uuid.UUID, 4)}
}

// The handshake is retried until the agent answers, then stops.
func TestWaiterRetriesUntilTheAgentAnswers(t *testing.T) {
	h := newRecordingHandshake(2)
	w := NewWaiter(h.bootstrap, time.Millisecond, slog.New(slog.DiscardHandler))
	defer w.Stop()
	node := uuid.New()

	w.Watch(node, "token", time.Now().Add(time.Minute))
	select {
	case got := <-h.done:
		if got != node {
			t.Fatalf("bootstrapped %s, want %s", got, node)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter never completed the handshake")
	}
	time.Sleep(20 * time.Millisecond)
	if got := len(h.tokens(node)); got != 3 {
		t.Fatalf("attempts = %d, want 3: a completed node must not be dialed again", got)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.watches) != 0 {
		t.Fatalf("a finished watch was kept: %v", w.watches)
	}
}

// A newer install command replaces the older token; an expired token is not
// retried.
func TestWaiterFollowsTheLatestTokenUntilExpiry(t *testing.T) {
	h := newRecordingHandshake(1 << 30)
	w := NewWaiter(h.bootstrap, time.Millisecond, slog.New(slog.DiscardHandler))
	defer w.Stop()
	node := uuid.New()

	w.Watch(node, "old", time.Now().Add(time.Minute))
	w.Watch(node, "new", time.Now().Add(30*time.Millisecond))
	time.Sleep(100 * time.Millisecond)
	tokens := h.tokens(node)
	if len(tokens) == 0 || tokens[len(tokens)-1] != "new" {
		t.Fatalf("tokens = %v, want the newest token last", tokens)
	}
	settled := len(tokens)
	time.Sleep(50 * time.Millisecond)
	if got := h.tokens(node); len(got) != settled {
		t.Fatalf("attempts after expiry: %d -> %d", settled, len(got))
	}
	for _, tok := range h.tokens(node)[1:] {
		if tok == "old" {
			t.Fatalf("a replaced token was retried: %v", h.tokens(node))
		}
	}
}

func TestWaiterStop(t *testing.T) {
	h := newRecordingHandshake(1 << 30)
	w := NewWaiter(h.bootstrap, time.Millisecond, slog.New(slog.DiscardHandler))
	node := uuid.New()
	w.Watch(node, "token", time.Now().Add(time.Minute))
	time.Sleep(10 * time.Millisecond)
	w.Stop()
	settled := len(h.tokens(node))
	time.Sleep(20 * time.Millisecond)
	if got := len(h.tokens(node)); got != settled {
		t.Fatalf("attempts after Stop: %d -> %d", settled, got)
	}
	w.Watch(node, "late", time.Now().Add(time.Minute))
	time.Sleep(10 * time.Millisecond)
	if got := len(h.tokens(node)); got != settled {
		t.Fatal("a stopped waiter started a new watch")
	}
}

// Replacing a command must not cancel Finalize or its panel-side write,
// and the replacement cannot start until that attempt returns.
func TestWaiterReplacementDrainsTheActiveHandshake(t *testing.T) {
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	latest := make(chan string, 2)
	otherDone := make(chan struct{})
	node, other := uuid.New(), uuid.New()
	w := NewWaiter(func(ctx context.Context, id uuid.UUID, token string) error {
		if id == other {
			close(otherDone)
			return nil
		}
		if token == "old" {
			started <- ctx
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		latest <- token
		return nil
	}, time.Hour, slog.New(slog.DiscardHandler))
	t.Cleanup(w.Stop)
	w.Watch(node, "old", time.Now().Add(time.Minute))
	var active context.Context
	select {
	case active = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the old handshake never started")
	}
	w.Watch(node, "superseded", time.Now().Add(time.Minute))
	w.Watch(node, "latest", time.Now().Add(time.Minute))
	require.NoError(t, active.Err(), "a replacement canceled an in-flight handshake")

	// An unrelated node must not wait for this node's handshake.
	w.Watch(other, "other", time.Now().Add(time.Minute))
	select {
	case <-otherDone:
	case <-time.After(5 * time.Second):
		t.Fatal("an unrelated node was blocked")
	}
	select {
	case token := <-latest:
		t.Fatalf("replacement %q overlapped the old handshake", token)
	default:
	}
	close(release)
	select {
	case token := <-latest:
		require.Equal(t, "latest", token, "only the newest queued command should run")
	case <-time.After(5 * time.Second):
		t.Fatal("the replacement was lost after the old handshake succeeded")
	}
	w.Stop()
	require.Empty(t, latest, "a superseded command also ran")
}

func TestWaiterStopCancelsActiveHandshake(t *testing.T) {
	started := make(chan context.Context, 1)
	w := NewWaiter(func(ctx context.Context, _ uuid.UUID, _ string) error {
		started <- ctx
		<-ctx.Done()
		return ctx.Err()
	}, time.Hour, slog.New(slog.DiscardHandler))
	t.Cleanup(w.Stop)
	w.Watch(uuid.New(), "token", time.Now().Add(time.Minute))
	select {
	case ctx := <-started:
		w.Stop()
		require.ErrorIs(t, ctx.Err(), context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the handshake never started")
	}
}

func TestWaiterNeverLogsHandshakeErrorText(t *testing.T) {
	const token = "plaintext-install-token"
	for _, expire := range []bool{false, true} {
		t.Run(map[bool]string{false: "retry", true: "expiry"}[expire], func(t *testing.T) {
			var log bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
			attempts := 0
			w := NewWaiter(func(ctx context.Context, _ uuid.UUID, _ string) error {
				attempts++
				if expire {
					<-ctx.Done()
				} else if attempts > 1 {
					return nil
				}
				return status.Error(codes.Unauthenticated, "agent echoed "+token)
			}, time.Millisecond, logger)
			t.Cleanup(w.Stop)
			expiresAt := time.Now().Add(time.Minute)
			if expire {
				expiresAt = time.Now().Add(time.Second)
			}
			w.Watch(uuid.New(), token, expiresAt)
			require.Eventually(t, func() bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				return len(w.watches) == 0
			}, 5*time.Second, time.Millisecond)
			w.Stop()
			require.Positive(t, attempts, "the error path was never reached")
			assert.NotContains(t, log.String(), token)
			if expire {
				assert.Contains(t, log.String(), "expired")
			} else {
				assert.Contains(t, log.String(), "not ready")
				assert.Contains(t, log.String(), "code=Unauthenticated")
			}
		})
	}
}
