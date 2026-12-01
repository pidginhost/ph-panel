package index

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PipelineConfig bundles every dependency the index pipeline needs.
// The C6 lifecycle wiring in cmd/server/main.go fills this struct
// from agent-locality config.
type PipelineConfig struct {
	Pool   *pgxpool.Pool
	Logger *slog.Logger

	NodeDialer NodeDialer

	TailerPollInterval time.Duration
	TailerSettleWindow time.Duration
	// TailerSettleWindowSet lets production config pass an explicit
	// zero settle window without losing it to the "use defaults"
	// sentinel used by the other fields.
	TailerSettleWindowSet bool
	TailerBatchSize       int
	TailerHolder          string

	SnapshotPollInterval time.Duration
	SnapshotConcurrency  int

	// DropCounter is the optional metrics hook fired on permanent
	// tailer drops. C5 wires this to the Prometheus
	// `webmail_composer_index_drops_total` counter.
	DropCounter func(reason string)
}

// Pipeline bundles the tailer + snapshotter together so cmd/server
// owns one lifecycle handle. The pipeline is constructed once at
// boot under agent locality; panel locality skips construction
// entirely.
type Pipeline struct {
	cfg         PipelineConfig
	consumer    *Consumer
	tailer      *Tailer
	snapshotter *Snapshotter

	// mu guards Run / Shutdown lifecycle.
	mu      sync.Mutex
	cancel  context.CancelFunc
	doneCh  chan struct{}
	started bool
}

const (
	defaultSnapshotPollInterval = 5 * time.Second
	minSnapshotPollInterval     = time.Second
	maxSnapshotPollInterval     = 5 * time.Minute

	defaultSnapshotConcurrency = 4
	minSnapshotConcurrency     = 1
	maxSnapshotConcurrency     = 16
)

// NewPipeline constructs the composer-index pipeline. Returns an
// error if any required dependency is missing.
func NewPipeline(cfg PipelineConfig) (*Pipeline, error) {
	if cfg.Pool == nil {
		return nil, errors.New("index: pipeline pool is nil")
	}
	if cfg.NodeDialer == nil {
		return nil, errors.New("index: pipeline node dialer is nil")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.SnapshotPollInterval == 0 {
		cfg.SnapshotPollInterval = defaultSnapshotPollInterval
	}
	if cfg.SnapshotPollInterval < minSnapshotPollInterval || cfg.SnapshotPollInterval > maxSnapshotPollInterval {
		return nil, fmt.Errorf("index: snapshot poll interval %s out of [1s, 5m]", cfg.SnapshotPollInterval)
	}
	if cfg.SnapshotConcurrency == 0 {
		cfg.SnapshotConcurrency = defaultSnapshotConcurrency
	}
	if cfg.SnapshotConcurrency < minSnapshotConcurrency || cfg.SnapshotConcurrency > maxSnapshotConcurrency {
		return nil, fmt.Errorf("index: snapshot concurrency %d out of [1, 16]", cfg.SnapshotConcurrency)
	}

	resolver, err := NewPGAccountResolver(cfg.Pool)
	if err != nil {
		return nil, err
	}
	lookup, err := NewPGAccountLookup(cfg.Pool)
	if err != nil {
		return nil, err
	}

	consumer := New(NewPGStore(cfg.Pool), resolver, cfg.Logger)

	tailerOpts := []TailerOption{
		WithTailerLogger(cfg.Logger),
	}
	if cfg.TailerPollInterval != 0 {
		tailerOpts = append(tailerOpts, WithPollInterval(cfg.TailerPollInterval))
	}
	if cfg.TailerSettleWindow != 0 || cfg.TailerSettleWindowSet {
		tailerOpts = append(tailerOpts, WithSettleWindow(cfg.TailerSettleWindow))
	}
	if cfg.TailerBatchSize != 0 {
		tailerOpts = append(tailerOpts, WithBatchSize(cfg.TailerBatchSize))
	}
	if cfg.TailerHolder != "" {
		tailerOpts = append(tailerOpts, WithHolder(cfg.TailerHolder))
	}
	if cfg.DropCounter != nil {
		tailerOpts = append(tailerOpts, WithDropCounter(cfg.DropCounter))
	}

	tailer, err := NewTailer(cfg.Pool, consumer, tailerOpts...)
	if err != nil {
		return nil, err
	}

	dialFn := SnapshotClientFactory(func(ctx context.Context, nodeID uuid.UUID) (SnapshotClient, error) {
		return NewGRPCSnapshotClient(nodeID, cfg.NodeDialer)
	})
	snapshotter := NewSnapshotter(NewPGStore(cfg.Pool), lookup, dialFn, cfg.Logger)
	snapshotter.concurrency = cfg.SnapshotConcurrency

	return &Pipeline{
		cfg:         cfg,
		consumer:    consumer,
		tailer:      tailer,
		snapshotter: snapshotter,
	}, nil
}

// Run launches the tailer + snapshotter goroutines. The returned
// channel closes after both goroutines exit. Each goroutine logs
// its lifecycle; transient errors are logged but never bubble up
// to the caller.
//
// Calling Run twice returns the original lifecycle channel without
// starting new goroutines.
func (p *Pipeline) Run(ctx context.Context) <-chan struct{} {
	p.mu.Lock()
	if p.started {
		doneCh := p.doneCh
		p.mu.Unlock()
		if doneCh == nil {
			closed := make(chan struct{})
			close(closed)
			return closed
		}
		return doneCh
	}
	p.started = true
	runCtx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.doneCh = make(chan struct{})
	p.mu.Unlock()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := p.tailer.Run(runCtx); err != nil && !errors.Is(err, context.Canceled) {
			p.cfg.Logger.Warn("webmail index tailer exited", "err", err.Error())
		}
	}()
	go func() {
		defer wg.Done()
		if err := p.snapshotter.Run(runCtx, p.cfg.SnapshotPollInterval); err != nil && !errors.Is(err, context.Canceled) {
			p.cfg.Logger.Warn("webmail snapshotter exited", "err", err.Error())
		}
	}()

	go func() {
		wg.Wait()
		close(p.doneCh)
	}()

	return p.doneCh
}

// Shutdown cancels the pipeline's internal context and waits up to
// the supplied deadline for the goroutines to exit. Idempotent.
// Returns an error only if the goroutines do not exit before the
// caller's context is cancelled.
func (p *Pipeline) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	cancel := p.cancel
	doneCh := p.doneCh
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if doneCh == nil {
		return nil
	}
	select {
	case <-doneCh:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Snapshotter exposes the underlying snapshotter so the admin RPC
// can call RequestResync. The handler does not own the lifecycle;
// the pipeline does.
func (p *Pipeline) Snapshotter() *Snapshotter { return p.snapshotter }
