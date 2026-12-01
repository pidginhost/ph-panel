package indexsync

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHistogram_PercentileLandsInsideBucketViaInterpolation(t *testing.T) {
	t.Parallel()
	// All ten samples fall inside (250 ms, 500 ms]. P50 -> the
	// midpoint of that bucket = 375 ms. Linear interpolation:
	// prevBound=250ms, span=250ms, frac=(0.5*10 - 0)/10 = 0.5,
	// answer = 250ms + 0.5 * 250ms = 375ms.
	h := NewHistogram(defaultBuckets)
	for i := 0; i < 10; i++ {
		h.Observe(300 * time.Millisecond) // any value in (250, 500] works
	}
	got := h.Percentile(0.5)
	require.Equal(t, 375*time.Millisecond, got, "P50 should land mid-bucket")
}

func TestHistogram_PercentileBoundaryAtBucketTop(t *testing.T) {
	t.Parallel()
	// 100 samples, all in (5 ms, 10 ms]. P100 must land on the
	// bucket's upper bound (interpolation frac = 1.0).
	h := NewHistogram(defaultBuckets)
	for i := 0; i < 100; i++ {
		h.Observe(6 * time.Millisecond)
	}
	require.Equal(t, 10*time.Millisecond, h.Percentile(1.0))
}

func TestHistogram_PercentileEmpty(t *testing.T) {
	t.Parallel()
	h := NewHistogram(defaultBuckets)
	require.Equal(t, time.Duration(0), h.Percentile(0.5))
}

func TestHistogram_PercentileSpansMultipleBuckets(t *testing.T) {
	t.Parallel()
	// 90 samples <= 5 ms, 10 samples in (10ms, 25ms].
	// Cumulative at 5ms = 90, at 10ms = 90, at 25ms = 100.
	// P50: target = 50, lands in (0, 5ms]. prevCount=0,
	// inBucket=90, frac=50/90=0.5556, bound=5ms, span=5ms.
	// result = 0 + 0.5556 * 5ms = 2_777_777 ns ~ 2.778ms.
	h := NewHistogram(defaultBuckets)
	for i := 0; i < 90; i++ {
		h.Observe(2 * time.Millisecond)
	}
	for i := 0; i < 10; i++ {
		h.Observe(15 * time.Millisecond)
	}
	got := h.Percentile(0.5)
	frac := 50.0 / 90.0
	want := time.Duration(float64(5*time.Millisecond) * frac)
	// Allow a small rounding tolerance because the math goes through
	// float64.
	assert.InDelta(t, want.Nanoseconds(), got.Nanoseconds(), 100)

	// P95: target = 95, lands in (10ms, 25ms]. prevCount=90,
	// inBucket=10, frac=(95-90)/10=0.5, bound=25ms, prev=10ms,
	// span=15ms. result = 10ms + 0.5*15ms = 17.5ms. The float64
	// path through Percentile can drift by sub-microsecond units;
	// require ~1us tolerance which is well below the budget grain.
	assert.InDelta(t, (17500 * time.Microsecond).Nanoseconds(), h.Percentile(0.95).Nanoseconds(), 1000)
}

func TestHistogram_PercentileOverInfBucketReportsLargestFinite(t *testing.T) {
	t.Parallel()
	h := NewHistogram(defaultBuckets)
	// All ten samples spill past the 10s bound.
	for i := 0; i < 10; i++ {
		h.Observe(30 * time.Second)
	}
	require.Equal(t, 10*time.Second, h.Percentile(0.99))
}

func TestHistogram_PercentileRejectsZeroOrNegative(t *testing.T) {
	t.Parallel()
	h := NewHistogram(defaultBuckets)
	h.Observe(time.Millisecond)
	for _, p := range []float64{0, -0.5, 1.01} {
		require.Panics(t, func() { h.Percentile(p) })
	}
}

func TestHistogram_DumpExpositionFormat(t *testing.T) {
	t.Parallel()
	h := NewHistogram([]time.Duration{
		5 * time.Millisecond,
		10 * time.Millisecond,
		100 * time.Millisecond,
	})
	h.Observe(3 * time.Millisecond)
	h.Observe(7 * time.Millisecond)
	h.Observe(500 * time.Millisecond) // +Inf

	var buf bytes.Buffer
	require.NoError(t, h.Dump(&buf, "webmail_index_sync_lag_seconds",
		"end-to-end webmail index sync lag",
		map[string]string{"scenario": "sync-lag", "run": "1"},
	))
	got := buf.String()

	requiredLines := []string{
		"# HELP webmail_index_sync_lag_seconds end-to-end webmail index sync lag",
		"# TYPE webmail_index_sync_lag_seconds histogram",
		`webmail_index_sync_lag_seconds_bucket{le="0.005",run="1",scenario="sync-lag"} 1`,
		`webmail_index_sync_lag_seconds_bucket{le="0.01",run="1",scenario="sync-lag"} 2`,
		`webmail_index_sync_lag_seconds_bucket{le="0.1",run="1",scenario="sync-lag"} 2`,
		`webmail_index_sync_lag_seconds_bucket{le="+Inf",run="1",scenario="sync-lag"} 3`,
		`webmail_index_sync_lag_seconds_count{run="1",scenario="sync-lag"} 3`,
	}
	for _, want := range requiredLines {
		assert.Contains(t, got, want, "missing exposition line: %q", want)
	}
	// _sum is observed-time sum in seconds, deterministic to two
	// decimals: 0.003 + 0.007 + 0.500 = 0.510.
	assert.Regexp(t, `webmail_index_sync_lag_seconds_sum\{run="1",scenario="sync-lag"\} 0\.51\b`, got)
}

func TestHistogram_DumpRejectsEmptyMetricName(t *testing.T) {
	t.Parallel()
	h := NewHistogram(defaultBuckets)
	require.Error(t, h.Dump(&bytes.Buffer{}, "", "no name", nil))
}

func TestHistogram_DumpStableLabelOrdering(t *testing.T) {
	t.Parallel()
	// Label keys are sorted alphabetically; bucket lines carry the
	// `le` selector at its sorted position. Run twice and confirm
	// byte-equal output so a CI diff cannot flake on map ordering.
	h := NewHistogram([]time.Duration{10 * time.Millisecond})
	h.Observe(5 * time.Millisecond)
	labels := map[string]string{"zeta": "z", "alpha": "a", "mike": "m"}
	var b1, b2 bytes.Buffer
	require.NoError(t, h.Dump(&b1, "m", "h", labels))
	require.NoError(t, h.Dump(&b2, "m", "h", labels))
	require.Equal(t, b1.String(), b2.String())
	// Verify the ordering rule: alpha,le,mike,zeta on the bucket line.
	require.True(t, strings.Contains(b1.String(),
		`m_bucket{alpha="a",le="0.01",mike="m",zeta="z"} 1`),
		"label ordering must be alphabetical: %s", b1.String())
}

func TestHistogram_ConcurrentObserveIsRaceFree(t *testing.T) {
	t.Parallel()
	h := NewHistogram(defaultBuckets)
	const writers = 16
	const perWriter = 1000
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWriter; j++ {
				h.Observe(time.Duration(j%50) * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	snap := h.Snapshot()
	require.Equal(t, uint64(writers*perWriter), snap.TotalCount)
}

func TestHistogram_ObserveClampsNegativeToZero(t *testing.T) {
	t.Parallel()
	h := NewHistogram(defaultBuckets)
	h.Observe(-5 * time.Millisecond)
	snap := h.Snapshot()
	require.Equal(t, uint64(1), snap.TotalCount)
	// The negative observation lands in the smallest bucket
	// (<= 5 ms) because clamping treats it as zero.
	require.Equal(t, uint64(1), snap.BucketCounts[0])
}

func TestRoundSecondsStableMilliRounding(t *testing.T) {
	t.Parallel()
	require.Equal(t, "0.123s", roundSeconds(123*time.Millisecond))
	require.Equal(t, "5.000s", roundSeconds(5*time.Second))
	require.Equal(t, "0.001s", roundSeconds(1234*time.Microsecond))
}
