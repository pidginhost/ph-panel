package indexsync

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"
)

// defaultBuckets is the Prometheus histogram bucket layout the panel
// publishes under webmail_index_sync_lag_seconds. The harness pins
// the same layout so the evidence dump can be diffed against the
// production registry without column-renaming.
var defaultBuckets = []time.Duration{
	5 * time.Millisecond,
	10 * time.Millisecond,
	25 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
	1 * time.Second,
	2500 * time.Millisecond,
	5 * time.Second,
	10 * time.Second,
}

// Histogram is a Prometheus-shaped cumulative-bucket histogram on
// time.Duration observations. The implementation is safe for
// concurrent Observe calls; Percentile and Dump take a snapshot of
// the bucket counts under the same lock so a reader never sees a
// torn count.
//
// Buckets are upper-bound inclusive ("le" in Prometheus terms). The
// final +Inf bucket holds the count of samples that overran the
// largest finite bucket; Percentile treats a percentile that lands
// in +Inf as the largest finite bucket's upper bound -- anyone
// asserting a budget against that result wants the assertion to
// fail (which it does, loudly, in the harness).
type Histogram struct {
	mu       sync.Mutex
	buckets  []time.Duration
	counts   []uint64 // len(buckets)+1; last cell is +Inf
	sumNanos int64
	totalObs uint64
	totalMax time.Duration
}

// NewHistogram returns a Histogram on the supplied cumulative
// bucket bounds. The bounds must be strictly increasing and contain
// at least one finite value; the +Inf bucket is added implicitly.
// Passing nil bounds falls back to defaultBuckets so callers in
// hot paths do not have to know the layout.
func NewHistogram(bounds []time.Duration) *Histogram {
	if len(bounds) == 0 {
		bounds = defaultBuckets
	}
	copyBounds := make([]time.Duration, len(bounds))
	copy(copyBounds, bounds)
	return &Histogram{
		buckets: copyBounds,
		counts:  make([]uint64, len(copyBounds)+1),
	}
}

// Observe records one lag sample. Negative durations are clamped to
// zero -- a negative lag would mean the receiving clock ran ahead of
// the emitting clock, which the harness rules out by sharing one
// time.Now source between the fake agent and the tailer; clamping
// is defensive only.
func (h *Histogram) Observe(d time.Duration) {
	if d < 0 {
		d = 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	idx := len(h.buckets) // default to +Inf
	for i, b := range h.buckets {
		if d <= b {
			idx = i
			break
		}
	}
	h.counts[idx]++
	h.sumNanos += d.Nanoseconds()
	h.totalObs++
	if d > h.totalMax {
		h.totalMax = d
	}
}

// Snapshot returns an immutable view of the histogram state. The
// returned slices are copies so the caller can hold them across
// further Observe calls.
type Snapshot struct {
	Buckets        []time.Duration // finite bucket bounds
	BucketCounts   []uint64        // len = len(Buckets); count of observations <= each bound
	InfCount       uint64          // count in the +Inf bucket
	TotalCount     uint64
	SumSeconds     float64
	MaxObservation time.Duration
}

// Snapshot reads a coherent view of the histogram.
func (h *Histogram) Snapshot() Snapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	bounds := make([]time.Duration, len(h.buckets))
	copy(bounds, h.buckets)
	cumulative := make([]uint64, len(h.buckets))
	var running uint64
	for i := 0; i < len(h.buckets); i++ {
		running += h.counts[i]
		cumulative[i] = running
	}
	return Snapshot{
		Buckets:        bounds,
		BucketCounts:   cumulative,
		InfCount:       running + h.counts[len(h.buckets)],
		TotalCount:     h.totalObs,
		SumSeconds:     float64(h.sumNanos) / float64(time.Second),
		MaxObservation: h.totalMax,
	}
}

// Percentile returns the value at p (0 < p <= 1) computed by linear
// interpolation across the bucket that contains the rank-th
// observation. The math matches Prometheus' histogram_quantile()
// for cumulative buckets, including the rule that a percentile
// landing in the +Inf bucket is reported as the largest finite
// bucket's upper bound (Prometheus reports +Inf; the harness clamps
// so the budget assertion error message stays parseable).
//
// A histogram with zero observations returns 0.
func (h *Histogram) Percentile(p float64) time.Duration {
	if p <= 0 || p > 1 {
		panic(fmt.Sprintf("indexsync: Percentile p must be in (0, 1], got %v", p))
	}
	snap := h.Snapshot()
	if snap.TotalCount == 0 {
		return 0
	}
	target := float64(snap.TotalCount) * p
	var prevCount uint64
	var prevBound time.Duration
	for i, bound := range snap.Buckets {
		count := snap.BucketCounts[i]
		if float64(count) >= target {
			inBucket := count - prevCount
			if inBucket == 0 {
				return bound
			}
			frac := (target - float64(prevCount)) / float64(inBucket)
			if frac < 0 {
				frac = 0
			}
			if frac > 1 {
				frac = 1
			}
			span := bound - prevBound
			return prevBound + time.Duration(float64(span)*frac)
		}
		prevCount = count
		prevBound = bound
	}
	// Target lands in +Inf. Report the largest finite bound -- the
	// caller will fail the budget assertion against it; reporting
	// the literal +Inf would surface as math.Inf and lose precision
	// in the error message.
	if len(snap.Buckets) == 0 {
		return 0
	}
	return snap.Buckets[len(snap.Buckets)-1]
}

// Dump writes the histogram in Prometheus exposition format under
// the supplied metric name. The output is grafana-paste-ready: the
// HELP and TYPE comments mirror the panel's production registry,
// every bucket gets a `le="<seconds>"` label, and the `_sum` /
// `_count` lines close the histogram block.
//
// The exposition uses the conventional histogram suffix layout:
//
//	<name>_bucket{le="..."} <count>
//	<name>_sum                 <seconds>
//	<name>_count               <count>
//
// Labels passed via extraLabels are merged onto the bucket / sum /
// count rows; the harness adds {scenario="sync-lag",run="<seed>"}
// so multiple evidence runs can coexist in one Grafana scrape file.
func (h *Histogram) Dump(w io.Writer, metricName, helpText string, extraLabels map[string]string) error {
	if metricName == "" {
		return fmt.Errorf("indexsync: metric name required")
	}
	snap := h.Snapshot()
	if _, err := fmt.Fprintf(w, "# HELP %s %s\n", metricName, helpText); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "# TYPE %s histogram\n", metricName); err != nil {
		return err
	}
	labelStr := renderLabels(extraLabels, "")
	for i, bound := range snap.Buckets {
		le := strconv.FormatFloat(bound.Seconds(), 'f', -1, 64)
		full := renderLabels(extraLabels, "le="+strconv.Quote(le))
		if _, err := fmt.Fprintf(w, "%s_bucket%s %d\n", metricName, full, snap.BucketCounts[i]); err != nil {
			return err
		}
	}
	infLabels := renderLabels(extraLabels, `le="+Inf"`)
	if _, err := fmt.Fprintf(w, "%s_bucket%s %d\n", metricName, infLabels, snap.InfCount); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "%s_sum%s %s\n", metricName, labelStr, strconv.FormatFloat(snap.SumSeconds, 'f', -1, 64)); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "%s_count%s %d\n", metricName, labelStr, snap.TotalCount); err != nil {
		return err
	}
	return nil
}

// renderLabels renders a Prometheus label set with stable
// alphabetical ordering so the dump is deterministic across runs.
// Pass extraInline=`le="..."` to merge a single bucket-specific
// label; pass empty string for the `_sum` / `_count` lines.
func renderLabels(extra map[string]string, extraInline string) string {
	if len(extra) == 0 && extraInline == "" {
		return ""
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys)+1)
	for _, k := range keys {
		parts = append(parts, k+"="+strconv.Quote(extra[k]))
	}
	if extraInline != "" {
		parts = append(parts, extraInline)
	}
	sort.Strings(parts)
	out := "{"
	for i, p := range parts {
		if i > 0 {
			out += ","
		}
		out += p
	}
	out += "}"
	return out
}

// roundSeconds is used inside diagnostic strings; it rounds a
// time.Duration to milliseconds to keep the printed budget message
// stable across runs (sub-ms jitter is noise on this budget).
func roundSeconds(d time.Duration) string {
	ms := math.Round(float64(d.Microseconds()) / 1000.0)
	return strconv.FormatFloat(ms/1000.0, 'f', 3, 64) + "s"
}
