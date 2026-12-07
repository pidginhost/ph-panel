package metrics

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	pkgmetrics "github.com/pidginhost/ph-panel/pkg/metrics"
)

// ListenerConfig configures the webmail-process metrics HTTP
// listener.
type ListenerConfig struct {
	Addr            string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration
	ShutdownTimeout time.Duration
}

// DefaultListenerConfig returns the production defaults. Addr is
// the only field a caller usually sets; the timeouts mirror the
// HTTP server in apps/webmail/cmd/server/main.go.
func DefaultListenerConfig(addr string) ListenerConfig {
	return ListenerConfig{
		Addr:            addr,
		ReadTimeout:     5 * time.Second,
		WriteTimeout:    10 * time.Second,
		ShutdownTimeout: 15 * time.Second,
	}
}

// Listener bundles the metrics http.Server with a Run/Shutdown
// lifecycle. The webmail process constructs one when
// `WEBMAIL_METRICS_LISTEN` is non-empty and joins shutdown with
// the main HTTP server.
type Listener struct {
	srv             *http.Server
	shutdownTimeout time.Duration

	mu      sync.Mutex
	cancel  context.CancelFunc
	running bool
}

// NewListener constructs the metrics listener. Returns an error if
// the address is empty; the config layer decides when an empty
// WEBMAIL_METRICS_LISTEN is allowed.
func NewListener(cfg ListenerConfig) (*Listener, error) {
	addr := strings.TrimSpace(cfg.Addr)
	if addr == "" {
		return nil, errors.New("metrics: empty listen address")
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", pkgmetrics.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}
	return &Listener{
		srv:             srv,
		shutdownTimeout: cfg.ShutdownTimeout,
	}, nil
}

// Run starts the listener and blocks until Shutdown is invoked or
// the underlying server errors. The returned error is nil when the
// listener was shut down cleanly.
func (l *Listener) Run(ctx context.Context) error {
	if l == nil || l.srv == nil {
		return errors.New("metrics: listener not constructed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	if !l.setRunning(cancel) {
		cancel()
		return errors.New("metrics: listener already running")
	}
	defer l.clearRunning()

	done := make(chan error, 1)
	go func() {
		err := l.srv.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		done <- err
	}()

	select {
	case err := <-done:
		cancel()
		return err
	case <-runCtx.Done():
	}

	timeout := l.shutdownTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	shutdownCtx, sc := context.WithTimeout(context.Background(), timeout)
	defer sc()
	if err := l.srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("metrics: shutdown: %w", err)
	}
	select {
	case err := <-done:
		return err
	case <-shutdownCtx.Done():
		return fmt.Errorf("metrics: wait for shutdown: %w", shutdownCtx.Err())
	}
}

// Shutdown cancels Run's context. Run returns shortly after.
func (l *Listener) Shutdown() {
	if l == nil {
		return
	}
	l.mu.Lock()
	cancel := l.cancel
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (l *Listener) setRunning(cancel context.CancelFunc) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running {
		return false
	}
	l.running = true
	l.cancel = cancel
	return true
}

func (l *Listener) clearRunning() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cancel = nil
	l.running = false
}
