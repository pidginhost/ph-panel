package index

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

func TestNewPipeline_RejectsMissingPool(t *testing.T) {
	_, err := NewPipeline(PipelineConfig{NodeDialer: stubNodeDialer{}})
	require.ErrorContains(t, err, "pool is nil")
}

func TestNewPipeline_RejectsMissingNodeDialer(t *testing.T) {
	_, err := NewPipeline(PipelineConfig{Pool: &pgxpool.Pool{}})
	require.ErrorContains(t, err, "node dialer is nil")
}

func TestNewPipeline_DefaultsSnapshotOptions(t *testing.T) {
	p, err := NewPipeline(PipelineConfig{
		Pool:       &pgxpool.Pool{},
		NodeDialer: stubNodeDialer{},
	})
	require.NoError(t, err)
	require.Equal(t, 5*time.Second, p.cfg.SnapshotPollInterval)
	require.Equal(t, 4, p.cfg.SnapshotConcurrency)
	require.Equal(t, 4, p.snapshotter.concurrency)
}

func TestNewPipeline_ExplicitZeroSettleWindow(t *testing.T) {
	p, err := NewPipeline(PipelineConfig{
		Pool:                  &pgxpool.Pool{},
		NodeDialer:            stubNodeDialer{},
		TailerSettleWindow:    0,
		TailerSettleWindowSet: true,
		SnapshotPollInterval:  5 * time.Second,
		SnapshotConcurrency:   4,
	})
	require.NoError(t, err)
	require.Equal(t, time.Duration(0), p.tailer.settleWindow)
}

func TestNewPipeline_RejectsInvalidSnapshotOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  PipelineConfig
		want string
	}{
		{
			name: "poll too low",
			cfg: PipelineConfig{
				SnapshotPollInterval: 500 * time.Millisecond,
			},
			want: "snapshot poll interval",
		},
		{
			name: "poll too high",
			cfg: PipelineConfig{
				SnapshotPollInterval: 6 * time.Minute,
			},
			want: "snapshot poll interval",
		},
		{
			name: "concurrency too low",
			cfg: PipelineConfig{
				SnapshotConcurrency: -1,
			},
			want: "snapshot concurrency",
		},
		{
			name: "concurrency too high",
			cfg: PipelineConfig{
				SnapshotConcurrency: 17,
			},
			want: "snapshot concurrency",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.cfg
			cfg.Pool = &pgxpool.Pool{}
			cfg.NodeDialer = stubNodeDialer{}
			_, err := NewPipeline(cfg)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestNewPipeline_RejectsInvalidTailerOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		cfg  PipelineConfig
		want string
	}{
		{
			name: "negative poll",
			cfg: PipelineConfig{
				TailerPollInterval: -time.Second,
			},
			want: "poll interval",
		},
		{
			name: "negative settle",
			cfg: PipelineConfig{
				TailerSettleWindow: -time.Millisecond,
			},
			want: "settle window",
		},
		{
			name: "negative batch",
			cfg: PipelineConfig{
				TailerBatchSize: -1,
			},
			want: "batch size",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.cfg
			cfg.Pool = &pgxpool.Pool{}
			cfg.NodeDialer = stubNodeDialer{}
			_, err := NewPipeline(cfg)
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestPipelineRunSecondCallReturnsLifecycleDone(t *testing.T) {
	done := make(chan struct{})
	p := &Pipeline{started: true, doneCh: done}

	got := p.Run(t.Context())
	select {
	case <-got:
		t.Fatal("second Run returned a closed lifecycle channel")
	default:
	}

	close(done)
	select {
	case <-got:
	case <-time.After(time.Second):
		t.Fatal("second Run did not return the active lifecycle channel")
	}
}

func TestPipelineShutdownBeforeRunDoesNotSuppressLaterCancel(t *testing.T) {
	p := &Pipeline{}
	require.NoError(t, p.Shutdown(t.Context()))

	done := make(chan struct{})
	cancelCalled := false
	p.mu.Lock()
	p.cancel = func() {
		cancelCalled = true
		close(done)
	}
	p.doneCh = done
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	require.NoError(t, p.Shutdown(ctx))
	require.True(t, cancelCalled)
}

// stubNodeDialer is a placeholder NodeDialer for unit-only pipeline
// tests; full snapshotter behaviour is covered by the existing
// snapshot_test.go suite.
type stubNodeDialer struct{}

func (stubNodeDialer) Dial(_ context.Context, _ uuid.UUID) (*agentclient.Client, error) {
	return nil, errors.New("stub: dial not implemented")
}
